package server_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// merchant is what happens at Stripe: on its pages, and in its account.
type merchant interface {
	// pay completes the checkout on the page with this address.
	pay(url string)
	// switchToAnnual and cancel are what customers do in the Portal.
	switchToAnnual(portal string)
	cancel(portal string)
	// end ends the subscription now, while the application is not running.
	end()
	// patience is how long to wait for the result of any of these.
	patience() time.Duration
}

// subscriptionLife goes from signing up to the end of the subscription. TestSubscriptionLife
// runs it with a scripted Stripe, and TestSandboxLife with the real one.
func subscriptionLife(t *testing.T, s *site, m merchant) {
	t.Helper()
	ada, bob := s.signUp("ada@example.com"), s.signUp("bob@example.com")
	bob.create("Bob's secret").want(200)

	// Free: three projects and no export.
	s.visitor().get("/billing/plans").want(200, `"pro-monthly-usd-v1"`, `"amount_minor":1900`)
	ada.get("/billing/status").want(200, `"plan":"free"`, `"projects":3`)
	for _, name := range []string{"One", "=HYPERLINK(1)", "Three"} {
		ada.create(name).want(200)
	}
	ada.create("Four").want(403, `"plan_required"`, "the free plan allows 3 projects")
	ada.get("/projects/export").want(403, `"plan_required"`)

	// Checkout. Asking again returns the same page, and coming back from it grants nothing.
	purchase := map[string]string{"offer": "pro-monthly-usd-v1", "request_key": "a"}
	page := ada.post("/billing/checkout", purchase).want(200).url()
	if again := ada.post("/billing/checkout", purchase).want(200).url(); again != page {
		t.Errorf("the same request led to %s and then to %s", page, again)
	}
	ada.get("/billing/status?checkout=done").want(200, `"plan":"free"`)
	ada.create("Four").want(403)

	// The signed event makes the application ask for the current state.
	m.pay(page)
	ada.waitFor(m.patience(), `"plan":"pro"`, `"canceling":false`)
	s.wantOffer("pro-monthly-usd-v1", m.patience())
	ada.create("Four").want(200)
	export := ada.get("/projects/export").want(200, "id,name,created_at\n2,One,", "'=HYPERLINK(1)")
	if strings.Contains(export.Body, "Bob") {
		t.Errorf("Ada's export has Bob's project:\n%s", export.Body)
	}
	if got := export.Header.Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	ada.post("/billing/checkout", map[string]string{"offer": "pro-annual-usd-v1", "request_key": "b"}).want(409, `"already_subscribed"`)

	// Bob has the same free plan as before, and none of Ada's projects.
	bob.get("/billing/status").want(200, `"plan":"free"`)
	bob.post("/billing/portal", nil).want(404)
	bob.get("/projects").want(200, `"total":1`, "Bob's secret")
	bob.get("/projects/export").want(403)
	bob.send("DELETE", "/projects/2", nil).want(404)

	m.switchToAnnual(ada.post("/billing/portal", nil).want(200).url())
	s.wantOffer("pro-annual-usd-v1", m.patience())
	ada.get("/billing/status").want(200, `"plan":"pro"`)

	// A canceled subscription stays until the end of the period, also over a restart.
	m.cancel(ada.post("/billing/portal", nil).want(200).url())
	ada.waitFor(m.patience(), `"plan":"pro"`, `"canceling":true`)
	s.stop()
	// The event of the end is lost, because nobody is there to receive it.
	m.end()
	s.start()
	ada.signIn("ada@example.com")
	ada.get("/billing/status").want(200, `"plan":"pro"`)
	ada.create("Five").want(200)
	if err := s.billing.Service().Reconcile(context.Background(), billing.SubjectRef{Kind: "user", ID: "1"}, "test"); err != nil {
		t.Fatal(err)
	}

	// The end. Everything is still there, but nothing can be added.
	ada.get("/billing/status").want(200, `"plan":"free"`)
	ada.get("/projects").want(200, `"total":5`)
	ada.create("Six").want(403, `"plan_required"`)
	ada.get("/projects/export").want(403)
	for _, id := range []string{"2", "3", "4"} {
		ada.send("DELETE", "/projects/"+id, nil).want(204)
	}
	ada.create("Six").want(200)
	ada.create("Seven").want(403)
	ada.send("DELETE", "/projects/2", nil).want(404)
	ada.create("Seven").want(403) // a deletion that failed made no room
}

// url returns the link to Stripe in an answer.
func (a answer) url() string {
	a.t.Helper()
	var body struct{ Data struct{ URL string } }
	if err := json.Unmarshal([]byte(a.Body), &body); err != nil || !strings.HasPrefix(body.Data.URL, "https://") {
		a.t.Fatalf("there is no link in %s: %v", a.Body, err)
	}
	return body.Data.URL
}

// wantOffer waits until the only subscriber has this offer.
func (s *site) wantOffer(offer string, limit time.Duration) {
	s.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		var access gormstore.Access
		if err := s.app.DB().Where("offer_key <> ''").Take(&access).Error; err == nil && string(access.OfferKey) == offer {
			return
		} else if time.Now().After(deadline) {
			s.t.Fatalf("access = %+v, %v, want the offer %s", access, err, offer)
		}
		time.Sleep(20 * time.Millisecond) // between two looks; it decides nothing
	}
}

// scripted is Stripe as billingtest imitates it, with signed events.
type scripted struct {
	*site
	price string
}

func (m *scripted) subscription(status billing.SubscriptionStatus, canceling bool) string {
	customer := m.provider.Checkouts()[0].CustomerID
	m.provider.SetSubscriptions(customer, billing.Subscription{
		ID: "sub_1", CustomerID: customer, Mode: billing.ModeTest, Status: status, CancelAtPeriodEnd: canceling,
		Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard, LatestInvoice: billing.InvoicePaid,
		Items: []billing.SubscriptionItem{billingtest.PaidItem(m.price, m.clock.Now(), m.clock.Now().AddDate(0, 1, 0))},
	})
	return customer
}

func (m *scripted) pay(url string) {
	opened := m.provider.Checkouts()[0]
	if opened.URL != url {
		m.t.Errorf("the page is %s, want %s", url, opened.URL)
	}
	customer := m.subscription(billing.StatusActive, false)
	m.provider.SetCheckout(opened.ID, billing.CheckoutComplete, "sub_1")
	m.deliver("evt_1", customer)
}

func (m *scripted) switchToAnnual(string) {
	m.price = "price_year"
	m.deliver("evt_2", m.subscription(billing.StatusActive, false))
}
func (m *scripted) cancel(string)           { m.deliver("evt_3", m.subscription(billing.StatusActive, true)) }
func (m *scripted) end()                    { m.subscription(billing.StatusCanceled, false) }
func (m *scripted) patience() time.Duration { return 30 * time.Second }

func TestSubscriptionLife(t *testing.T) {
	t.Parallel()
	s := newSite(t, sqlite(t), settings)
	subscriptionLife(t, s, &scripted{site: s, price: "price_month"})
}
