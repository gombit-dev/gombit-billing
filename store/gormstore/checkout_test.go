package gormstore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// These tests run billing.Service on real databases, with the scripted provider.

const (
	monthly = billing.OfferKey("pro-monthly-usd-v1")
	annual  = billing.OfferKey("pro-annual-usd-v1")
	retired = billing.OfferKey("pro-monthly-usd-v0")
	day     = 24 * time.Hour
	// pastLease is longer than the service keeps an operation to itself.
	pastLease = 5 * time.Minute
)

// hooks is a provider whose methods a test can wrap.
type hooks struct {
	*billingtest.Provider
	createCheckout func(context.Context, billing.CheckoutRequest) (billing.Checkout, error)
	findCheckouts  func(context.Context, string, billing.OperationID) ([]billing.Checkout, error)
	findCustomers  func(context.Context, billing.OperationID) ([]billing.Customer, error)
	subscriptions  func(context.Context, string) (billing.SubscriptionList, error)
	checkout       func(context.Context, string) (billing.Checkout, error)
}

func (h *hooks) Checkout(ctx context.Context, id string) (billing.Checkout, error) {
	if h.checkout != nil {
		return h.checkout(ctx, id)
	}
	return h.Provider.Checkout(ctx, id)
}

func (h *hooks) Subscriptions(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
	if h.subscriptions != nil {
		return h.subscriptions(ctx, customerID)
	}
	return h.Provider.Subscriptions(ctx, customerID)
}

func (h *hooks) CreateCheckout(ctx context.Context, r billing.CheckoutRequest) (billing.Checkout, error) {
	if h.createCheckout != nil {
		return h.createCheckout(ctx, r)
	}
	return h.Provider.CreateCheckout(ctx, r)
}

func (h *hooks) FindCheckouts(ctx context.Context, customerID string, id billing.OperationID) ([]billing.Checkout, error) {
	if h.findCheckouts != nil {
		return h.findCheckouts(ctx, customerID, id)
	}
	return h.Provider.FindCheckouts(ctx, customerID, id)
}

func (h *hooks) FindCustomers(ctx context.Context, id billing.OperationID) ([]billing.Customer, error) {
	if h.findCustomers != nil {
		return h.findCustomers(ctx, id)
	}
	return h.Provider.FindCustomers(ctx, id)
}

// shop is an application with an activated configuration.
type shop struct {
	env
	*billing.Service
	provider *hooks
	config   billing.Config
}

func forEachShop(t *testing.T, test func(*testing.T, *shop)) {
	t.Helper()
	forEachDatabase(t, func(t *testing.T, e env) {
		s := newShop(t, e)
		if err := s.Activate(ctx, "operator:7"); err != nil {
			t.Fatal(err)
		}
		test(t, s)
	})
}

func newShop(t *testing.T, e env) *shop {
	t.Helper()
	catalog, err := billing.ParseCatalog([]byte(`{"version": 1, "default_plan": "free",
		"plans": [{"key": "free", "label": "Free"}, {"key": "pro", "label": "Pro"}],
		"offers": [
			{"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 1900, "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_MONTH"},
			{"key": "pro-annual-usd-v1", "plan": "pro", "amount_minor": 19000, "currency": "USD", "interval": "year", "price_ref": "BILLING_PRICE_YEAR"},
			{"key": "pro-monthly-usd-v0", "plan": "pro", "amount_minor": 900, "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_OLD", "archived": true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := billing.NewBindings(e.namespace, catalog, []billing.OfferBinding{
		{Offer: monthly, PriceID: "price_month"}, {Offer: annual, PriceID: "price_year"}, {Offer: retired, PriceID: "price_old"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &shop{env: e, provider: &hooks{Provider: billingtest.NewProvider(e.clock)}}
	s.provider.SetSetup(billing.ProviderSetup{
		Account: e.namespace.Account, Mode: e.namespace.Mode,
		Prices: []billing.ProviderPrice{
			{ID: "price_month", Active: true, AmountMinor: 1900, Currency: "USD", Interval: billing.IntervalMonth},
			{ID: "price_year", Active: true, AmountMinor: 19000, Currency: "USD", Interval: billing.IntervalYear},
			{ID: "price_old", AmountMinor: 900, Currency: "USD", Interval: billing.IntervalMonth},
		},
		Portal: billing.ProviderPortal{Active: true, CancelAtPeriodEnd: true},
	})
	s.config = billing.Config{
		Bindings: bindings, Provider: s.provider, Store: e.store, Clock: e.clock, PortalReturnURL: "https://app.example/billing",
		CheckoutSuccessURL: "https://app.example/billing/done", CheckoutCancelURL: "https://app.example/plans",
	}
	s.Service = s.process(t, nil)
	return s
}

// process is another instance of the application, with its configuration changed.
func (s *shop) process(t testing.TB, change func(*billing.Config)) *billing.Service {
	t.Helper()
	config := s.config
	if change != nil {
		change(&config)
	}
	service, err := billing.New(config)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func buy(key string) billing.Purchase {
	return billing.Purchase{Subject: user, Offer: monthly, RequestKey: key}
}

// wantCreated checks what exists at the provider, whether Billing knows it or not.
func (s *shop) wantCreated(t testing.TB, customers, checkouts int) {
	t.Helper()
	if c, o := s.provider.Customers(), s.provider.Checkouts(); len(c) != customers || len(o) != checkouts {
		t.Fatalf("the provider has customers %+v and checkouts %+v, want %d and %d", c, o, customers, checkouts)
	}
}

// operationsOf returns the stored operations of one kind, oldest first.
func (s *shop) operationsOf(t testing.TB, kind billing.OperationKind) []gormstore.Operation {
	t.Helper()
	return slices.DeleteFunc(rows[gormstore.Operation](t, s.env, "created_at, id"),
		func(o gormstore.Operation) bool { return string(o.Kind) != string(kind) })
}

func (s *shop) wantOperation(t testing.TB, kind billing.OperationKind, state billing.OperationState, code string) gormstore.Operation {
	t.Helper()
	all := s.operationsOf(t, kind)
	if len(all) == 0 {
		t.Fatalf("there is no %s operation", kind)
	}
	last := all[len(all)-1]
	if string(last.State) != string(state) || string(last.ErrorCode) != code || last.LeaseUntil != 0 {
		t.Fatalf("%s operation = %+v\nwant state %s, code %q and no lease", kind, last, state, code)
	}
	return last
}

func subscribed(status billing.SubscriptionStatus, customerID string) billing.Subscription {
	return billing.Subscription{
		ID: "sub_1", CustomerID: customerID, Mode: billing.ModeTest, Status: status,
		Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard,
		Items: []billing.SubscriptionItem{{PriceID: "price_month", Quantity: 1, PeriodEnd: start.Add(30 * day)}},
	}
}

func TestCheckout(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		session := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.wantCreated(t, 1, 1)
		customer, remote := s.provider.Customers()[0], s.provider.Checkouts()[0]
		if session.URL == "" || session.URL != remote.URL || session.Offer != monthly || !session.ExpiresAt.Equal(start.Add(day)) {
			t.Errorf("session = %+v, provider has %+v", session, remote)
		}
		want := billing.CheckoutRequest{
			Operation: session.Operation, CustomerID: customer.ID, PriceID: "price_month",
			SuccessURL: "https://app.example/billing/done", CancelURL: "https://app.example/plans",
		}
		if got := s.provider.CheckoutRequests(); len(got) != 1 || got[0] != want {
			t.Errorf("requests = %+v, want %+v", got, want)
		}
		stored := s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "")
		if string(stored.CheckoutID) != remote.ID || string(stored.CustomerID) != customer.ID {
			t.Errorf("stored = %+v", stored)
		}
		// Long before it expires, since the webhook about the payment can get lost.
		if wait := stored.DueAt.Time().Sub(start); wait < time.Minute || wait > 75*time.Second {
			t.Errorf("the checkout is looked at again after %v, want about a minute", wait)
		}
		if got := must[string](t)(s.store.Customer(ctx, user)); got != customer.ID {
			t.Errorf("linked customer = %q, want %q", got, customer.ID)
		}

		// The same click again, a second tab, and another instance all end up there.
		for name, call := range map[string]func() (billing.CheckoutSession, error){
			"same key":     func() (billing.CheckoutSession, error) { return s.Checkout(ctx, buy("click-1")) },
			"another key":  func() (billing.CheckoutSession, error) { return s.Checkout(ctx, buy("click-2")) },
			"new instance": func() (billing.CheckoutSession, error) { return s.process(t, nil).Checkout(ctx, buy("click-1")) },
		} {
			if again, err := call(); err != nil || again != session {
				t.Errorf("%s: %+v, %v, want %+v", name, again, err, session)
			}
		}

		other := buy("click-3")
		other.Offer = annual
		open, err := s.Checkout(ctx, other)
		wantErr(t, err, billing.ErrCheckoutOpen)
		if open != session {
			t.Errorf("the open checkout = %+v, want %+v", open, session)
		}
		other.RequestKey = "click-1"
		_, err = s.Checkout(ctx, other)
		wantErr(t, err, billing.ErrConflict)
		s.wantCreated(t, 1, 1)
		if _, err := s.store.Access(ctx, user); err != nil {
			t.Error(err)
		}
		if got := rows[gormstore.Access](t, s.env, "subject_id"); len(got) != 0 {
			t.Errorf("a checkout granted access: %+v", got)
		}
	})
}

func TestCheckout_RefusedBeforeTheProviderIsAsked(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		quarantined := billing.SubjectRef{Kind: "user", ID: "quarantined"}
		lease := must[billing.SubjectLease](t)(s.store.ClaimSubject(ctx, quarantined, worker, ttl))
		if err := s.store.Apply(ctx, lease, billing.Projection{Access: billing.Access{
			Plan: "free", Status: billing.StatusActive, Reason: billing.ReasonMultipleSubscriptions, Quarantined: true, ObservedAt: start,
		}}); err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, s.env)
		for name, test := range map[string]struct {
			change func(*billing.Purchase)
			want   error
		}{
			"subject":             {func(p *billing.Purchase) { p.Subject.ID = "" }, billing.ErrInvalidSubject},
			"unknown offer":       {func(p *billing.Purchase) { p.Offer = "pro-weekly-usd-v1" }, billing.ErrUnknownOffer},
			"price as offer":      {func(p *billing.Purchase) { p.Offer = "price_month" }, billing.ErrUnknownOffer},
			"archived offer":      {func(p *billing.Purchase) { p.Offer = retired }, billing.ErrOfferArchived},
			"no request key":      {func(p *billing.Purchase) { p.RequestKey = "" }, billing.ErrInvalidRequest},
			"quarantined subject": {func(p *billing.Purchase) { p.Subject = quarantined }, billing.ErrQuarantined},
		} {
			purchase := buy("click-1")
			test.change(&purchase)
			if session, err := s.Checkout(ctx, purchase); !errors.Is(err, test.want) || session != (billing.CheckoutSession{}) {
				t.Errorf("%s: %+v, %v, want %v", name, session, err, test.want)
			}
		}
		rotated := *s.provider
		rotated.Provider = billingtest.NewProvider(s.clock)
		rotated.SetFingerprint("rotated")
		_, err := s.process(t, func(c *billing.Config) { c.Provider = &rotated }).Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrNotActivated)
		if after := snapshot(t, s.env); after != before {
			t.Errorf("something was stored:\n%s\nbefore:\n%s", after, before)
		}
		if n := s.provider.Calls(billingtest.OpCreateCustomer) + s.provider.Calls(billingtest.OpSubscriptions); n != 0 {
			t.Errorf("the provider was asked %d times", n)
		}
	})
}

func TestCheckout_AfterTheFirstIsOver(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		first := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.clock.Advance(day)
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrCheckoutClosed)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationExpired, "")
		second := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
		if second.URL == first.URL || second.Operation == first.Operation {
			t.Errorf("the expired checkout was reused: %+v", second)
		}

		// Expired without anyone noticing: the next click finds out by itself.
		s.clock.Advance(day)
		third := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-3")))
		s.wantCreated(t, 1, 3)

		// The customer pays. Another checkout would charge them twice.
		customerID := s.provider.Customers()[0].ID
		s.provider.SetCheckout(s.provider.Checkouts()[2].ID, billing.CheckoutComplete, "sub_1")
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		for range 2 {
			_, err = s.Checkout(ctx, buy("click-3"))
			wantErr(t, err, billing.ErrCheckoutClosed)
		}
		s.clock.Advance(time.Second)
		for range 2 {
			_, err = s.Checkout(ctx, buy("click-4"))
			wantErr(t, err, billing.ErrAlreadySubscribed)
		}
		s.wantOperation(t, billing.OperationCheckout, billing.OperationFailed, "already_subscribed")
		s.wantCreated(t, 1, 3)
		if third.Operation == second.Operation {
			t.Error("the third click reused the second operation")
		}
	})
}

func TestCheckout_ExistingSubscriptions(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-0")))
		s.clock.Advance(day)
		customerID := s.provider.Customers()[0].ID
		blocked := 0
		for i, test := range []struct {
			status billing.SubscriptionStatus
			want   error
		}{
			{billing.StatusActive, billing.ErrAlreadySubscribed},
			{billing.StatusPastDue, billing.ErrAlreadySubscribed},
			{billing.StatusUnpaid, billing.ErrAlreadySubscribed},
			{billing.StatusPaused, billing.ErrAlreadySubscribed},
			{billing.StatusIncomplete, billing.ErrAlreadySubscribed},
			{billing.StatusTrialing, billing.ErrAlreadySubscribed},
			{"new_status", billing.ErrQuarantined},
			{billing.StatusIncompleteExpired, nil},
			{billing.StatusCanceled, nil},
		} {
			s.provider.SetSubscriptions(customerID, subscribed(test.status, customerID))
			key := fmt.Sprintf("click-%d", i+1)
			_, err := s.Checkout(ctx, buy(key))
			if !errors.Is(err, test.want) {
				t.Errorf("%s: %v, want %v", test.status, err, test.want)
			}
			if test.want != nil {
				blocked++
				if _, again := s.Checkout(ctx, buy(key)); !errors.Is(again, test.want) {
					t.Errorf("%s: repeated: %v, want %v", test.status, again, test.want)
				}
			}
			s.clock.Advance(day)
		}
		if blocked != 7 {
			t.Errorf("%d were blocked", blocked)
		}
		s.wantCreated(t, 1, 3)
	})
}

// A response that gets lost must not lead to a second object.
func TestCheckout_LostResponses(t *testing.T) {
	lost := billingtest.Fault{Kind: billing.ProviderAmbiguous, AfterWrite: true}
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCustomer, lost, lost)
		s.provider.Fail(billingtest.OpCreateCheckout, lost)
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.wantOperation(t, billing.OperationCustomer, billing.OperationPending, "ambiguous")
		s.wantOperation(t, billing.OperationCheckout, billing.OperationPending, "ambiguous")
		s.wantCreated(t, 1, 0)

		// The customer is found by its operation. Then the checkout's answer is lost.
		_, err = s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.wantOperation(t, billing.OperationCustomer, billing.OperationSucceeded, "")
		s.wantCreated(t, 1, 1)

		// Not being able to look is not the same as finding nothing.
		creates := s.provider.Calls(billingtest.OpCreateCheckout)
		s.provider.Fail(billingtest.OpFindCheckouts, billingtest.Fault{Kind: billing.ProviderUnavailable})
		_, err = s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)

		// Long after the provider forgot the key, under another configured URL, and
		// for another click. Creating again would make a second one.
		s.clock.Advance(3 * day)
		s.provider.findCheckouts = func(ctx context.Context, customerID string, id billing.OperationID) ([]billing.Checkout, error) {
			found, err := s.provider.Provider.FindCheckouts(ctx, customerID, id)
			for i := range found {
				found[i].Status = billing.CheckoutOpen // but expired long ago
			}
			return found, err
		}
		changed := s.process(t, func(c *billing.Config) { c.CheckoutCancelURL = "https://app.example/other" })
		session := must[billing.CheckoutSession](t)(changed.Checkout(ctx, buy("click-2")))
		if session.URL != s.provider.Checkouts()[0].URL {
			t.Errorf("session = %+v, want the one that exists", session)
		}
		if due := s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "").DueAt.Time(); !due.Equal(s.clock.Now().Add(time.Minute)) {
			t.Errorf("due at %v, want a minute from now, not at once again", due)
		}
		if got := s.provider.Calls(billingtest.OpCreateCheckout); got != creates {
			t.Errorf("%d more attempts to create a checkout", got-creates)
		}
		s.wantCreated(t, 1, 1)
	})
}

// A new URL in the configuration makes the provider refuse the old key.
func TestCheckout_ChangedURLs(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderAmbiguous, AfterWrite: true})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		changed := s.process(t, func(c *billing.Config) { c.CheckoutSuccessURL = "https://app.example/other" })
		must[billing.CheckoutSession](t)(changed.Checkout(ctx, buy("click-1")))
		s.wantCreated(t, 1, 1)
	})
}

// Stripe repeats a 500 for as long as it remembers the key. Once it may have
// forgotten it, sending the key again would be a new request.
func TestCheckout_UnknownOutcomeIsQuarantined(t *testing.T) {
	stored := billingtest.Fault{Kind: billing.ProviderAmbiguous, Stored: true}
	for _, kind := range []billing.OperationKind{billing.OperationCustomer, billing.OperationCheckout} {
		t.Run(string(kind), func(t *testing.T) {
			forEachShop(t, func(t *testing.T, s *shop) {
				call := billingtest.OpCreateCustomer
				if kind == billing.OperationCheckout {
					call = billingtest.OpCreateCheckout
				}
				s.provider.Fail(call, stored)
				for range 22 {
					_, err := s.Checkout(ctx, buy("click-1"))
					wantErr(t, err, billing.ErrUnavailable)
					s.clock.Advance(time.Hour)
				}
				s.wantOperation(t, kind, billing.OperationPending, "ambiguous")
				s.clock.Advance(time.Hour) // 23 hours after the first attempt
				attempts := s.provider.Calls(call)
				for _, key := range []string{"click-1", "click-1", "click-2"} {
					_, err := s.Checkout(ctx, buy(key))
					wantErr(t, err, billing.ErrQuarantined)
					s.clock.Advance(time.Minute)
				}
				s.wantOperation(t, kind, billing.OperationQuarantined, "unknown_outcome")
				if got := s.provider.Calls(call); got != attempts {
					t.Errorf("%s was called %d more times", call, got-attempts)
				}
			})
		})
	}
}

// During an outage nothing is created, so nothing has to be quarantined after it.
func TestCheckout_LongOutage(t *testing.T) {
	for _, call := range []string{billingtest.OpCreateCustomer, billingtest.OpSubscriptions, billingtest.OpCreateCheckout} {
		for _, kind := range []billing.ProviderErrorKind{billing.ProviderUnavailable, billing.ProviderRateLimited, billing.ProviderMisconfigured} {
			t.Run(call+"/"+string(kind), func(t *testing.T) {
				forEachShop(t, func(t *testing.T, s *shop) {
					var failure *billing.ProviderError
					for range 3 {
						s.provider.Fail(call, billingtest.Fault{Kind: kind})
						if _, err := s.Checkout(ctx, buy("click-1")); !errors.As(err, &failure) || failure.Kind != kind {
							t.Fatalf("error = %v, want %s", err, kind)
						}
						s.wantOperation(t, billing.OperationCheckout, billing.OperationPending, string(kind))
						s.clock.Advance(7*time.Hour + 50*time.Minute)
					}
					// Later than an operation whose outcome is unknown could go on.
					must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
					s.wantCreated(t, 1, 1)
				})
			})
		}
	}
	// The user gave up long ago. Nobody would see a checkout created now.
	t.Run("abandoned", func(t *testing.T) {
		forEachShop(t, func(t *testing.T, s *shop) {
			s.provider.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderUnavailable})
			_, err := s.Checkout(ctx, buy("click-1"))
			wantErr(t, err, billing.ErrUnavailable)
			s.clock.Advance(day)
			_, err = s.Checkout(ctx, buy("click-1"))
			wantErr(t, err, billing.ErrCheckoutClosed)
			s.wantOperation(t, billing.OperationCheckout, billing.OperationFailed, "abandoned")
			must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
			s.wantCreated(t, 1, 1)
		})
	})
}

func TestCheckout_Rejected(t *testing.T) {
	rejected := billingtest.Fault{Kind: billing.ProviderRejected}
	forEachShop(t, func(t *testing.T, s *shop) {
		// The subject's only customer operation has to stay usable.
		s.provider.Fail(billingtest.OpCreateCustomer, rejected)
		var failure *billing.ProviderError
		if _, err := s.Checkout(ctx, buy("click-1")); !errors.As(err, &failure) || failure.Kind != billing.ProviderRejected {
			t.Fatalf("error = %v, want the rejection", err)
		}
		s.wantOperation(t, billing.OperationCustomer, billing.OperationPending, "rejected")

		s.provider.Fail(billingtest.OpCreateCheckout, rejected)
		if _, err := s.Checkout(ctx, buy("click-1")); !errors.As(err, &failure) || failure.Kind != billing.ProviderRejected {
			t.Fatalf("error = %v, want the rejection", err)
		}
		s.wantOperation(t, billing.OperationCheckout, billing.OperationFailed, "rejected")
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrCheckoutClosed)
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
		s.wantCreated(t, 1, 1)
	})
}

func TestCheckout_SeveralMatchesAreQuarantined(t *testing.T) {
	lost := billingtest.Fault{Kind: billing.ProviderAmbiguous}
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCheckout, lost)
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.provider.findCheckouts = func(_ context.Context, customerID string, id billing.OperationID) ([]billing.Checkout, error) {
			one := billing.Checkout{ID: "cs_1", Operation: id, CustomerID: customerID, Status: billing.CheckoutOpen, URL: "https://provider.invalid/1"}
			two := one
			two.ID = "cs_2"
			return []billing.Checkout{one, two}, nil
		}
		for _, key := range []string{"click-1", "click-2"} {
			_, err = s.Checkout(ctx, buy(key))
			wantErr(t, err, billing.ErrQuarantined)
		}
		s.wantOperation(t, billing.OperationCheckout, billing.OperationQuarantined, "multiple_checkouts")

		other := buy("click-1")
		other.Subject.ID = "43"
		s.provider.Fail(billingtest.OpCreateCustomer, lost, lost)
		s.provider.findCustomers = func(_ context.Context, id billing.OperationID) ([]billing.Customer, error) {
			return []billing.Customer{{ID: "cus_1", Operation: id}, {ID: "cus_2", Operation: id}}, nil
		}
		_, err = s.Checkout(ctx, other)
		wantErr(t, err, billing.ErrUnavailable)
		_, err = s.Checkout(ctx, other)
		wantErr(t, err, billing.ErrQuarantined)
		quarantined := slices.ContainsFunc(s.operationsOf(t, billing.OperationCustomer), func(o gormstore.Operation) bool {
			return o.State == "quarantined" && o.ErrorCode == "multiple_customers"
		})
		if _, err := s.store.Customer(ctx, other.Subject); !quarantined || !errors.Is(err, billing.ErrNotFound) {
			t.Errorf("quarantined = %t, linked customer: %v", quarantined, err)
		}

		// A customer that belongs to somebody else is never linked again.
		third := buy("click-1")
		third.Subject.ID = "44"
		linked := must[string](t)(s.store.Customer(ctx, user))
		s.provider.Fail(billingtest.OpCreateCustomer, lost, lost)
		s.provider.findCustomers = func(_ context.Context, id billing.OperationID) ([]billing.Customer, error) {
			return []billing.Customer{{ID: linked, Operation: id}}, nil
		}
		_, err = s.Checkout(ctx, third)
		wantErr(t, err, billing.ErrUnavailable)
		_, err = s.Checkout(ctx, third)
		wantErr(t, err, billing.ErrQuarantined)
		_, err = s.store.Customer(ctx, third.Subject)
		wantErr(t, err, billing.ErrNotFound)
	})
}

// The process dies before one statement after the other. Nothing it did at the
// provider may be lost or done twice.
func TestCheckout_CrashAnywhere(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		count, dead := 0, 0
		store := s.watchedStore(t, func(tx *gorm.DB) {
			if count++; dead > 0 && count >= dead {
				_ = tx.AddError(errInjected)
			}
		})
		for dead = 1; dead < 200; dead++ {
			purchase := buy("click-1")
			purchase.Subject.ID = fmt.Sprintf("crash-%d", dead)
			count = 0
			crashing := s.process(t, func(c *billing.Config) { c.Store = store })
			session, err := crashing.Checkout(ctx, purchase)
			if err == nil {
				if dead < 20 {
					t.Errorf("only %d statements were reached", dead-1)
				}
				return
			}
			if session != (billing.CheckoutSession{}) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("crash at %d: %+v, %v", dead, session, err)
			}
			remote := s.provider.Checkouts()

			s.clock.Advance(pastLease)
			recovered := must[billing.CheckoutSession](t)(s.Checkout(ctx, purchase))
			s.wantCreated(t, dead, dead)
			if len(remote) == dead && recovered.URL != remote[dead-1].URL {
				t.Fatalf("crash at %d: a second checkout replaced the first", dead)
			}
		}
		t.Fatal("it never succeeded")
	})
}

func TestCheckout_ConcurrentRequests(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		processes := []*billing.Service{
			s.Service, s.process(t, func(c *billing.Config) { c.Store = s.newStore(t, s.namespace) }),
		}
		for i, key := range []func(int) string{
			func(int) string { return "click" },
			func(i int) string { return fmt.Sprintf("click-%d", i) },
		} {
			purchase := buy("")
			purchase.Subject.ID = fmt.Sprintf("parallel-%d", i)
			var mu sync.Mutex
			urls := map[string]bool{}
			var wg sync.WaitGroup
			for n := range 12 {
				wg.Go(func() {
					p := purchase
					p.RequestKey = key(n)
					session, err := processes[n%2].Checkout(ctx, p)
					mu.Lock()
					defer mu.Unlock()
					if err == nil {
						urls[session.URL] = true
					} else if !errors.Is(err, billing.ErrUnavailable) {
						t.Errorf("%v", err)
					}
				})
			}
			wg.Wait()
			s.clock.Advance(pastLease) // a busy database can keep a lease from being ended
			p := purchase
			p.RequestKey = key(0)
			urls[must[billing.CheckoutSession](t)(s.Checkout(ctx, p)).URL] = true
			if len(urls) != 1 {
				t.Errorf("different checkouts were handed out: %v", urls)
			}
			s.wantCreated(t, i+1, i+1)
		}
	})
}

// A worker that is slower than its lease must not overwrite the one that took over.
func TestCheckout_SlowWorker(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		var fast billing.CheckoutSession
		other := s.process(t, nil)
		s.provider.createCheckout = func(ctx context.Context, r billing.CheckoutRequest) (billing.Checkout, error) {
			s.provider.createCheckout = nil
			s.clock.Advance(pastLease)
			fast = must[billing.CheckoutSession](t)(other.Checkout(context.Background(), buy("click-1")))
			return s.provider.Provider.CreateCheckout(ctx, r)
		}
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.wantCreated(t, 1, 1)
		if again := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1"))); again != fast {
			t.Errorf("session = %+v, want %+v", again, fast)
		}
	})
}

// The user closes the tab while the provider answers.
func TestCheckout_CanceledRequestKeepsTheResult(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		s.provider.createCheckout = func(call context.Context, r billing.CheckoutRequest) (billing.Checkout, error) {
			if deadline, ok := call.Deadline(); !ok || time.Until(deadline) > 2*time.Minute {
				t.Errorf("deadline = %v, %t, want one within the lease", deadline, ok)
			}
			checkout, err := s.provider.Provider.CreateCheckout(call, r)
			cancel()
			return checkout, err
		}
		_, _ = s.Checkout(ctx, buy("click-1"))
		s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "")
	})
}

func TestRecoverOperations(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		recovered := func(want int) {
			t.Helper()
			if got, err := s.RecoverOperations(ctx, 10); got != want || err != nil {
				t.Fatalf("RecoverOperations = %d, %v, want %d", got, err, want)
			}
		}
		recovered(0)
		s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderAmbiguous, AfterWrite: true})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		recovered(0) // not due yet
		s.clock.Advance(2 * time.Minute)
		recovered(1)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "")
		s.wantCreated(t, 1, 1)
		recovered(0)
		s.clock.Advance(day)
		recovered(1)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationExpired, "")
		recovered(0)

		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
		s.provider.SetCheckout(s.provider.Checkouts()[1].ID, billing.CheckoutComplete, "sub_1")
		s.clock.Advance(day)
		recovered(1)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationSucceeded, "")
		if got := rows[gormstore.Access](t, s.env, "subject_id"); len(got) != 0 {
			t.Errorf("a finished checkout granted access: %+v", got)
		}

		// Someone else is working on it.
		operation := must[billing.Operation](t)(s.store.BeginOperation(ctx, billing.Intent{
			Subject: user, Kind: billing.OperationCheckout, RequestKey: "click-3", Offer: monthly, PriceID: "price_month",
		}))
		s.clock.Advance(billing.OperationGrace)
		must[billing.OperationLease](t)(s.store.ClaimOperation(ctx, operation.ID, worker, ttl))
		recovered(0)
	})
}

// Work that keeps failing waits longer and longer, and never blocks other work.
func TestRecoverOperations_Backoff(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderAmbiguous, Stored: true})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		var waits []time.Duration
		for range 9 {
			due := s.wantOperation(t, billing.OperationCheckout, billing.OperationPending, "ambiguous").DueAt.Time()
			waits = append(waits, due.Sub(s.clock.Now()))
			s.clock.Advance(due.Sub(s.clock.Now()))
			if n, err := s.RecoverOperations(ctx, 10); n != 1 || !errors.Is(err, billing.ErrUnavailable) {
				t.Fatalf("RecoverOperations = %d, %v", n, err)
			}
		}
		for i, wait := range waits {
			base := min(time.Minute<<i, time.Hour)
			if wait < base || wait > base*5/4 {
				t.Errorf("wait %d = %v, want %v and up to a quarter more", i, wait, base)
			}
		}
		s.clock.Advance(day)
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || !errors.Is(err, billing.ErrQuarantined) {
			t.Errorf("RecoverOperations = %d, %v, want the quarantine reported", n, err)
		}
		if n, err := s.RecoverOperations(ctx, 10); n != 0 || err != nil {
			t.Errorf("RecoverOperations = %d, %v, want nothing left", n, err)
		}
	})
}

func TestRecoverOperations_Stops(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		for i := range 3 {
			p := buy("click-1")
			p.Subject.ID = fmt.Sprint(i)
			must[billing.CheckoutSession](t)(s.Checkout(ctx, p))
		}
		s.clock.Advance(day)
		if n, err := s.RecoverOperations(ctx, 1); n != 1 || err != nil {
			t.Errorf("RecoverOperations = %d, %v, want only one", n, err)
		}
		before := s.provider.Calls(billingtest.OpCheckout)
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderRateLimited})
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("rate limited: RecoverOperations = %d, %v, want it to stop", n, err)
		}
		if got := s.provider.Calls(billingtest.OpCheckout); got != before+1 {
			t.Errorf("rate limited: %d calls", got-before)
		}
		// The one that was limited waits. An outage does not stop the other.
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderUnavailable})
		s.clock.Advance(2 * time.Hour)
		if n, err := s.RecoverOperations(ctx, 10); n != 2 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("outage: RecoverOperations = %d, %v, want both tried", n, err)
		}

		s.provider.SetFingerprint("rotated")
		_, err := s.process(t, nil).RecoverOperations(ctx, 10)
		wantErr(t, err, billing.ErrNotActivated)
		_, err = s.RecoverOperations(ctx, 0)
		wantErr(t, err, billing.ErrInvalidRequest)
	})
}

// An operation that waited is checked against the catalog of today.
func TestRecoverOperations_OfferNoLongerOnSale(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		for _, intent := range []billing.Intent{
			{Offer: retired, PriceID: "price_old"}, {Offer: monthly, PriceID: "price_before"}, {Offer: "removed-v1", PriceID: "price_1"},
		} {
			intent.Subject, intent.Kind, intent.RequestKey = user, billing.OperationCheckout, string(intent.Offer)
			must[billing.Operation](t)(s.store.BeginOperation(ctx, intent))
			s.clock.Advance(time.Hour)
			if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil {
				t.Errorf("%s: RecoverOperations = %d, %v", intent.Offer, n, err)
			}
			s.wantOperation(t, billing.OperationCheckout, billing.OperationFailed, "offer_unavailable")
		}
		if got := s.provider.Calls(billingtest.OpCreateCheckout); got != 0 {
			t.Errorf("%d checkouts were created", got)
		}
	})
}

// An open checkout is looked at less and less often, and at the moment it expires.
func TestRecoverOperations_OpenCheckout(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		session := must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		looks := 0
		for ; ; looks++ {
			stored := s.operationsOf(t, billing.OperationCheckout)[0]
			if stored.State == "expired" {
				break
			}
			// Two looks are never closer than a minute, also just before it expires.
			if due := stored.DueAt.Time(); due.After(session.ExpiresAt) && !due.Equal(s.clock.Now().Add(time.Minute)) {
				t.Fatalf("due at %v, after it expires, looked at %v", due, s.clock.Now())
			}
			s.clock.Advance(stored.DueAt.Time().Sub(s.clock.Now()))
			if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil {
				t.Fatalf("RecoverOperations = %d, %v", n, err)
			}
		}
		if looks < 20 || looks > 35 || s.clock.Now().After(session.ExpiresAt.Add(75*time.Second)) {
			t.Errorf("%d looks until %v", looks, s.clock.Now())
		}
	})
}

// claimedStore lets another worker claim what it just listed as due.
type claimedStore struct{ billing.Store }

func (s claimedStore) DueSubjects(ctx context.Context, limit int) ([]billing.SubjectRef, error) {
	due, err := s.Store.DueSubjects(ctx, limit)
	for _, subject := range due {
		_, claimed := s.ClaimSubject(ctx, subject, worker, ttl)
		err = errors.Join(err, claimed)
	}
	return due, err
}

func (s claimedStore) DueOperations(ctx context.Context, limit int) ([]billing.OperationID, error) {
	ids, err := s.Store.DueOperations(ctx, limit)
	for _, id := range ids {
		_, claimed := s.ClaimOperation(ctx, id, worker, ttl)
		err = errors.Join(err, claimed)
	}
	return ids, err
}

func TestRecoverOperations_LeavesWorkOfOthersAlone(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.clock.Advance(day)
		service := s.process(t, func(c *billing.Config) { c.Store = claimedStore{s.store} })
		if n, err := service.RecoverOperations(ctx, 10); n != 0 || err != nil {
			t.Errorf("RecoverOperations = %d, %v, want nothing done and no error", n, err)
		}
	})
}

// A price that the provider refuses ends the checkout, but not silently.
func TestRecoverOperations_ReportsRejections(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCheckout,
			billingtest.Fault{Kind: billing.ProviderUnavailable}, billingtest.Fault{Kind: billing.ProviderRejected})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.clock.Advance(time.Hour)
		var failure *billing.ProviderError
		n, err := s.RecoverOperations(ctx, 10)
		if n != 1 || !errors.As(err, &failure) || failure.Kind != billing.ProviderRejected {
			t.Errorf("RecoverOperations = %d, %v, want the rejection", n, err)
		}
		if id := s.operationsOf(t, billing.OperationCheckout)[0].ID; err != nil && !strings.Contains(err.Error(), string(id)) {
			t.Errorf("the error does not name operation %s: %v", id, err)
		}
		s.wantOperation(t, billing.OperationCheckout, billing.OperationFailed, "rejected")
	})
}

func TestCheckout_MissingAtTheProvider(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderUnavailable})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "unavailable")
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderNotFound})
		_, err = s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrQuarantined)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationQuarantined, "checkout_missing")
	})
}
