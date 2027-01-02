package gormstore_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// A customer can pay on a page that was opened before sales were stopped, and the webhook can
// get lost. The plan has to arrive anyway.
func TestStopped_PaidCheckoutIsFound(t *testing.T) {
	forEachStop(t, func(t *testing.T, s *shop, stop func() func()) {
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		stop()
		customerID, checkout := s.provider.Customers()[0].ID, s.provider.Checkouts()[0]
		s.provider.SetCheckout(checkout.ID, billing.CheckoutComplete, "sub_1")
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))

		s.clock.Advance(2 * time.Minute)
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil {
			t.Fatalf("RecoverOperations = %d, %v, want the open checkout", n, err)
		}
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationSucceeded, "")
		s.wantCreated(t, 1, 1)
	})
}

// A service refuses a store of another environment: it would read the plans of others.
func TestNew_StoreOfAnotherNamespace(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		s := newShop(t, e)
		for name, change := range map[string]func(*billing.Namespace){
			"account":  func(n *billing.Namespace) { n.Account = "acct_other" },
			"mode":     func(n *billing.Namespace) { n.Mode = billing.ModeLive },
			"app":      func(n *billing.Namespace) { n.App = "other" },
			"provider": func(n *billing.Namespace) { n.Provider = "other" },
		} {
			other := e.namespace
			change(&other)
			config := s.config
			config.Store = e.newStore(t, other)
			if service, err := billing.New(config); service != nil || !errors.Is(err, billing.ErrNamespaceMismatch) {
				t.Errorf("another %s: New = %v, %v, want ErrNamespaceMismatch", name, service, err)
			}
		}
	})
}

// forEachStop runs test with each way to stop sales. stop returns the function that allows
// them again.
func forEachStop(t *testing.T, test func(t *testing.T, s *shop, stop func() (resume func()))) {
	t.Helper()
	for name, ways := range map[string]func(*shop) (stop, resume func(context.Context, string) error){
		"deactivated": func(s *shop) (stop, resume func(context.Context, string) error) { return s.Deactivate, s.Activate },
		"suspended":   func(s *shop) (stop, resume func(context.Context, string) error) { return s.SuspendSales, s.ResumeSales },
	} {
		t.Run(name, func(t *testing.T) {
			forEachShop(t, func(t *testing.T, s *shop) {
				stop, resume := ways(s)
				call := func(f func(context.Context, string) error) {
					t.Helper()
					s.clock.Advance(time.Second)
					if err := f(ctx, operator); err != nil {
						t.Fatal(err)
					}
				}
				test(t, s, func() func() {
					t.Helper()
					call(stop)
					return func() { t.Helper(); call(resume) }
				})
			})
		})
	}
}

// stopped reports whether err is one of the two refusals.
func stopped(err error) bool {
	return errors.Is(err, billing.ErrSalesSuspended) || errors.Is(err, billing.ErrNotActivated)
}

// Whatever state an operation is in, nothing new is created for it while sales are stopped.
// What exists already is found, and the rest goes on afterwards.
func TestStopped_CreatesNothing(t *testing.T) {
	lost := func(call string, kind billing.ProviderErrorKind, after bool) func(*shop) {
		return func(s *shop) { s.provider.Fail(call, billingtest.Fault{Kind: kind, AfterWrite: after}) }
	}
	for name, test := range map[string]struct {
		interrupt            func(*shop)
		customers, checkouts int // created before sales were stopped
		open                 bool
	}{
		"before the customer":    {lost(billingtest.OpCreateCustomer, billing.ProviderUnavailable, false), 0, 0, false},
		"customer unknown":       {lost(billingtest.OpCreateCustomer, billing.ProviderAmbiguous, false), 0, 0, false},
		"customer response lost": {lost(billingtest.OpCreateCustomer, billing.ProviderAmbiguous, true), 1, 0, false},
		"before the checkout":    {lost(billingtest.OpCreateCheckout, billing.ProviderUnavailable, false), 1, 0, false},
		"checkout unknown":       {lost(billingtest.OpCreateCheckout, billing.ProviderAmbiguous, false), 1, 0, false},
		"checkout response lost": {lost(billingtest.OpCreateCheckout, billing.ProviderAmbiguous, true), 1, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			forEachStop(t, func(t *testing.T, s *shop, stop func() func()) {
				test.interrupt(s)
				if _, err := s.Checkout(ctx, buy("click-1")); err == nil {
					t.Fatal("the checkout was not interrupted")
				}
				resume := stop()
				s.wantCreated(t, test.customers, test.checkouts)

				if _, err := s.Checkout(ctx, buy("click-1")); !stopped(err) {
					t.Fatalf("Checkout = %v, want it refused", err)
				}
				for range 4 {
					s.clock.Advance(2 * time.Hour)
					if _, err := s.RecoverOperations(ctx, 10); err != nil {
						t.Fatalf("waiting is not a failure: %v", err)
					}
				}
				s.wantCreated(t, test.customers, test.checkouts)
				if customerID, err := s.store.Customer(ctx, user); (err == nil) != (test.customers == 1) {
					t.Errorf("the linked customer is %q, %v", customerID, err)
				}
				if state := s.operationsOf(t, billing.OperationCheckout)[0].State; (state == "open") != test.open || state != "open" && state != "pending" {
					t.Errorf("the checkout is %s", state)
				}

				resume()
				must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
				s.wantCreated(t, 1, 1)
			})
		})
	}
}

// A request that is on its way when sales are stopped looks again before it creates something.
func TestStopped_DuringACheckout(t *testing.T) {
	forEachStop(t, func(t *testing.T, s *shop, stop func() func()) {
		s.provider.subscriptions = func(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
			stop()
			return s.provider.Provider.Subscriptions(ctx, customerID)
		}
		if session, err := s.Checkout(ctx, buy("click-1")); !stopped(err) || session != (billing.CheckoutSession{}) {
			t.Errorf("Checkout = %+v, %v, want it refused", session, err)
		}
		s.wantCreated(t, 1, 0)
	})
}

// An expired payment page makes room, and a webhook still counts.
func TestStopped_BackgroundWorkGoesOn(t *testing.T) {
	forEachStop(t, func(t *testing.T, s *shop, stop func() func()) {
		customerID := s.subscriber(t)
		stop()
		s.wantPlan(t, "pro", billing.ReasonActive)
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusCanceled, customerID))
		s.receive(t, "evt_1", "customer.subscription.deleted", customerID)
		s.processed(t, 1)
		s.wantPlan(t, "free", billing.ReasonEnded)
	})
}

// Activation belongs to one configuration. Suspension is for all of them, whenever they are
// deployed or activated.
func TestSuspendSales_EveryConfiguration(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		deploy := func(fingerprint string) *billing.Service {
			changed := *s.provider
			changed.Provider = s.provider.Provider
			service := s.process(t, func(c *billing.Config) { c.Provider = versioned{&changed, fingerprint} })
			if err := service.Activate(ctx, operator); err != nil {
				t.Fatal(err)
			}
			return service
		}
		versions := []*billing.Service{s.Service, deploy("second")}
		refused := func(when string, want error) {
			t.Helper()
			for i, version := range versions {
				p := buy("click-1")
				p.Subject.ID = fmt.Sprint("new-", i)
				if _, err := version.Checkout(ctx, p); !errors.Is(err, want) {
					t.Errorf("%s: version %d: Checkout = %v, want %v", when, i, err, want)
				}
			}
		}

		wantErr(t, s.SuspendSales(ctx, "not a name"), billing.ErrInvalidRequest)
		if got := must[billing.SalesState](t)(s.Sales(ctx)); got != (billing.SalesState{}) {
			t.Errorf("at the start: %+v", got)
		}
		if err := s.SuspendSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		if got, want := must[billing.SalesState](t)(s.Sales(ctx)), (billing.SalesState{Suspended: true, Actor: operator, ChangedAt: start}); got != want {
			t.Errorf("sales = %+v, want %+v", got, want)
		}
		s.clock.Advance(time.Hour)
		versions = append(versions, deploy("third")) // activating does not resume
		refused("suspended", billing.ErrSalesSuspended)
		s.wantCreated(t, 1, 1)

		// Subscribers notice nothing, and can still cancel.
		must[billing.Portal](t)(s.Portal(ctx, user))
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
		if n := len(s.provider.Customers()); n != 1 || customerID == "" {
			t.Errorf("%d customers", n)
		}

		// Another application of the same account goes on selling.
		other := s.env
		other.namespace = newNamespace()
		if got := must[billing.SalesState](t)(other.newStore(t, other.namespace).Sales(ctx)); got.Suspended {
			t.Error("another namespace is suspended too")
		}

		// A clock that is late does not matter.
		s.clock.Advance(-2 * time.Hour)
		if err := versions[1].ResumeSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		s.clock.Advance(2 * time.Hour)
		refused("resumed", nil)
		if err := s.Deactivate(ctx, operator); err != nil {
			t.Fatal(err)
		}
		if err := s.SuspendSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		if err := s.ResumeSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		versions = versions[:1]
		refused("resumed without an activation", billing.ErrNotActivated)
		if changes := rows[gormstore.SalesChange](t, s.env, "revision"); len(changes) != 4 || changes[3].Revision != 4 {
			t.Errorf("changes = %+v, want all four", changes)
		}
	})
}

// versioned is the same provider with other settings.
type versioned struct {
	billing.Provider
	fingerprint string
}

func (v versioned) Fingerprint() string { return v.fingerprint }

// Each change counts, in some order, and the last one decides.
func TestSetSales_Concurrent(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		const changes = 12
		var wg sync.WaitGroup
		for i := range changes {
			wg.Go(func() {
				if err := e.store.SetSales(ctx, i%2 == 0, fmt.Sprint("operator:", i)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		stored := rows[gormstore.SalesChange](t, e, "revision")
		if len(stored) != changes {
			t.Fatalf("%d changes were stored, want %d", len(stored), changes)
		}
		actors := map[gormstore.ASCII]bool{}
		for i, change := range stored {
			actors[change.Actor] = true
			if change.Revision != int64(i+1) {
				t.Errorf("revision %d at %d", change.Revision, i)
			}
		}
		last := stored[changes-1]
		if got := must[billing.SalesState](t)(e.store.Sales(ctx)); got.Suspended != last.Suspended || got.Actor != string(last.Actor) || len(actors) != changes {
			t.Errorf("sales = %+v after %+v", got, last)
		}
	})
}

// If nobody can say whether sales are suspended, they are.
func TestSales_DatabaseError(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		broken := s.process(t, func(c *billing.Config) { c.Store = noSales{s.store} })
		_, err := broken.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		must[billing.Operation](t)(s.store.BeginOperation(ctx, billing.Intent{
			Subject: user, Kind: billing.OperationCheckout, RequestKey: "click-1", Offer: monthly, PriceID: "price_month",
		}))
		s.clock.Advance(time.Hour)
		_, err = broken.RecoverOperations(ctx, 10)
		wantErr(t, err, billing.ErrUnavailable)
		s.wantCreated(t, 0, 0)
	})
}

type noSales struct{ billing.Store }

func (noSales) Sales(context.Context) (billing.SalesState, error) {
	return billing.SalesState{}, billing.ErrUnavailable
}
