package gombit_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/framework"
	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

func open(t testing.TB, settings map[string]string, change func(*gombit.Config)) (*gombit.Billing, error) {
	t.Helper()
	c := gombit.Config{Catalog: catalog(t), App: "shop", Getenv: func(name string) string { return settings[name] }}
	if change != nil {
		change(&c)
	}
	return gombit.Open(openDB(t).DB, c)
}

func TestOpen_SaysWhichSettingsAreWrong(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		settings map[string]string
		change   func(*gombit.Config)
		want     []string
	}{
		"nothing at all":        {settings: map[string]string{}, want: []string{"BILLING_PROVIDER must be"}},
		"another provider":      {settings: with(gombit.EnvProvider, "paddle"), want: []string{"BILLING_PROVIDER must be"}},
		"upper case none":       {settings: with(gombit.EnvProvider, "None"), want: []string{"BILLING_PROVIDER must be"}},
		"no catalog":            {settings: settings, change: func(c *gombit.Config) { c.Catalog = nil }, want: []string{"no catalog"}},
		"no app":                {settings: settings, change: func(c *gombit.Config) { c.App = "" }, want: []string{"app"}},
		"live mode, test key":   {settings: with(gombit.EnvMode, "live"), want: []string{"mode"}},
		"bad mode":              {settings: with(gombit.EnvMode, "prod"), want: []string{"mode"}},
		"key as signing secret": {settings: with(gombit.EnvWebhookSecret, secretKey), want: []string{"whsec_"}},
		"bad previous secret":   {settings: with(gombit.EnvWebhookPreviousSecret, secretKey), want: []string{"whsec_"}},
		"bad price":             {settings: with("BILLING_PRICE_PRO_ANNUAL", "price year"), want: []string{"BILLING_PRICE_PRO_ANNUAL"}},
		"two offers, one price": {settings: with("BILLING_PRICE_PRO_ANNUAL", "price_month"), want: []string{"price"}},
		"address with a query":  {settings: with(gombit.EnvPublicBaseURL, "https://app.example/?a=b"), want: []string{gombit.EnvPublicBaseURL}},
		"plain http address":    {settings: with(gombit.EnvPublicBaseURL, "http://app.example"), want: []string{"https"}},
		"relative return path":  {settings: settings, change: func(c *gombit.Config) { c.SuccessPath = "billing" }, want: []string{"return path"}},
		"foreign return path":   {settings: settings, change: func(c *gombit.Config) { c.PortalReturnPath = "//evil.example" }, want: []string{"return path"}},
		"stripe and nothing else": {settings: map[string]string{gombit.EnvProvider: "stripe"}, want: []string{
			gombit.EnvMode, gombit.EnvAccount, gombit.EnvPublicBaseURL, gombit.EnvSecretKey, gombit.EnvWebhookSecret,
			gombit.EnvPortalConfiguration, "BILLING_PRICE_PRO_MONTHLY is not set", "BILLING_PRICE_PRO_ANNUAL is not set",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := open(t, test.settings, test.change)
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %q", err, want)
				}
			}
			// An archived offer may stay without a price.
			if strings.Contains(err.Error(), "_V0") {
				t.Errorf("error %q asks for the price of an archived offer", err)
			}
			wantNoSecret(t, err.Error())
		})
	}
}

func TestOpen_AcceptsTheSettings(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string]map[string]string{
		"all":                   settings,
		"none needs no other":   {gombit.EnvProvider: "none"},
		"price of an old offer": with("BILLING_PRICE_PRO_MONTHLY_V0", "price_old"),
		"rolling the secret":    with(gombit.EnvWebhookPreviousSecret, "whsec_"+"previouspreviousprevious"),
		"local address":         with(gombit.EnvPublicBaseURL, "http://localhost:5173/"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := open(t, settings, nil)
			if err != nil {
				t.Fatal(err)
			}
			if (b.Service() == nil) != (settings[gombit.EnvProvider] == "none") {
				t.Errorf("Service = %v", b.Service())
			}
		})
	}
}

// The addresses come from the application alone, whatever the browser sends.
func TestReturnURLs(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{settings: with(gombit.EnvPublicBaseURL, "https://app.example/shop/")})
	c := e.signIn("ada@example.com")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
	c.post("/billing/portal", nil).want(200, "")
	request := e.provider.CheckoutRequests()[0]
	if request.SuccessURL != "https://app.example/shop/billing?checkout=done" ||
		request.CancelURL != "https://app.example/shop/billing?checkout=canceled" ||
		e.provider.PortalRequests()[0].ReturnURL != "https://app.example/shop/billing" {
		t.Errorf("requests = %+v, %+v", request, e.provider.PortalRequests())
	}
	if _, err := url.Parse(request.SuccessURL); err != nil {
		t.Error(err)
	}
}

func TestMount_RefusesAnApplicationThatCannotWork(t *testing.T) {
	t.Parallel()
	cookie := appConfig(config.AuthModeCookie)
	other := cookie
	other.API.Prefix = "/v2"
	noAuth := cookie
	noAuth.Auth.JWTSecret = ""
	byUser := gombit.Options{Subject: gombit.ByUser}
	for name, test := range map[string]struct {
		cfg     config.Config
		option  *config.Config
		options gombit.Options
		want    string
	}{
		"no option":               {cookie, nil, byUser, "Billing.Option"},
		"option for other prefix": {cookie, &other, byUser, "Billing.Option"},
		"no subject":              {cookie, &cookie, gombit.Options{}, "Subject"},
		"negative limit":          {cookie, &cookie, gombit.Options{Subject: gombit.ByUser, RequestsPerMinute: -1}, "RequestsPerMinute"},
		"no authentication":       {noAuth, &noAuth, byUser, "GOMBIT_JWT_SECRET"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, err := open(t, settings, nil)
			if err != nil {
				t.Fatal(err)
			}
			options := []framework.Option{framework.WithConfig(test.cfg), framework.WithDatabase(openDB(t))}
			if test.option != nil {
				options = append(options, b.Option(*test.option))
			}
			app, err := framework.New(options...)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Mount(app, test.options); !errors.Is(err, billing.ErrUnconfigured) || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Mount = %v, want %q", err, test.want)
			}
		})
	}
}

// Gombit's SQLite pool has one connection, and a transaction holds it.
func TestEntitlementsTx(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
	checkout := e.subscribe(nil)
	e.deliver(subscriptionEvent("evt_1", checkout.CustomerID), signingSecret).want(200, "")
	e.process()
	subject := billing.SubjectRef{Kind: "user", ID: "1"}
	for name, b := range map[string]*gombit.Billing{"stripe": e.billing, "none": newEnv(t, setup{settings: map[string]string{gombit.EnvProvider: "none"}}).billing} {
		want, err := b.Entitlements(context.Background(), subject)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.app.Tx(context.Background(), func(tx *gorm.DB) error {
			got, err := b.EntitlementsTx(tx, subject)
			if got.Plan != want.Plan || got.Reason != want.Reason || got.HasFeature("export") != (name == "stripe") {
				t.Errorf("%s: EntitlementsTx = %+v, want %+v", name, got, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.EntitlementsTx(e.db.DB, billing.SubjectRef{}); !errors.Is(err, billing.ErrInvalidSubject) {
			t.Errorf("%s: EntitlementsTx without a subject = %v", name, err)
		}
		if _, err := b.Entitlements(context.Background(), billing.SubjectRef{}); !errors.Is(err, billing.ErrInvalidSubject) {
			t.Errorf("%s: Entitlements without a subject = %v", name, err)
		}
	}

	// An error of the transaction is an error, and not the free plan.
	tx := e.db.Begin()
	tx.Rollback()
	if got, err := e.billing.EntitlementsTx(tx, subject); !errors.Is(err, billing.ErrUnavailable) {
		t.Errorf("EntitlementsTx in a finished transaction = %+v, %v", got, err)
	}
}
