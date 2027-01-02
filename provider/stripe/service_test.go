package stripe_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// newStore returns an empty store on SQLite.
func newStore(t *testing.T, clock billing.Clock) *gormstore.Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+filepath.Join(t.TempDir(), "billing.db")+"?_foreign_keys=1"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	if err := db.AutoMigrate(gormstore.Models()...); err != nil {
		t.Fatal(err)
	}
	store, err := gormstore.New(db, namespace, clock)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// The whole path of a checkout: service, database, the real SDK, and a scripted
// Stripe that keeps its documented promises about idempotency keys.
func TestService_Checkout(t *testing.T) {
	clock := billingtest.NewClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	store := newStore(t, clock)

	a, provider := newAPI(t)
	validAccount(t, a)
	var customers, sessions []object
	created := func(r request, object func(testing.TB, string, billing.OperationID) object, id string, all *[]object) (int, any) {
		o := object(t, id, billing.OperationID(r.Form.Get("metadata[gombit_billing_operation]")))
		*all = append(*all, o)
		return 200, o
	}
	newCustomer := idempotent(func(r request) (int, any) { return created(r, customerObject, "cus_1", &customers) })
	// The first answer is a 500, which Stripe repeats, although the session exists.
	newSession := idempotent(func(r request) (int, any) {
		created(r, sessionObject, "cs_1", &sessions)
		return 500, failure("api_error", "")
	})
	lost := 1
	a.handle("POST /v1/customers", func(r request) (int, any) {
		status, body := newCustomer(r)
		if lost--; lost >= 0 {
			return 0, errors.New("connection lost")
		}
		return status, body
	})
	a.handle("POST /v1/checkout/sessions", newSession)
	a.handle("GET /v1/checkout/sessions", func(request) (int, any) { return 200, list(false, sessions...) })
	a.on("GET /v1/subscriptions", 200, list(false))

	start := func(successURL string) (billing.CheckoutSession, error) {
		service, err := billing.New(billing.Config{
			Bindings: bindings(t), Provider: provider, Store: store, Clock: clock,
			PortalReturnURL: "https://app.example/billing", CheckoutSuccessURL: successURL, CheckoutCancelURL: "https://app.example/plans",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Activate(ctx, "operator:7"); err != nil {
			t.Fatal(err)
		}
		offer := bindings(t).Catalog().Offers()[0].Key
		return service.Checkout(ctx, billing.Purchase{Subject: billing.SubjectRef{Kind: "user", ID: "42"}, Offer: offer, RequestKey: "click-1"})
	}
	for attempt, count := range []struct{ customers, sessions int }{{1, 0}, {1, 1}} {
		if _, err := start("https://app.example/done"); !errors.Is(err, billing.ErrUnavailable) {
			t.Fatalf("attempt %d: error = %v, want ErrUnavailable", attempt, err)
		}
		if len(customers) != count.customers || len(sessions) != count.sessions {
			t.Fatalf("attempt %d: %d customers and %d sessions", attempt, len(customers), len(sessions))
		}
	}
	session, err := start("https://app.example/changed")
	if err != nil || session.URL != sessions[0]["url"] {
		t.Errorf("session = %+v, %v, want the one that exists", session, err)
	}
	if len(customers) != 1 || len(sessions) != 1 {
		t.Errorf("%d customers and %d sessions, want one each", len(customers), len(sessions))
	}
	for _, r := range a.requests {
		if r.Method == "POST" && r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("POST %s was sent without a key", r.Path)
		}
	}
}

// The whole path from a payment to access and back: signed deliveries over HTTP, the
// database, the real SDK, and a scripted Stripe.
func TestService_Webhook(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := billingtest.NewClock(now)
	a, provider := newAPI(t)
	validAccount(t, a)
	service, err := billing.New(billing.Config{
		Bindings: bindings(t), Provider: provider, Store: newStore(t, clock), Clock: clock,
		PortalReturnURL: "https://app.example/billing", CheckoutSuccessURL: "https://app.example/done", CheckoutCancelURL: "https://app.example/plans",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Activate(ctx, "operator:7"); err != nil {
		t.Fatal(err)
	}
	handler, err := newWebhook(t).Handler(service)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	deliver := func(event object) {
		t.Helper()
		body := encode(t, event)
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Stripe-Signature", sign(body, signingSecret, 0))
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("status %d", response.StatusCode)
		}
	}
	user := billing.SubjectRef{Kind: "user", ID: "42"}
	wantPlan := func(plan billing.PlanKey, reason billing.AccessReason) {
		t.Helper()
		got, err := service.Entitlements(ctx, user)
		if err != nil || got.Plan != plan || got.Reason != reason {
			t.Fatalf("Entitlements = %+v, %v, want %s because of %s", got, err, plan, reason)
		}
	}

	var session object
	a.handle("POST /v1/customers", func(r request) (int, any) {
		return 200, customerObject(t, "cus_1", billing.OperationID(r.Form.Get("metadata[gombit_billing_operation]")))
	})
	a.handle("POST /v1/checkout/sessions", func(r request) (int, any) {
		session = sessionObject(t, "cs_1", billing.OperationID(r.Form.Get("metadata[gombit_billing_operation]")))
		return 200, session
	})
	a.on("GET /v1/subscriptions", 200, list(false))
	if _, err := service.Checkout(ctx, billing.Purchase{Subject: user, Offer: "pro-monthly-usd-v1", RequestKey: "click-1"}); err != nil {
		t.Fatal(err)
	}

	end := now.Add(30 * 24 * time.Hour).Unix()
	a.on("GET /v1/invoices", 200, list(false, settled(t, charge(t, "price_1", now, now.Add(30*24*time.Hour)))))
	paid := func() object {
		return paidSubscription(t).with(object{"items": items(item(t).with(object{"current_period_end": end}))})
	}
	session.with(object{"status": "complete", "subscription": paid()["id"]})
	a.on("GET /v1/checkout/sessions/cs_1", 200, session)
	a.on("GET /v1/subscriptions", 200, list(false, paid()))
	// The second event is older than the first, and says the opposite of it.
	deliver(eventObject(t, "customer.subscription.updated", paid()).with(object{"id": "evt_2"}))
	deliver(eventObject(t, "customer.subscription.created", paid().with(object{"status": "incomplete"})))
	deliver(eventObject(t, "checkout.session.completed", session).with(object{"id": "evt_3"}))
	deliver(eventObject(t, "checkout.session.completed", session).with(object{"id": "evt_3"}))
	wantPlan("free", billing.ReasonNoSubscription)
	if n, err := service.ProcessEvents(ctx, 10); n != 3 || err != nil {
		t.Fatalf("ProcessEvents = %d, %v, want 3", n, err)
	}
	wantPlan("pro", billing.ReasonActive)

	a.on("GET /v1/subscriptions", 200, list(false, paid().with(object{"status": "past_due"})))
	deliver(eventObject(t, "invoice.payment_failed", paidInvoice(t)).with(object{"id": "evt_4"}))
	if n, err := service.ProcessEvents(ctx, 10); n != 1 || err != nil {
		t.Fatalf("ProcessEvents = %d, %v, want 1", n, err)
	}
	wantPlan("free", billing.ReasonDelinquent)
}
