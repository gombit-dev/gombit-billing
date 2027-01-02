package gormstore_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

const operator = "operator:7"

// dead receives an event and gives it up.
func (s *shop) dead(t testing.TB, id, customerID, code string) {
	t.Helper()
	s.receive(t, id, "invoice.paid", customerID)
	lease := must[billing.EventLease](t)(s.store.ClaimEvent(ctx, worker, ttl))
	if lease.Event.ID != id {
		t.Fatalf("claimed %s instead of %s", lease.Event.ID, id)
	}
	if err := s.store.FinishEvent(ctx, lease, billing.EventResult{Dead: true, ErrorCode: code}); err != nil {
		t.Fatal(err)
	}
}

func (s *shop) lastAudit(t testing.TB) gormstore.AuditEntry {
	t.Helper()
	all := rows[gormstore.AuditEntry](t, s.env, "occurred_at DESC, id")
	if len(all) == 0 {
		t.Fatal("the audit trail is empty")
	}
	return all[0]
}

func TestRetryEvent(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.dead(t, "evt_1", customerID, "unavailable")
		s.dead(t, "evt_foreign", "cus_foreign", billing.ErrorCodeUnknownCustomer)
		s.processed(t, 0)
		s.clock.Advance(time.Second)

		before := snapshot(t, s.env)
		wantErr(t, s.RetryEvent(ctx, "evt_foreign", operator), billing.ErrConflict)
		wantErr(t, s.RetryEvent(ctx, "evt_none", operator), billing.ErrNotFound)
		wantErr(t, s.RetryEvent(ctx, "evt_1", "not a name"), billing.ErrInvalidRequest)
		if snapshot(t, s.env) != before {
			t.Error("a refused retry changed something")
		}

		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		if err := s.RetryEvent(ctx, "evt_1", operator); err != nil {
			t.Fatal(err)
		}
		if event := s.event(t, "evt_1"); event.State != "pending" || event.Attempts != 0 || event.CompletedAt != 0 {
			t.Errorf("event = %+v", event)
		}
		if audit := s.lastAudit(t); audit.Actor != operator || audit.Before != "event/dead/unavailable" ||
			audit.After != "event/pending" || audit.CorrelationID != "evt_1" {
			t.Errorf("audit = %+v", audit)
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription) // retrying alone grants nothing
		wantErr(t, s.RetryEvent(ctx, "evt_1", operator), billing.ErrConflict)
		s.processed(t, 1)
		s.wantPlan(t, "pro", billing.ReasonActive)
		wantErr(t, s.RetryEvent(ctx, "evt_1", operator), billing.ErrConflict) // done is done
	})
}

func TestEvents_AreListed(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.dead(t, "evt_1", customerID, "unavailable")
		s.clock.Advance(time.Second)
		s.receive(t, "evt_2", "invoice.paid", customerID)
		s.processed(t, 1)
		s.clock.Advance(time.Second)
		s.receive(t, "evt_3", "invoice.paid", customerID)
		for _, test := range []struct {
			state billing.EventState
			limit int
			want  string
		}{
			{"", 10, "evt_3 evt_2 evt_1"}, {"", 2, "evt_3 evt_2"}, {billing.EventDead, 10, "evt_1"},
			{billing.EventDone, 10, "evt_2"}, {billing.EventPending, 10, "evt_3"},
		} {
			var ids []string
			for _, event := range must[[]billing.EventRecord](t)(s.Events(ctx, test.state, test.limit)) {
				ids = append(ids, event.ID)
			}
			if got := strings.Join(ids, " "); got != test.want {
				t.Errorf("Events(%q, %d) = %q, want %q", test.state, test.limit, got, test.want)
			}
		}
		_, err := s.Events(ctx, "daed", 10)
		wantErr(t, err, billing.ErrInvalidRequest)
		_, err = s.Operations(ctx, "quarantine", 10)
		wantErr(t, err, billing.ErrInvalidRequest)
		first := must[[]billing.EventRecord](t)(s.Events(ctx, billing.EventDead, 1))[0]
		want := billing.EventRecord{
			Event: billing.Event{ID: "evt_1", Type: "invoice.paid", CustomerID: customerID, SubscriptionID: "sub_1"},
			State: billing.EventDead, Attempts: 1, ErrorCode: "unavailable", ReceivedAt: start, CompletedAt: start,
		}
		if first != want {
			t.Errorf("event = %+v\nwant    %+v", first, want)
		}
	})
}

// unknownCheckout leaves the subject with a quarantined checkout.
func (s *shop) unknownCheckout(t testing.TB) gormstore.Operation {
	t.Helper()
	s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderAmbiguous, Stored: true})
	_, err := s.Checkout(ctx, buy("click-1"))
	wantErr(t, err, billing.ErrUnavailable)
	s.clock.Advance(23 * time.Hour)
	_, err = s.Checkout(ctx, buy("click-1"))
	wantErr(t, err, billing.ErrQuarantined)
	return s.wantOperation(t, billing.OperationCheckout, billing.OperationQuarantined, "unknown_outcome")
}

func TestRelease_Checkout(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		stuck := s.unknownCheckout(t)
		id := billing.OperationID(stuck.ID)
		if got := must[[]billing.Operation](t)(s.Operations(ctx, billing.OperationQuarantined, 10)); len(got) != 1 || got[0].ID != id || got[0].Subject != user {
			t.Errorf("quarantined operations = %+v", got)
		}
		s.clock.Advance(time.Second)
		released := must[billing.Operation](t)(s.Release(ctx, id, operator))
		if released.State != billing.OperationFailed || released.ErrorCode != "released" {
			t.Errorf("released = %+v", released)
		}
		if audit := s.lastAudit(t); audit.Actor != operator || audit.CorrelationID != stuck.ID ||
			audit.Before != "checkout/quarantined/unknown_outcome" || audit.After != "checkout/failed/released" {
			t.Errorf("audit = %+v", audit)
		}
		// In case it was paid after all.
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Errorf("ReconcileDue = %d, %v, want the subject to be looked at", n, err)
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
		s.wantCreated(t, 1, 1)
		// The second attempt is the subject's open checkout now.
		_, err := s.Release(ctx, id, operator)
		wantErr(t, err, billing.ErrConflict)
		if s.subject(t).CheckoutOperation == "" {
			t.Error("the new checkout lost its place")
		}
		_, err = s.Release(ctx, "none", operator)
		wantErr(t, err, billing.ErrNotFound)
	})
}

// Releasing a checkout that can still be paid would allow a second subscription.
func TestRelease_RefusesWhatCanStillBePaid(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		id := billing.OperationID(s.unknownCheckout(t).ID)
		before := snapshot(t, s.env)
		outage := &billing.ProviderError{Kind: billing.ProviderUnavailable}
		for name, test := range map[string]struct {
			status billing.CheckoutStatus
			err    error
			want   error
		}{
			"open":    {billing.CheckoutOpen, nil, billing.ErrCheckoutOpen},
			"strange": {"new_status", nil, billing.ErrCheckoutOpen},
			"outage":  {"", outage, billing.ErrUnavailable},
		} {
			s.provider.findCheckouts = func(_ context.Context, customerID string, id billing.OperationID) ([]billing.Checkout, error) {
				return []billing.Checkout{
					{ID: "cs_0", Operation: id, CustomerID: customerID, Status: billing.CheckoutExpired},
					{ID: "cs_1", Operation: id, CustomerID: customerID, Status: test.status},
				}, test.err
			}
			if _, err := s.Release(ctx, id, operator); !errors.Is(err, test.want) {
				t.Errorf("%s: error = %v, want %v", name, err, test.want)
			}
			if snapshot(t, s.env) != before {
				t.Errorf("%s: something changed", name)
			}
		}

		// Paid after all: the subject gets what was paid for, from the subscription.
		customerID := must[string](t)(s.store.Customer(ctx, user))
		s.provider.findCheckouts = func(_ context.Context, customerID string, id billing.OperationID) ([]billing.Checkout, error) {
			return []billing.Checkout{{ID: "cs_1", Operation: id, CustomerID: customerID, Status: billing.CheckoutComplete}}, nil
		}
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		must[billing.Operation](t)(s.Release(ctx, id, operator))
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// A checkout that is known by its ID is looked at directly too.
func TestRelease_KnownCheckout(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderNotFound})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrQuarantined)
		id := billing.OperationID(s.wantOperation(t, billing.OperationCheckout, billing.OperationQuarantined, "checkout_missing").ID)
		s.provider.findCheckouts = func(context.Context, string, billing.OperationID) ([]billing.Checkout, error) { return nil, nil }

		_, err = s.Release(ctx, id, operator) // it is back, and still open
		wantErr(t, err, billing.ErrCheckoutOpen)
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderUnavailable})
		_, err = s.Release(ctx, id, operator)
		wantErr(t, err, billing.ErrUnavailable)
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderNotFound})
		must[billing.Operation](t)(s.Release(ctx, id, operator))
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
	})
}

func TestRelease_Customer(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderAmbiguous, Stored: true})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.clock.Advance(23 * time.Hour)
		_, err = s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrQuarantined)
		stuck := s.wantOperation(t, billing.OperationCustomer, billing.OperationQuarantined, "unknown_outcome")
		id := billing.OperationID(stuck.ID)

		before := snapshot(t, s.env)
		s.provider.findCustomers = func(_ context.Context, id billing.OperationID) ([]billing.Customer, error) {
			return []billing.Customer{{ID: "cus_a", Operation: id}, {ID: "cus_b", Operation: id}}, nil
		}
		_, err = s.Release(ctx, id, operator)
		wantErr(t, err, billing.ErrConflict)
		s.provider.findCustomers = func(context.Context, billing.OperationID) ([]billing.Customer, error) {
			return nil, &billing.ProviderError{Kind: billing.ProviderUnavailable}
		}
		_, err = s.Release(ctx, id, operator)
		wantErr(t, err, billing.ErrUnavailable)
		if snapshot(t, s.env) != before {
			t.Error("a refused release changed something")
		}

		// It does not exist, and the provider has forgotten the key: create it again.
		s.provider.findCustomers = nil
		s.clock.Advance(2 * time.Hour)
		if got := must[billing.Operation](t)(s.Release(ctx, id, operator)); got.State != billing.OperationPending || !got.FirstAttemptAt.IsZero() {
			t.Errorf("released = %+v", got)
		}
		if audit := s.lastAudit(t); audit.Actor != operator || audit.Before != "customer/quarantined/unknown_outcome" || audit.After != "customer/pending/" {
			t.Errorf("audit = %+v", audit)
		}
		if n, err := s.RecoverOperations(ctx, 10); n == 0 || err != nil {
			t.Fatalf("RecoverOperations = %d, %v", n, err)
		}
		s.wantOperation(t, billing.OperationCustomer, billing.OperationSucceeded, "")
		if got := s.provider.Customers(); len(got) != 1 {
			t.Errorf("customers = %+v", got)
		}
	})
}

// A customer that turned up in the meantime is used, and not created a second time.
func TestRelease_CustomerThatExists(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.provider.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderAmbiguous, AfterWrite: true})
		s.provider.findCustomers = func(context.Context, billing.OperationID) ([]billing.Customer, error) { return nil, nil }
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		s.clock.Advance(23 * time.Hour)
		_, err = s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrQuarantined)
		id := billing.OperationID(s.wantOperation(t, billing.OperationCustomer, billing.OperationQuarantined, "unknown_outcome").ID)

		s.provider.findCustomers = nil
		must[billing.Operation](t)(s.Release(ctx, id, operator))
		if n, err := s.RecoverOperations(ctx, 10); n == 0 || err != nil {
			t.Fatalf("RecoverOperations = %d, %v", n, err)
		}
		if got := s.provider.Customers(); len(got) != 1 || must[string](t)(s.store.Customer(ctx, user)) != got[0].ID {
			t.Errorf("customers = %+v", got)
		}
	})
}

// A decision about one quarantine must not end a later one.
func TestReleaseOperation_StaleDecision(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		id := begin(t, e, customer(user)).ID
		quarantine := billing.OperationUpdate{State: billing.OperationQuarantined, ErrorCode: "unknown_outcome"}
		first := must[billing.Operation](t)(save(t, e, id, quarantine))
		decision := billing.Release{Operation: id, Attempts: first.Attempts}
		must[billing.Operation](t)(e.store.ReleaseOperation(ctx, decision))
		must[billing.Operation](t)(save(t, e, id, quarantine))
		before := snapshot(t, e)
		_, err := e.store.ReleaseOperation(ctx, decision)
		wantErr(t, err, billing.ErrConflict)
		if snapshot(t, e) != before {
			t.Error("a stale decision changed something")
		}
	})
}

func TestReleaseOperation_Concurrent(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		id := begin(t, e, checkout("click-1")).ID
		quarantined := must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationQuarantined, ErrorCode: "unknown_outcome"}))
		release := billing.Release{Operation: id, Attempts: quarantined.Attempts, Actor: operator}
		stores := make([]*gormstore.Store, 6)
		for i := range stores {
			stores[i] = e.newStore(t, e.namespace)
		}
		errs := make([]error, len(stores))
		var group sync.WaitGroup
		for i, store := range stores {
			group.Go(func() { _, errs[i] = store.ReleaseOperation(ctx, release) })
		}
		group.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, billing.ErrConflict) && !errors.Is(err, billing.ErrUnavailable) {
				t.Errorf("error = %v", err)
			}
		}
		if audit := rows[gormstore.AuditEntry](t, e, "id"); won != 1 || len(audit) != 1 {
			t.Errorf("%d releases succeeded with %d audit entries, want one", won, len(audit))
		}
	})
}

func TestOperatorWrites_AreAtomic(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		id := billing.OperationID(s.unknownCheckout(t).ID)
		attempts := must[billing.Operation](t)(s.Operation(ctx, id)).Attempts
		customerID := must[string](t)(s.store.Customer(ctx, user))
		s.dead(t, "evt_1", customerID, "unavailable")
		store, failAt := s.faultyStore(t)
		for name, call := range map[string]func() error{
			"RetryEvent": func() error { return store.RetryEvent(ctx, "evt_1", operator) },
			"ReleaseOperation": func() error {
				_, err := store.ReleaseOperation(ctx, billing.Release{Operation: id, Attempts: attempts})
				return err
			},
		} {
			before := snapshot(t, s.env)
			n := 1
			for ; n < 20; n++ {
				failAt(n)
				err := call()
				if err == nil {
					break
				}
				wantErr(t, err, billing.ErrUnavailable)
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("%s: the error repeats the driver: %v", name, err)
				}
				if snapshot(t, s.env) != before {
					t.Fatalf("%s: failing statement %d left changes", name, n)
				}
			}
			if n < 4 || n == 20 {
				t.Errorf("%s: %d statements were failed", name, n-1)
			}
		}
	})
}

func TestHealth(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		want := func(when string, health billing.Health, problems int) {
			t.Helper()
			if got := must[billing.Health](t)(s.Health(ctx)); got != health {
				t.Errorf("%s: health = %+v\nwant %+v", when, got, health)
			}
			if got := must[[]billing.SubjectProblem](t)(s.SubjectProblems(ctx, 10)); len(got) != problems {
				t.Errorf("%s: problems = %+v, want %d", when, got, problems)
			}
		}
		want("at the start", billing.Health{}, 0)
		customerID := s.subscriber(t)
		s.clock.Advance(2 * time.Minute)
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil { // the paid checkout
			t.Fatalf("RecoverOperations = %d, %v", n, err)
		}
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		want("with a subscriber", billing.Health{}, 0)

		s.receive(t, "evt_1", "invoice.paid", customerID)
		want("with an event", billing.Health{Due: 1, DueSince: s.clock.Now()}, 0)
		s.processed(t, 1)
		s.dead(t, "evt_2", customerID, "unavailable")
		s.dead(t, "evt_3", "cus_foreign", billing.ErrorCodeUnknownCustomer)
		want("with dead events", billing.Health{DeadEvents: 1, UnlinkedEvents: 1}, 0)

		s.provider.Fail(billingtest.OpSubscriptions, billingtest.Fault{Kind: billing.ProviderUnavailable})
		wantErr(t, s.Reconcile(ctx, user, ""), billing.ErrUnavailable)
		want("after an outage", billing.Health{DeadEvents: 1, UnlinkedEvents: 1, FailingSubjects: 1}, 1)
		got := must[[]billing.SubjectProblem](t)(s.SubjectProblems(ctx, 10))[0]
		if got.Subject != user || got.Plan != "pro" || got.Lapsed || got.Quarantined || got.Failures != 1 || got.ErrorCode != "unavailable" || got.NextSync.IsZero() {
			t.Errorf("problem = %+v", got)
		}

		due := s.subject(t).NextSyncAt.Time()
		s.clock.Advance(day)
		want("when it has just ended", billing.Health{
			Due: 1, DueSince: due, DeadEvents: 1, UnlinkedEvents: 1, FailingSubjects: 1,
		}, 1)
		s.clock.Advance(5 * time.Minute)
		want("a day later", billing.Health{
			Due: 1, DueSince: due, DeadEvents: 1, UnlinkedEvents: 1, FailingSubjects: 1, LapsedSubjects: 1,
		}, 1)
		if got := must[[]billing.SubjectProblem](t)(s.SubjectProblems(ctx, 10))[0]; !got.Lapsed {
			t.Errorf("problem = %+v, want it lapsed", got)
		}

		two := subscribed(billing.StatusActive, customerID)
		two.ID = "sub_2"
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID), two)
		if err := s.Reconcile(ctx, user, operator); err != nil {
			t.Fatal(err)
		}
		want("with two subscriptions", billing.Health{DeadEvents: 1, UnlinkedEvents: 1, QuarantinedSubjects: 1}, 1)
		if audit := s.lastAudit(t); audit.Actor != operator {
			t.Errorf("audit = %+v, want the operator", audit)
		}

		// Another application in the same tables has its own numbers.
		other := s.env
		other.namespace = newNamespace()
		if got := must[billing.Health](t)(other.newStore(t, other.namespace).Health(ctx)); got != (billing.Health{}) {
			t.Errorf("another namespace has %+v", got)
		}
	})
}

// While nothing can be sold, interrupted checkouts wait. That is no sign of a stuck process,
// as long as one looks at them.
func TestHealth_WhileStopped(t *testing.T) {
	forEachStop(t, func(t *testing.T, s *shop, stop func() func()) {
		s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderUnavailable})
		_, err := s.Checkout(ctx, buy("click-1"))
		wantErr(t, err, billing.ErrUnavailable)
		stop()
		due := s.wantOperation(t, billing.OperationCheckout, billing.OperationPending, "unavailable").DueAt.Time()
		s.clock.Advance(time.Hour)
		if got, want := must[billing.Health](t)(s.Health(ctx)), (billing.Health{Due: 1, DueSince: due}); got != want {
			t.Errorf("health = %+v, want %+v", got, want)
		}
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil {
			t.Errorf("RecoverOperations = %d, %v", n, err)
		}
		if got := must[billing.Health](t)(s.Health(ctx)); got != (billing.Health{}) {
			t.Errorf("health = %+v, want nothing due", got)
		}
	})
}

func TestHealth_UnconfirmedPayment(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		unpaid := subscribed(billing.StatusActive, customerID)
		unpaid.Items[0].Paid = billing.PaidPeriod{}
		s.provider.SetSubscriptions(customerID, unpaid)
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		s.wantPlan(t, "free", billing.ReasonPaymentUnconfirmed)
		if got := must[billing.Health](t)(s.Health(ctx)); got.UnconfirmedSubjects != 1 || got.LapsedSubjects != 0 {
			t.Errorf("health = %+v", got)
		}
		if got := must[[]billing.SubjectProblem](t)(s.SubjectProblems(ctx, 10)); len(got) != 1 || !got[0].Unconfirmed || got[0].Lapsed {
			t.Errorf("problems = %+v", got)
		}
	})
}

func TestHealth_QuarantinedOperation(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.unknownCheckout(t)
		if got := must[billing.Health](t)(s.Health(ctx)); got.QuarantinedOperations != 1 {
			t.Errorf("health = %+v", got)
		}
	})
}

func TestOperator_DatabaseError(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		store := s.watchedStore(t, func(tx *gorm.DB) { _ = tx.AddError(errInjected) })
		for name, err := range map[string]error{
			"Events":          second(store.Events(ctx, "", 1)),
			"Operations":      second(store.Operations(ctx, "", 1)),
			"SubjectProblems": second(store.SubjectProblems(ctx, 1)),
			"Health":          second(store.Health(ctx)),
		} {
			if !errors.Is(err, billing.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: error = %v", name, err)
			}
		}
		for name, err := range map[string]error{
			"Events": second(s.Events(ctx, "", 0)), "Operations": second(s.Operations(ctx, "", 0)),
			"SubjectProblems": second(s.SubjectProblems(ctx, 0)),
		} {
			if !errors.Is(err, billing.ErrInvalidRequest) {
				t.Errorf("%s without a limit: error = %v", name, err)
			}
		}
	})
}

func TestCheckSetup_RecordsNothing(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		s := newShop(t, e)
		if err := s.CheckSetup(ctx); err != nil {
			t.Fatal(err)
		}
		if got := rows[gormstore.Activation](t, e, "id"); len(got) != 0 || len(rows[gormstore.Offer](t, e, "id")) != 0 {
			t.Errorf("checking left %+v", got)
		}
		wantErr(t, s.CheckActivation(ctx), billing.ErrNotActivated)
		if err := s.Activate(ctx, operator); err != nil {
			t.Fatal(err)
		}
		s.provider.SetSetup(billing.ProviderSetup{Account: e.namespace.Account, Mode: e.namespace.Mode})
		wantErr(t, s.CheckSetup(ctx), billing.ErrSetupMismatch)
		if err := s.CheckActivation(ctx); err != nil {
			t.Errorf("checking ended the activation: %v", err)
		}
		s.provider.Fail(billingtest.OpInspect, billingtest.Fault{Kind: billing.ProviderUnavailable})
		wantErr(t, s.CheckSetup(ctx), billing.ErrUnavailable)
	})
}

// The application's transaction may hold the only connection there is.
func TestAccessTx(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.subscriber(t)
		db := s.open()
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		store, err := gormstore.New(db, s.namespace, s.clock)
		if err != nil {
			t.Fatal(err)
		}
		limited, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := db.WithContext(limited).Transaction(func(tx *gorm.DB) error {
			access, err := store.AccessTx(tx.Where("id = 0"), user) // conditions of the caller do not leak in
			if err == nil && access.Plan != "pro" {
				t.Errorf("access = %+v", access)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, err = store.AccessTx(nil, user)
		wantErr(t, err, billing.ErrInvalidRequest)
		_, err = store.AccessTx(db, billing.SubjectRef{})
		wantErr(t, err, billing.ErrInvalidSubject)
	})
}

func TestCheckSchema(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		if err := e.store.CheckSchema(ctx); err != nil {
			t.Fatal(err)
		}
	})
	// The other databases are shared by all tests.
	db, err := gorm.Open(sqlite.Open("file:"+filepath.Join(t.TempDir(), "billing.db")), quiet())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDB(db) })
	store := must[*gormstore.Store](t)(gormstore.New(db, newNamespace(), billingtest.NewClock(start)))
	for _, model := range gormstore.Models() {
		if err := db.AutoMigrate(gormstore.Models()...); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckSchema(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrator().DropTable(model); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckSchema(ctx); !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("without %T: CheckSchema = %v", model, err)
		}
	}
	if err := errors.Join(db.AutoMigrate(gormstore.Models()...), db.Exec("ALTER TABLE billing_subjects DROP COLUMN sync_error").Error); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSchema(ctx); !errors.Is(err, billing.ErrUnavailable) || !strings.Contains(err.Error(), "billing_subjects") {
		t.Errorf("without a column: CheckSchema = %v", err)
	}
}
