package server_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"github.com/gombit-dev/gombit/framework"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/plans"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/platform"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/project"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/server"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

// Made-up secrets. They have the form of real ones and belong to nobody.
const (
	signingSecret = "whsec_" + "currentcurrentcurrent"
	jwtSecret     = "0123456789abcdef-0123456789abcdef"
)

var settings = map[string]string{
	gombit.EnvProvider:                 "stripe",
	gombit.EnvMode:                     "test",
	gombit.EnvAccount:                  "acct_1",
	gombit.EnvPublicBaseURL:            "http://localhost:5173",
	gombit.EnvSecretKey:                "sk_test_" + "abcdefghijklmnop",
	gombit.EnvWebhookSecret:            signingSecret,
	gombit.EnvPortalConfiguration:      "bpc_1",
	"BILLING_PRICE_PRO_MONTHLY_USD_V1": "price_month",
	"BILLING_PRICE_PRO_ANNUAL_USD_V1":  "price_year",
}

// site is the application as cmd/server runs it, on a real port. Only Stripe's API and
// Billing's clock are replaced, and in a sandbox not even those. It can be restarted with
// the same database.
type site struct {
	t        *testing.T
	database config.DatabaseConfig
	settings map[string]string
	provider *billingtest.Provider // nil for the real Stripe and clock
	clock    *billingtest.Clock
	billing  *gombit.Billing
	app      *framework.App
	stop     func()
}

func newSite(t *testing.T, database config.DatabaseConfig, settings map[string]string) *site {
	t.Helper()
	clock := billingtest.NewClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	s := &site{t: t, database: database, settings: settings, clock: clock, provider: billingtest.NewProvider(clock)}
	price := func(id string, amount int64, interval billing.Interval) billing.ProviderPrice {
		return billing.ProviderPrice{ID: id, Active: true, AmountMinor: amount, Currency: "USD", Interval: interval}
	}
	s.provider.SetSetup(billing.ProviderSetup{
		Account: "acct_1", Mode: billing.ModeTest,
		Prices: []billing.ProviderPrice{price("price_month", 1900, "month"), price("price_year", 19000, "year")},
		Portal: billing.ProviderPortal{Active: true, CancelAtPeriodEnd: true},
	})
	s.start()
	t.Cleanup(func() { s.stop() })
	return s
}

func (s *site) start() {
	s.t.Helper()
	cfg := config.Default()
	cfg.Environment, cfg.HTTP.Addr, cfg.Logging.Level = config.EnvironmentTest, "127.0.0.1:0", config.LogLevelError
	cfg.Auth.JWTSecret, cfg.Auth.Mode, cfg.Auth.CookieSecure = jwtSecret, config.AuthModeCookie, false
	cfg.Auth.ThrottleDisabled = true // all requests come from one address
	cfg.Database = s.database
	db, err := platform.OpenDatabase(cfg.Database)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := platform.AutoMigrate(db); err != nil {
		s.t.Fatal(err)
	}
	settings, err := plans.Config()
	if err != nil {
		s.t.Fatal(err)
	}
	settings.Getenv = func(name string) string { return s.settings[name] }
	if s.provider != nil {
		settings.Provider, settings.Clock = s.provider, s.clock
	}
	b, err := gombit.Open(db.DB, settings)
	if err != nil {
		s.t.Fatal(err)
	}
	if b.Service() != nil {
		if err := b.Service().Activate(context.Background(), "test"); err != nil {
			s.t.Fatal(err)
		}
	}
	s.billing = b
	s.app, err = server.New(cfg, db, b)
	if err != nil {
		s.t.Fatal(err)
	}
	started := make(chan struct{})
	s.app.OnStart(func(context.Context) error { close(started); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- framework.RunContext(ctx, s.app) }()
	select {
	case <-started:
	case err := <-done:
		cancel()
		s.t.Fatalf("the application did not start: %v", err)
	}
	s.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			s.t.Errorf("RunContext = %v", err)
		}
	})
}

// browser is a user with cookies.
type browser struct {
	*site
	http *http.Client
}

type answer struct {
	t      *testing.T
	Status int
	Header http.Header
	Body   string
}

func (a answer) want(status int, texts ...string) answer {
	a.t.Helper()
	if a.Status != status {
		a.t.Fatalf("answer = %d %s, want %d", a.Status, a.Body, status)
	}
	for _, text := range texts {
		if !strings.Contains(a.Body, text) {
			a.t.Fatalf("answer = %s, want %q", a.Body, text)
		}
	}
	return a
}

func (b *browser) send(method, path string, body any) answer {
	b.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(context.Background(), method, "http://"+b.app.Addr()+"/api/v1"+path, bytes.NewReader(raw))
	if err != nil {
		b.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	for _, cookie := range b.http.Jar.Cookies(r.URL) {
		if cookie.Name == "gombit_csrf" {
			r.Header.Set("X-CSRF-Token", cookie.Value)
		}
	}
	return b.do(r)
}

func (b *browser) do(r *http.Request) answer {
	b.t.Helper()
	response, err := b.http.Do(r) //nolint:gosec // always the site's own address
	if err != nil {
		b.t.Error(err) // not Fatal: some requests come from other goroutines
		return answer{t: b.t}
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Error(err)
	}
	return answer{t: b.t, Status: response.StatusCode, Header: response.Header, Body: string(raw)}
}

func (b *browser) get(path string) answer            { b.t.Helper(); return b.send("GET", path, nil) }
func (b *browser) post(path string, body any) answer { b.t.Helper(); return b.send("POST", path, body) }

func (b *browser) create(name string) answer {
	b.t.Helper()
	return b.post("/projects", map[string]string{"name": name})
}

// signUp creates an account and signs in.
func (s *site) signUp(email string) *browser {
	s.t.Helper()
	b := s.visitor()
	b.get("/auth/csrf").want(200)
	b.post("/auth/register", map[string]string{"email": email, "password": "correct-horse-battery"}).want(200)
	b.signIn(email)
	return b
}

func (b *browser) signIn(email string) {
	b.t.Helper()
	b.post("/auth/login", map[string]string{"email": email, "password": "correct-horse-battery"}).want(200)
}

func (s *site) visitor() *browser {
	s.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return &browser{site: s, http: &http.Client{Jar: jar, Timeout: 20 * time.Second}}
}

// deliver sends a signed event, as Stripe does. All it says is that something changed.
func (s *site) deliver(id, customer string) {
	s.t.Helper()
	body := fmt.Appendf(nil, `{"id": %q, "object": "event", "api_version": %q, "type": "customer.subscription.updated", "livemode": false,
		"data": {"object": {"id": "sub_1", "object": "subscription", "customer": %q}}}`, id, stripe.APIVersion, customer)
	now := time.Now().Unix()
	mac := hmac.New(sha256.New, []byte(signingSecret))
	_, _ = fmt.Fprintf(mac, "%d.%s", now, body)
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://"+s.app.Addr()+"/api/v1/billing/webhook/stripe", bytes.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	r.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", now, hex.EncodeToString(mac.Sum(nil))))
	s.visitor().do(r).want(200)
}

// waitFor asks for the status until the background work has changed it.
func (b *browser) waitFor(limit time.Duration, texts ...string) {
	b.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		status := b.get("/billing/status").want(200)
		found := 0
		for _, text := range texts {
			if strings.Contains(status.Body, text) {
				found++
			}
		}
		if found == len(texts) {
			return
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("status = %s, want %q", status.Body, texts)
		}
		time.Sleep(20 * time.Millisecond) // between two looks; it decides nothing
	}
}

func TestWithoutStripe(t *testing.T) {
	t.Parallel()
	s := newSite(t, sqlite(t), map[string]string{gombit.EnvProvider: "none"})
	ada := s.signUp("ada@example.com")
	for range 3 {
		ada.create("Project").want(200)
	}
	ada.create("Four").want(403, `"plan_required"`)
	ada.post("/billing/checkout", map[string]string{"offer": "pro-monthly-usd-v1", "request_key": "a"}).want(503)
}

func TestProjects_NeedASession(t *testing.T) {
	t.Parallel()
	s := newSite(t, sqlite(t), settings)
	visitor := s.visitor()
	visitor.get("/auth/csrf").want(200)
	visitor.get("/projects").want(401)
	visitor.create("One").want(401)
	visitor.get("/projects/export").want(401)
	visitor.send("DELETE", "/projects/1", nil).want(401)
}

// Requests at the same time get no more projects than the plan allows, on any database.
func TestLimit_HoldsUnderConcurrency(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) config.DatabaseConfig{"sqlite": sqlite, "postgres": postgres, "mysql": mysql} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSite(t, open(t), settings)
			ada, bob := s.signUp("ada@example.com"), s.signUp("bob@example.com")
			for round := range 5 {
				var wait sync.WaitGroup
				answers := make(chan answer, 24)
				for i := range 12 {
					wait.Go(func() { answers <- ada.create(fmt.Sprint("Ada ", i)) })
					wait.Go(func() { answers <- bob.create(fmt.Sprint("Bob ", i)) })
				}
				wait.Wait()
				close(answers)
				created := 0
				for a := range answers {
					if a.Status == 200 {
						created++
					} else {
						a.want(403, `"plan_required"`)
					}
				}
				if created != 6 {
					t.Fatalf("round %d: %d projects were created, want 3 for each user", round, created)
				}
				// Delete them at once too, and the same one twice.
				var rows []project.Project
				if err := s.app.DB().Find(&rows).Error; err != nil || len(rows) != 6 {
					t.Fatalf("round %d: projects = %+v, %v", round, rows, err)
				}
				for _, row := range rows {
					owner := ada
					if strings.HasPrefix(row.Name, "Bob") {
						owner = bob
					}
					for range 2 {
						wait.Go(func() { owner.send("DELETE", fmt.Sprint("/projects/", row.ID), nil) })
					}
				}
				wait.Wait()
				var used []project.Usage
				if err := s.app.DB().Find(&used).Error; err != nil || len(used) != 2 || used[0].Projects != 0 || used[1].Projects != 0 {
					t.Fatalf("round %d: usage = %+v, %v", round, used, err)
				}
			}
		})
	}
}

func sqlite(t *testing.T) config.DatabaseConfig {
	return config.DatabaseConfig{Driver: config.DatabaseDriverSQLite, DSN: "file:" + filepath.Join(t.TempDir(), "app.db") + "?_fk=1"}
}

// dsn skips the test without a server, unless BILLING_TEST_REQUIRE_ALL is set.
func dsn(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		if os.Getenv("BILLING_TEST_REQUIRE_ALL") != "" {
			t.Fatalf("%s is not set", name)
		}
		t.Skipf("%s is not set", name)
	}
	return value
}

func postgres(t *testing.T) config.DatabaseConfig {
	address, err := url.Parse(dsn(t, "BILLING_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal("BILLING_TEST_POSTGRES_DSN is not a URL")
	}
	admin := config.DatabaseConfig{Driver: config.DatabaseDriverPostgres, DSN: address.String()}
	name := createDatabase(t, admin, " WITH (FORCE)")
	address.Path = "/" + name
	return config.DatabaseConfig{Driver: config.DatabaseDriverPostgres, DSN: address.String()}
}

func mysql(t *testing.T) config.DatabaseConfig {
	address, err := mysqldriver.ParseDSN(dsn(t, "BILLING_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal("BILLING_TEST_MYSQL_DSN is not a MySQL DSN")
	}
	address.ParseTime = true
	admin := config.DatabaseConfig{Driver: config.DatabaseDriverMySQL, DSN: address.FormatDSN()}
	address.DBName = createDatabase(t, admin, "")
	return config.DatabaseConfig{Driver: config.DatabaseDriverMySQL, DSN: address.FormatDSN()}
}

func createDatabase(t *testing.T, admin config.DatabaseConfig, options string) string {
	t.Helper()
	db, err := database.Open(admin)
	if err != nil {
		t.Fatal(err)
	}
	name := "billing_example_" + strings.ToLower(rand.Text()[:12])
	if err := db.Exec("CREATE DATABASE " + name).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP DATABASE " + name + options).Error; err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	return name
}
