package gombit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/cache"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/framework"
	"go.uber.org/zap/zapcore"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

type object = map[string]any

func purchase(offer, key string) object { return object{"offer": offer, "request_key": key} }

type status struct {
	Plan, Status, Reason string
	Canceling            bool
	ReviewNeeded         bool       `json:"review_needed"`
	ValidUntil           *time.Time `json:"valid_until"`
	PaidThrough          *time.Time `json:"paid_through"`
	GraceUntil           *time.Time `json:"grace_until"`
	LastConfirmed        *time.Time `json:"last_confirmed"`
	Features             []string
	Limits               map[string]int64
}

// The whole way, in every setup that changes how requests reach the routes.
func TestSubscribing(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*config.Config){
		"cookies":      func(*config.Config) {},
		"bearer":       func(c *config.Config) { c.Auth.Mode = config.AuthModeJWT },
		"other prefix": func(c *config.Config) { c.API.Prefix = "/shop/api" },
		"sanitizer":    func(c *config.Config) { c.Security.SanitizeInput = true },
		"timeout":      func(c *config.Config) { c.HTTP.RequestTimeout = 10 * time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, setup{config: change})
			c := e.signIn("ada@example.com")
			before := c.get("/billing/status").want(200, "")
			if s := data[status](before); s.Plan != "free" || s.Status != "none" || s.Limits["projects"] != 3 ||
				s.Features == nil || len(s.Features) != 0 || s.ValidUntil != nil || s.PaidThrough != nil || s.GraceUntil != nil || s.LastConfirmed != nil {
				t.Errorf("status = %s", before.Body)
			}
			c.post("/billing/portal", nil).want(404, "")

			opened := c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
			again := c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
			if !bytes.Equal(opened.Body, again.Body) || len(e.provider.Checkouts()) != 1 {
				t.Errorf("checkouts = %s and %s", opened.Body, again.Body)
			}
			checkout := e.subscribe(nil)
			if got := data[struct{ URL string }](opened).URL; got != checkout.URL || got == "" {
				t.Errorf("url = %q, want %q", got, checkout.URL)
			}
			// The customer comes back before the event.
			if s := data[status](c.get("/billing/status")); s.Plan != "free" {
				t.Errorf("a return from Stripe granted %+v", s)
			}

			e.deliver(subscriptionEvent("evt_1", checkout.CustomerID), signingSecret).want(200, "")
			if s := data[status](c.get("/billing/status")); s.Plan != "free" {
				t.Errorf("an event granted %+v without asking the provider", s)
			}
			e.process()
			paid := c.get("/billing/status").want(200, "")
			if s := data[status](paid); s.Plan != "pro" || s.Status != "active" || s.Reason != "active" ||
				!slices.Equal(s.Features, []string{"export"}) || s.Limits["projects"] != 100 || s.ValidUntil == nil || s.LastConfirmed == nil ||
				s.PaidThrough == nil || !s.PaidThrough.Equal(e.clock.Now().AddDate(0, 1, 0)) || s.GraceUntil == nil || !s.GraceUntil.Equal(s.PaidThrough.Add(billing.RenewalGrace)) {
				t.Errorf("status = %s", paid.Body)
			}
			c.post("/billing/checkout", purchase("pro-annual-usd-v1", "b")).want(409, gombit.CodeAlreadySubscribed)
			portal := c.post("/billing/portal", nil).want(200, "")

			for _, private := range []answer{before, opened, portal} {
				if got := private.Headers.Get("Cache-Control"); got != "no-store" {
					t.Errorf("Cache-Control = %q for %s", got, private.Body)
				}
			}
			for _, entry := range e.logs.All() {
				wantNoSecret(t, fmt.Sprint(entry.Message, entry.ContextMap()))
			}
		})
	}
}

func TestPlans_ArePublicAndLeaveOutWhatIsNotForSale(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	answer := e.anonymous().get("/billing/plans").want(200, "")
	var want, got any
	if err := json.Unmarshal([]byte(`{"data": {"plans": [
		{"key": "free", "label": "Free", "default": true, "features": [], "limits": {"projects": 3}, "offers": []},
		{"key": "pro", "label": "Pro", "default": false, "features": ["export"], "limits": {"projects": 100}, "offers": [
			{"key": "pro-monthly-usd-v1", "amount_minor": 1900, "minor_digits": 2, "currency": "USD", "interval": "month"},
			{"key": "pro-annual-usd-v1", "amount_minor": 19000, "minor_digits": 2, "currency": "USD", "interval": "year"}]}]}}`), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(answer.Body, &got); err != nil {
		t.Fatal(err)
	}
	if body := got.(object); body["$schema"] != nil {
		delete(body, "$schema")
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("plans = %s", answer.Body)
	}
	if strings.Contains(string(answer.Body), "price_") {
		t.Errorf("a price ID is in %s", answer.Body)
	}
}

func TestRoutes_NeedASession(t *testing.T) {
	t.Parallel()
	for _, mode := range []config.AuthMode{config.AuthModeCookie, config.AuthModeJWT} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, setup{config: func(c *config.Config) { c.Auth.Mode = mode }})
			visitor := e.anonymous()
			if mode == config.AuthModeCookie {
				visitor.csrf = data[struct {
					Token string `json:"csrf_token"`
				}](visitor.get("/auth/csrf")).Token
			}
			visitor.get("/billing/status").want(401, "")
			visitor.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(401, "")
			visitor.post("/billing/portal", nil).want(401, "")
			if n := e.provider.Calls(billingtest.OpCreateCustomer); n != 0 {
				t.Errorf("%d customers were created", n)
			}
		})
	}
}

// Only the webhook goes without the token. It has a signature instead.
func TestCSRF(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	c.csrf = ""
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(403, "")
	c.post("/billing/portal", nil).want(403, "")
	c.post("/billing/webhook/stripe/more", nil).want(403, "")
	c.post("/billing/webhook/stripe", nil).want(400, "")
}

func TestUsersSeeOnlyTheirOwnBilling(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	ada, bob := e.signIn("ada@example.com"), e.signIn("bob@example.com")
	ada.post("/billing/checkout", purchase("pro-monthly-usd-v1", "same-key")).want(200, "")
	checkout := e.subscribe(nil)
	e.deliver(subscriptionEvent("evt_1", checkout.CustomerID), signingSecret).want(200, "")
	e.process()
	if s := data[status](ada.get("/billing/status")); s.Plan != "pro" {
		t.Errorf("Ada has %+v", s)
	}
	if s := data[status](bob.get("/billing/status")); s.Plan != "free" {
		t.Errorf("Bob has %+v", s)
	}
	bob.post("/billing/portal", nil).want(404, "")
	// The same key is another request for another subject.
	bob.post("/billing/checkout", purchase("pro-monthly-usd-v1", "same-key")).want(200, "")
	requests := e.provider.CheckoutRequests()
	if len(requests) != 2 || requests[0].CustomerID == requests[1].CustomerID {
		t.Errorf("requests = %+v", requests)
	}
}

func TestSubjectFunc(t *testing.T) {
	t.Parallel()
	var actions []gombit.Action
	e := newEnv(t, setup{options: gombit.Options{Subject: func(_ context.Context, user auth.User, action gombit.Action) (billing.SubjectRef, error) {
		actions = append(actions, action)
		switch user.Email {
		case "member@example.com":
			if action == gombit.ActionManage {
				return billing.SubjectRef{}, fmt.Errorf("member: %w", gombit.ErrForbidden)
			}
		case "broken@example.com":
			return billing.SubjectRef{}, errors.New("secret detail of the application")
		case "nobody@example.com":
			return billing.SubjectRef{}, nil
		}
		return billing.SubjectRef{Kind: "team", ID: "7"}, nil
	}}})
	member := e.signIn("member@example.com")
	member.get("/billing/status").want(200, "")
	member.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(403, "authorization")
	member.post("/billing/portal", nil).want(403, "authorization")
	if want := []gombit.Action{gombit.ActionView, gombit.ActionManage, gombit.ActionManage}; !slices.Equal(actions, want) {
		t.Errorf("actions = %v, want %v", actions, want)
	}
	owner := e.signIn("owner@example.com")
	owner.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")

	for _, email := range []string{"broken@example.com", "nobody@example.com"} {
		c := e.signIn(email)
		for _, a := range []answer{c.get("/billing/status"), c.post("/billing/portal", nil)} {
			if a.want(500, "internal"); strings.Contains(string(a.Body), "secret detail") {
				t.Errorf("answer = %s", a.Body)
			}
		}
	}
}

func TestCheckout_RefusesWhatTheBrowserMayNotDecide(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	for name, extra := range map[string]any{
		"price_id": "price_month", "amount": 1, "customer": "cus_1", "mode": "live", "success_url": "https://evil.example", "subject": "user:2",
	} {
		body := purchase("pro-monthly-usd-v1", "a")
		body[name] = extra
		c.post("/billing/checkout", body).want(422, "validation_error")
	}
	for name, body := range map[string]object{
		"no key":          {"offer": "pro-monthly-usd-v1"},
		"bad key":         purchase("pro-monthly-usd-v1", "a b"),
		"unknown offer":   purchase("pro-weekly", "a"),
		"archived offer":  purchase("pro-monthly-usd-v0", "a"),
		"price ID":        purchase("price_month", "a"),
		"plan, not offer": purchase("pro", "a"),
	} {
		a := c.post("/billing/checkout", body)
		if a.Status != 422 {
			t.Errorf("%s: answer = %d %s", name, a.Status, a.Body)
		}
	}
	if n := e.provider.Calls(billingtest.OpCreateCustomer) + e.provider.Calls(billingtest.OpCreateCheckout); n != 0 {
		t.Errorf("the provider was asked %d times", n)
	}
}

func TestCheckout_ConflictsHaveACode(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
	c.post("/billing/checkout", purchase("pro-annual-usd-v1", "a")).want(409, "conflict")
	c.post("/billing/checkout", purchase("pro-annual-usd-v1", "b")).want(409, gombit.CodeCheckoutOpen)
	e.provider.SetCheckout(e.provider.Checkouts()[0].ID, billing.CheckoutExpired, "")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(409, gombit.CodeCheckoutClosed)
	c.post("/billing/checkout", purchase("pro-annual-usd-v1", "c")).want(200, "")
}

func TestUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("not activated", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, setup{inactive: true})
		c := e.signIn("ada@example.com")
		c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(503, "dependency_unavailable")
		c.get("/billing/status").want(200, "")
	})
	t.Run("suspended", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, setup{})
		c := e.signIn("ada@example.com")
		c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
		e.subscribe(nil)
		if err := e.billing.Service().SuspendSales(context.Background(), "operator:7"); err != nil {
			t.Fatal(err)
		}
		e.signIn("bob@example.com").post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(503, "dependency_unavailable")
		c.post("/billing/portal", nil).want(200, "")
		if logged := e.logs.FilterMessage("billing: request failed").Len(); logged != 0 {
			t.Errorf("a decision was logged as %d failures", logged)
		}
		run(t, e.app)()
		if logged := e.logs.FilterMessageSnippet("gombit billing resume-sales").Len(); logged != 1 {
			t.Errorf("the start was logged %d times", logged)
		}
	})
	t.Run("the provider", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, setup{})
		c := e.signIn("ada@example.com")
		e.provider.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderUnavailable})
		c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(503, "dependency_unavailable")
		if logged := e.logs.FilterMessage("billing: request failed").All(); len(logged) != 1 || logged[0].ContextMap()["request_id"] == "" {
			t.Errorf("logs = %+v", logged)
		}
	})
	t.Run("the database", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, setup{})
		c := e.signIn("ada@example.com")
		if err := e.db.Migrator().DropTable(&gormstore.Access{}); err != nil {
			t.Fatal(err)
		}
		a := c.get("/billing/status").want(503, "dependency_unavailable")
		if strings.Contains(string(a.Body), "billing_access") || strings.Contains(string(a.Body), "free") {
			t.Errorf("answer = %s", a.Body)
		}
	})
}

// An application that sells nothing has the same routes, so that its clients stay the same.
func TestNone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{settings: map[string]string{gombit.EnvProvider: "none"}})
	c := e.signIn("ada@example.com")
	if s := data[status](c.get("/billing/status").want(200, "")); s.Plan != "free" || s.Limits["projects"] != 3 {
		t.Errorf("status = %+v", s)
	}
	plans := c.get("/billing/plans").want(200, "")
	if strings.Contains(string(plans.Body), "pro-monthly") {
		t.Errorf("plans = %s", plans.Body)
	}
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(503, "dependency_unavailable")
	c.post("/billing/portal", nil).want(503, "dependency_unavailable")
	e.deliver(subscriptionEvent("evt_1", "cus_1"), signingSecret).want(404, "")
	stop := run(t, e.app)
	stop()
	if logged := e.logs.FilterLevelExact(zapcore.ErrorLevel).All(); len(logged) != 0 {
		t.Errorf("logs = %+v", logged)
	}
	broken := newEnv(t, setup{settings: map[string]string{gombit.EnvProvider: "none"}, options: gombit.Options{
		Subject: func(context.Context, auth.User, gombit.Action) (billing.SubjectRef, error) {
			return billing.SubjectRef{}, errors.New("no table of teams")
		},
	}})
	broken.signIn("ada@example.com").get("/billing/status").want(500, "internal")
	if logged := broken.logs.FilterMessage("billing: request failed").Len(); logged != 1 {
		t.Errorf("the failure was logged %d times", logged)
	}
	if openapi(t, e.app) != openapi(t, newEnv(t, setup{}).app) {
		t.Error("the contract depends on the settings")
	}
}

func openapi(t testing.TB, app *framework.App) string {
	t.Helper()
	document, err := json.Marshal(app.API().OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	return string(document)
}

func TestOpenAPI(t *testing.T) {
	t.Parallel()
	for mode, scheme := range map[config.AuthMode]string{config.AuthModeCookie: "cookieAuth", config.AuthModeJWT: "bearerAuth"} {
		e := newEnv(t, setup{config: func(c *config.Config) { c.Auth.Mode = mode }})
		document := openapi(t, e.app)
		wantNoSecret(t, document)
		if strings.Contains(document, "webhook") || strings.Contains(document, "price_month") {
			t.Error("the document names the webhook or a price ID")
		}
		paths := e.app.API().OpenAPI().Paths
		if len(paths["/api/v1/billing/plans"].Get.Security) != 0 {
			t.Error("the plans need a session")
		}
		for _, operation := range []*struct{ Security []map[string][]string }{
			{paths["/api/v1/billing/status"].Get.Security},
			{paths["/api/v1/billing/checkout"].Post.Security},
			{paths["/api/v1/billing/portal"].Post.Security},
		} {
			if len(operation.Security) != 1 || operation.Security[0][scheme] == nil {
				t.Errorf("%s: security = %v", mode, operation.Security)
			}
		}
	}
}

func TestWebhook(t *testing.T) {
	t.Parallel()
	// The application also serves a page for every unknown path.
	e := newEnv(t, setup{
		config: func(c *config.Config) { c.Security.SanitizeInput = true },
		app:    []framework.Option{framework.WithEmbeddedFrontend(fstest.MapFS{"index.html": {Data: []byte("<html><head></head></html>")}})},
	})
	event := subscriptionEvent("evt_1", "cus_unknown")
	e.deliver(event, "whsec_"+"anotheranotheranother").want(400, "")
	e.deliver(bytes.Replace(event, []byte("cus_unknown"), []byte("cus_changed"), 1), secretKey).want(400, "")
	if n := count(t, e); n != 0 {
		t.Errorf("%d refused events were stored", n)
	}
	e.deliver(event, signingSecret).want(200, "")
	e.deliver(event, signingSecret).want(200, "")
	if n := count(t, e); n != 1 {
		t.Errorf("%d events were stored, want 1", n)
	}
	for _, entry := range e.logs.All() {
		wantNoSecret(t, fmt.Sprint(entry.Message, entry.ContextMap()))
		if strings.Contains(fmt.Sprint(entry.ContextMap()), "<script>") {
			t.Errorf("the body was logged: %+v", entry)
		}
	}
	if n := e.logs.FilterMessage("billing: a webhook delivery was refused").Len(); n != 2 {
		t.Errorf("%d refusals were logged, want 2", n)
	}

	// Stripe delivers again what was not stored.
	if err := e.db.Migrator().DropTable(&gormstore.InboxEvent{}); err != nil {
		t.Fatal(err)
	}
	e.deliver(subscriptionEvent("evt_2", "cus_unknown"), signingSecret).want(503, "")
}

func count(t testing.TB, e *env) int64 {
	t.Helper()
	var n int64
	if err := e.db.Model(&gormstore.InboxEvent{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// brokenCache fails like a Redis server that is away.
type brokenCache struct{ cache.Cache }

func (brokenCache) Increment(context.Context, string, int64) (int64, error) {
	return 0, errors.New("the cache is away")
}

// silentCache is like a Redis server whose network starts to drop everything.
type silentCache struct {
	cache.Cache
	silent atomic.Bool
}

func (c *silentCache) Increment(ctx context.Context, key string, delta int64) (int64, error) {
	if !c.silent.Load() {
		return c.Cache.Increment(ctx, key, delta)
	}
	<-ctx.Done()
	return 0, ctx.Err()
}

// The cache may not use up the time that the checkout needs.
func TestRateLimit_CacheDoesNotAnswer(t *testing.T) {
	t.Parallel()
	silent := &silentCache{Cache: cache.NewMemory()}
	e := newEnv(t, setup{
		config: func(c *config.Config) { c.HTTP.RequestTimeout = 10 * time.Second },
		app:    []framework.Option{framework.WithCache(silent)},
	})
	c := e.signIn("ada@example.com")
	silent.silent.Store(true)
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
}

func TestRateLimit(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		setup setup
		want  int
	}{
		"cache":         {setup{}, 429},
		"no cache":      {setup{config: func(c *config.Config) { c.Cache.Driver = config.CacheDriverNoop }}, 429},
		"cache is away": {setup{app: []framework.Option{framework.WithCache(brokenCache{cache.NewMemory()})}}, 404},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.setup.options = gombit.Options{Subject: gombit.ByUser, RequestsPerMinute: 2}
			e := newEnv(t, test.setup)
			ada, bob := e.signIn("ada@example.com"), e.signIn("bob@example.com")
			ada.post("/billing/portal", nil).want(404, "")
			ada.post("/billing/portal", nil).want(404, "")
			limited := ada.post("/billing/checkout", purchase("unknown", "a"))
			if test.want == 429 {
				if limited.want(429, "rate_limited"); limited.Headers.Get("Retry-After") != "60" {
					t.Errorf("headers = %v", limited.Headers)
				}
			} else {
				limited.want(422, "")
			}
			ada.get("/billing/status").want(200, "")
			bob.post("/billing/portal", nil).want(404, "")
		})
	}
}

// run starts the application and returns a function that stops it and waits.
func run(t testing.TB, app *framework.App) func() {
	t.Helper()
	started := make(chan struct{})
	app.OnStart(func(context.Context) error { close(started); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- framework.RunContext(ctx, app) }()
	select {
	case <-started:
	case err := <-done:
		cancel()
		t.Fatalf("the application did not start: %v", err)
	}
	return func() {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("RunContext = %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the application did not stop")
		}
	}
}

// The running application processes events by itself.
func TestBackgroundWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
	checkout := e.subscribe(nil)
	e.deliver(subscriptionEvent("evt_1", checkout.CustomerID), signingSecret).want(200, "")

	stop := run(t, e.app)
	deadline := time.Now().Add(20 * time.Second)
	for data[status](c.get("/billing/status")).Plan != "pro" {
		if time.Now().After(deadline) {
			t.Fatal("the event was not processed")
		}
	}
	stop()
	if logged := e.logs.FilterLevelExact(zapcore.ErrorLevel).All(); len(logged) != 0 {
		t.Errorf("logs = %+v", logged)
	}
}

// slowProvider answers only once the test lets it.
type slowProvider struct {
	billing.Provider
	asked, answer chan struct{}
}

func (p *slowProvider) Subscriptions(ctx context.Context, customer string) (billing.SubscriptionList, error) {
	close(p.asked)
	<-p.answer
	return p.Provider.Subscriptions(context.WithoutCancel(ctx), customer)
}

// Stop hooks run in reverse order, so the one that closes the database comes after ours.
func TestStop_WaitsForTheWorkInProgress(t *testing.T) {
	t.Parallel()
	e := newEnv(t, setup{})
	c := e.signIn("ada@example.com")
	c.post("/billing/checkout", purchase("pro-monthly-usd-v1", "a")).want(200, "")
	checkout := e.subscribe(nil)
	e.deliver(subscriptionEvent("evt_1", checkout.CustomerID), signingSecret).want(200, "")

	slow := &slowProvider{Provider: e.provider, asked: make(chan struct{}), answer: make(chan struct{})}
	b, err := gombit.Open(e.db.DB, gombit.Config{
		Catalog: catalog(t), App: "shop", Getenv: func(name string) string { return settings[name] }, Provider: slow, Clock: e.clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := appConfig(config.AuthModeCookie)
	app, err := framework.New(framework.WithConfig(cfg), framework.WithDatabase(e.db), b.Option(cfg))
	if err != nil {
		t.Fatal(err)
	}
	stopping, closed := make(chan struct{}), make(chan struct{})
	app.OnStop(func(context.Context) error { close(closed); return nil }) // closes the database
	if err := b.Mount(app, gombit.Options{Subject: gombit.ByUser}); err != nil {
		t.Fatal(err)
	}
	app.OnStop(func(context.Context) error { close(stopping); return nil })
	stop := run(t, app)
	<-slow.asked
	stopped := make(chan struct{})
	go func() { defer close(stopped); stop() }()
	<-stopping
	select {
	case <-closed:
		t.Error("the database was closed during the background work")
	case <-time.After(50 * time.Millisecond): // long enough to catch a hook that does not wait
	}
	close(slow.answer)
	<-stopped
	if got, err := b.Entitlements(context.Background(), billing.SubjectRef{Kind: "user", ID: "1"}); err != nil || got.Plan != "pro" {
		t.Errorf("the result of the last call was lost: %+v, %v", got, err)
	}
}

// Billing never keeps the application from starting.
func TestStart_WarnsOnly(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		setup setup
		drop  bool
		want  string
	}{
		"not activated": {setup: setup{inactive: true}, want: "gombit billing activate"},
		"no tables":     {drop: true, want: "migrations"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, test.setup)
			if test.drop {
				if err := e.db.Migrator().DropTable(&gormstore.Offer{}); err != nil {
					t.Fatal(err)
				}
			}
			stop := run(t, e.app)
			defer stop()
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				for _, entry := range e.logs.All() {
					if strings.Contains(entry.Message, test.want) {
						return
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("logs = %+v, want %q", e.logs.All(), test.want)
				}
			}
		})
	}
}

// Stop hooks run too if an earlier start hook failed.
func TestStop_WithoutStart(t *testing.T) {
	t.Parallel()
	b, err := open(t, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := appConfig(config.AuthModeCookie)
	app, err := framework.New(framework.WithConfig(cfg), framework.WithDatabase(openDB(t)), b.Option(cfg))
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("another hook failed")
	app.OnStart(func(context.Context) error { return failed })
	if err := b.Mount(app, gombit.Options{Subject: gombit.ByUser}); err != nil {
		t.Fatal(err)
	}
	if err := framework.RunContext(context.Background(), app); !errors.Is(err, failed) || strings.Contains(err.Error(), "background work") {
		t.Errorf("RunContext = %v", err)
	}
}
