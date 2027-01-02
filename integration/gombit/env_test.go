package gombit_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"github.com/gombit-dev/gombit/framework"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

const catalogJSON = `{
  "version": 1,
  "default_plan": "free",
  "plans": [
    {"key": "free", "label": "Free", "features": [], "limits": {"projects": 3}},
    {"key": "pro", "label": "Pro", "features": ["export"], "limits": {"projects": 100}},
    {"key": "legacy", "label": "Legacy", "features": ["export"], "archived": true}
  ],
  "offers": [
    {"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 1900,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_PRO_MONTHLY"},
    {"key": "pro-annual-usd-v1", "plan": "pro", "amount_minor": 19000,
     "currency": "USD", "interval": "year", "price_ref": "BILLING_PRICE_PRO_ANNUAL"},
    {"key": "pro-monthly-usd-v0", "plan": "legacy", "amount_minor": 1500,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_PRO_MONTHLY_V0", "archived": true},
    {"key": "pro-annual-usd-v0", "plan": "pro", "amount_minor": 15000,
     "currency": "USD", "interval": "year", "price_ref": "BILLING_PRICE_PRO_ANNUAL_V0", "archived": true}
  ]
}`

// Made-up secrets. They have the form of real ones and belong to nobody.
const (
	secretKey     = "sk_test_" + "abcdefghijklmnop"
	signingSecret = "whsec_" + "currentcurrentcurrent"
	jwtSecret     = "0123456789abcdef-0123456789abcdef"
)

var settings = map[string]string{
	gombit.EnvProvider:            "stripe",
	gombit.EnvMode:                "test",
	gombit.EnvAccount:             "acct_1",
	gombit.EnvPublicBaseURL:       "https://app.example",
	gombit.EnvSecretKey:           secretKey,
	gombit.EnvWebhookSecret:       signingSecret,
	gombit.EnvPortalConfiguration: "bpc_1",
	"BILLING_PRICE_PRO_MONTHLY":   "price_month",
	"BILLING_PRICE_PRO_ANNUAL":    "price_year",
}

// with returns the settings with one changed.
func with(name, value string) map[string]string {
	changed := maps.Clone(settings)
	changed[name] = value
	return changed
}

func catalog(t testing.TB) *billing.Catalog {
	t.Helper()
	c, err := billing.ParseCatalog([]byte(catalogJSON))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// env is a Gombit application with Billing, as framework.New composes it. Only Stripe's
// API and the clock are replaced.
type env struct {
	t        testing.TB
	app      *framework.App
	db       *database.DB
	billing  *gombit.Billing
	provider *billingtest.Provider
	clock    *billingtest.Clock
	logs     *observer.ObservedLogs
	server   *httptest.Server
	prefix   string
}

type setup struct {
	settings map[string]string
	config   func(*config.Config)
	options  gombit.Options
	app      []framework.Option
	inactive bool // leaves out Activate
}

func openDB(t testing.TB) *database.DB {
	t.Helper()
	db, err := database.Open(config.DatabaseConfig{
		Driver: config.DatabaseDriverSQLite, DSN: "file:" + filepath.Join(t.TempDir(), "app.db") + "?_fk=1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.AutoMigrate(append(auth.Models(), gormstore.Models()...)...); err != nil {
		t.Fatal(err)
	}
	return db
}

func appConfig(mode config.AuthMode) config.Config {
	cfg := config.Default()
	cfg.Environment = config.EnvironmentTest
	cfg.HTTP.Addr = "127.0.0.1:0"
	cfg.Auth.JWTSecret, cfg.Auth.Mode, cfg.Auth.CookieSecure = jwtSecret, mode, false
	return cfg
}

func newEnv(t testing.TB, s setup) *env {
	t.Helper()
	if s.settings == nil {
		s.settings = settings
	}
	if s.options.Subject == nil {
		s.options.Subject = gombit.ByUser
	}
	cfg := appConfig(config.AuthModeCookie)
	if s.config != nil {
		s.config(&cfg)
	}
	clock := billingtest.NewClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	e := &env{t: t, db: openDB(t), clock: clock, provider: billingtest.NewProvider(clock), prefix: cfg.API.Prefix}
	e.provider.SetSetup(matching(t))
	var err error
	e.billing, err = gombit.Open(e.db.DB, gombit.Config{
		Catalog: catalog(t), App: "shop", Getenv: func(name string) string { return s.settings[name] },
		Provider: e.provider, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if service := e.billing.Service(); service != nil && !s.inactive {
		if err := service.Activate(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
	}
	core, logs := observer.New(zapcore.DebugLevel)
	e.logs = logs
	e.app, err = framework.New(append([]framework.Option{
		framework.WithConfig(cfg), framework.WithDatabase(e.db), framework.WithLogger(zap.New(core)), e.billing.Option(cfg),
	}, s.app...)...)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.billing.Mount(e.app, s.options); err != nil {
		t.Fatal(err)
	}
	e.server = httptest.NewServer(e.app.Router())
	t.Cleanup(e.server.Close)
	return e
}

// matching is an account at Stripe that fits the catalog.
func matching(t testing.TB) billing.ProviderSetup {
	price := func(id string, amount int64, interval billing.Interval) billing.ProviderPrice {
		return billing.ProviderPrice{ID: id, Active: true, AmountMinor: amount, Currency: "USD", Interval: interval}
	}
	t.Helper()
	return billing.ProviderSetup{
		Account: "acct_1", Mode: billing.ModeTest,
		Prices: []billing.ProviderPrice{price("price_month", 1900, "month"), price("price_year", 19000, "year")},
		Portal: billing.ProviderPortal{Active: true, CancelAtPeriodEnd: true},
	}
}

// client is one browser, or one API client if bearer is set.
type client struct {
	*env
	http   *http.Client
	csrf   string
	bearer string
	user   auth.PublicUser
}

type answer struct {
	t       testing.TB
	Status  int
	Headers http.Header
	Body    []byte
}

// code is error.code, or empty.
func (a answer) code() string {
	a.t.Helper()
	var body struct{ Error struct{ Code string } }
	if err := json.Unmarshal(a.Body, &body); err != nil {
		a.t.Fatalf("answer %s: %v", a.Body, err)
	}
	return body.Error.Code
}

func (a answer) want(status int, code string) answer {
	a.t.Helper()
	if a.Status != status || code != "" && a.code() != code {
		a.t.Fatalf("answer = %d %s, want %d %s", a.Status, a.Body, status, code)
	}
	return a
}

func data[T any](a answer) T {
	a.t.Helper()
	var body struct{ Data T }
	if err := json.Unmarshal(a.Body, &body); err != nil {
		a.t.Fatalf("answer %s: %v", a.Body, err)
	}
	return body.Data
}

func (e *env) anonymous() *client {
	e.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return &client{env: e, http: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

// signIn registers a user and logs in, in the mode of the application.
func (e *env) signIn(email string) *client {
	e.t.Helper()
	c := e.anonymous()
	cookies := e.app.Config().Auth.EffectiveMode() == config.AuthModeCookie
	if cookies {
		c.csrf = data[struct {
			Token string `json:"csrf_token"`
		}](c.get("/auth/csrf").want(200, "")).Token
	}
	login := map[string]string{"email": email, "password": "correct-horse-battery"}
	c.post("/auth/register", login).want(200, "")
	tokens := c.post("/auth/login", login).want(200, "")
	if !cookies {
		c.bearer = data[auth.TokenPair](tokens).AccessToken
	}
	c.user = data[auth.PublicUser](c.get("/me").want(200, ""))
	return c
}

func (c *client) get(path string) answer { return c.send(http.MethodGet, path, nil) }

func (c *client) post(path string, body any) answer {
	c.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.send(http.MethodPost, path, raw)
}

func (c *client) send(method, path string, body []byte) answer {
	c.t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), method, c.server.URL+c.prefix+path, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	if c.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	return c.do(c.http, r)
}

func (e *env) do(client *http.Client, r *http.Request) answer {
	e.t.Helper()
	response, err := client.Do(r) //nolint:gosec // always the test's own address
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return answer{t: e.t, Status: response.StatusCode, Headers: response.Header, Body: raw}
}

// deliver sends an event as Stripe does: signed, with no cookie and no CSRF token.
func (e *env) deliver(body []byte, secret string) answer {
	e.t.Helper()
	now := time.Now().Unix()
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "%d.%s", now, body)
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.server.URL+e.prefix+"/billing/webhook/stripe", bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	r.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", now, hex.EncodeToString(mac.Sum(nil))))
	return e.do(http.DefaultClient, r)
}

// subscriptionEvent has content that a sanitizer or a JSON round trip would change.
func subscriptionEvent(id, customer string) []byte {
	return fmt.Appendf(nil, `{ "id": %q,  "object": "event", "api_version": %q, "type": "customer.subscription.updated",
  "livemode": false, "created": 1, "data": {"object": {"id": "sub_1", "object": "subscription", "customer": %q,
  "metadata": {"note": "<b>x</b> <script>y</script> & z < 1.0"}}} }`, id, stripe.APIVersion, customer)
}

// subscribe makes the customer of the latest checkout pay it. Billing does not know yet.
func (e *env) subscribe(change func(*billing.Subscription)) billing.Checkout {
	e.t.Helper()
	checkouts := e.provider.Checkouts()
	checkout := checkouts[len(checkouts)-1]
	s := billing.Subscription{
		ID: "sub_1", CustomerID: checkout.CustomerID, Mode: billing.ModeTest, Status: billing.StatusActive,
		Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard, LatestInvoice: billing.InvoicePaid,
		Items: []billing.SubscriptionItem{billingtest.PaidItem("price_month", e.clock.Now(), e.clock.Now().AddDate(0, 1, 0))},
	}
	if change != nil {
		change(&s)
	}
	e.provider.SetSubscriptions(checkout.CustomerID, s)
	e.provider.SetCheckout(checkout.ID, billing.CheckoutComplete, s.ID)
	return checkout
}

func (e *env) process() {
	e.t.Helper()
	if _, err := e.billing.Service().ProcessEvents(context.Background(), 10); err != nil {
		e.t.Fatal(err)
	}
}

func wantNoSecret(t testing.TB, text string) {
	t.Helper()
	for _, secret := range []string{secretKey, signingSecret, jwtSecret} {
		if strings.Contains(text, secret) {
			t.Fatalf("a secret is in %s", text)
		}
	}
}
