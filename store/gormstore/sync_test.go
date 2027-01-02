package gormstore_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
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

// These tests cover events and reconciliation on real databases, with the scripted
// provider.

// customerOf starts a checkout for the subject and returns the provider's customer.
func (s *shop) customerOf(t testing.TB, subject billing.SubjectRef) string {
	t.Helper()
	must[billing.CheckoutSession](t)(s.Checkout(ctx, billing.Purchase{Subject: subject, Offer: monthly, RequestKey: "click-1"}))
	return must[string](t)(s.store.Customer(ctx, subject))
}

// subscriber is a subject whose payment Billing already knows about.
func (s *shop) subscriber(t testing.TB) string {
	t.Helper()
	customerID := s.customerOf(t, user)
	checkouts := s.provider.Checkouts()
	s.provider.SetCheckout(checkouts[len(checkouts)-1].ID, billing.CheckoutComplete, "sub_1")
	s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
	if err := s.Reconcile(ctx, user, ""); err != nil {
		t.Fatal(err)
	}
	s.wantPlan(t, "pro", billing.ReasonActive)
	return customerID
}

func (s *shop) receive(t testing.TB, id, kind, customerID string) {
	t.Helper()
	must[bool](t)(s.Receive(ctx, billing.Event{ID: id, Type: kind, CustomerID: customerID, SubscriptionID: "sub_1"}))
}

func (s *shop) wantPlan(t testing.TB, plan billing.PlanKey, reason billing.AccessReason) billing.Entitlements {
	t.Helper()
	got := must[billing.Entitlements](t)(s.Entitlements(ctx, user))
	if got.Plan != plan || got.Reason != reason {
		t.Fatalf("plan %s because of %s, want %s because of %s", got.Plan, got.Reason, plan, reason)
	}
	return got
}

// processed runs ProcessEvents and expects it to work on n events without failures.
func (s *shop) processed(t testing.TB, n int) {
	t.Helper()
	if got, err := s.ProcessEvents(ctx, 100); got != n || err != nil {
		t.Fatalf("ProcessEvents = %d, %v, want %d", got, err, n)
	}
}

func (s *shop) event(t testing.TB, id string) gormstore.InboxEvent {
	t.Helper()
	for _, event := range rows[gormstore.InboxEvent](t, s.env, "id") {
		if string(event.EventID) == id {
			return event
		}
	}
	t.Fatalf("there is no event %s", id)
	return gormstore.InboxEvent{}
}

func (s *shop) subject(t testing.TB) gormstore.Subject {
	t.Helper()
	all := rows[gormstore.Subject](t, s.env, "created_at, id")
	if len(all) != 1 {
		t.Fatalf("there are %d subjects", len(all))
	}
	return all[0]
}

func (s *shop) calls() int { return s.provider.Calls(billingtest.OpSubscriptions) }

func TestEvent_PaidCheckoutGrantsAccess(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
		customerID := s.customerOf(t, user)
		checkoutID := s.provider.Checkouts()[0].ID
		s.provider.SetCheckout(checkoutID, billing.CheckoutComplete, "sub_1")
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.clock.Advance(time.Second)
		calls := s.calls()
		if !must[bool](t)(s.Receive(ctx, billing.Event{
			ID: "evt_1", Type: "checkout.session.completed", CustomerID: customerID, SubscriptionID: "sub_1", CheckoutID: checkoutID,
		})) {
			t.Error("a new event was called a duplicate")
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
		if s.calls() != calls {
			t.Error("receiving an event asked the provider")
		}

		s.processed(t, 1)
		got := s.wantPlan(t, "pro", billing.ReasonActive)
		if !got.ObservedAt.Equal(s.clock.Now()) || !got.ValidUntil.Equal(s.clock.Now().Add(day)) {
			t.Errorf("entitlements = %+v", got)
		}
		s.wantOperation(t, billing.OperationCheckout, billing.OperationSucceeded, "")
		if event := s.event(t, "evt_1"); event.State != "done" || event.LeaseUntil != 0 {
			t.Errorf("event = %+v", event)
		}
		audit := rows[gormstore.AuditEntry](t, s.env, "id")
		if len(audit) != 1 || audit[0].CorrelationID != "evt_1" || audit[0].Actor != "system" || audit[0].After != "pro/pro-monthly-usd-v1/active/active" {
			t.Errorf("audit = %+v", audit)
		}
		if stored := rows[gormstore.Subscription](t, s.env, "id"); len(stored) != 1 || stored[0].SubscriptionID != "sub_1" {
			t.Errorf("subscriptions = %+v", stored)
		}
		// The checkout asked for a reconciliation, and this was it.
		if n, err := s.ReconcileDue(ctx, 10); n != 0 || err != nil {
			t.Errorf("ReconcileDue = %d, %v, want nothing left to do", n, err)
		}
	})
}

// No webhook arrives at all.
func TestReconcileDue_FindsPaymentWithoutWebhook(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.provider.SetCheckout(s.provider.Checkouts()[0].ID, billing.CheckoutComplete, "sub_1")
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		if n, err := s.ReconcileDue(ctx, 10); n != 0 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v: nothing was due", n, err)
		}
		s.clock.Advance(75 * time.Second)
		if n, err := s.RecoverOperations(ctx, 10); n != 1 || err != nil {
			t.Fatalf("RecoverOperations = %d, %v", n, err)
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription) // a paid checkout alone is not enough
		if n, err := s.process(t, nil).ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// What an event says does not matter, only what the provider says now.
func TestEvent_IsOnlyAHint(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		for i, status := range []billing.SubscriptionStatus{
			billing.StatusIncomplete, billing.StatusPastDue, billing.StatusUnpaid, billing.StatusPaused, billing.StatusTrialing, billing.StatusCanceled,
		} {
			s.provider.SetSubscriptions(customerID, subscribed(status, customerID))
			s.receive(t, fmt.Sprintf("evt_%d", i), "invoice.paid", customerID)
			s.processed(t, 1)
			if got := must[billing.Entitlements](t)(s.Entitlements(ctx, user)); got.Plan != "free" || got.Status != status {
				t.Errorf("%s: %+v", status, got)
			}
		}
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.receive(t, "evt_late", "customer.subscription.deleted", customerID)
		s.processed(t, 1)
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

func TestEvent_Duplicates(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.receive(t, "evt_1", "customer.subscription.created", customerID)
		if must[bool](t)(s.Receive(ctx, billing.Event{ID: "evt_1", Type: "customer.subscription.created", CustomerID: customerID})) {
			t.Error("the second delivery was called new")
		}
		s.receive(t, "evt_2", "customer.subscription.updated", customerID)
		s.receive(t, "evt_3", "invoice.paid", customerID)
		s.processed(t, 3)
		s.receive(t, "evt_1", "customer.subscription.created", customerID) // once more, after it was processed
		s.processed(t, 0)
		if events := rows[gormstore.InboxEvent](t, s.env, "id"); len(events) != 3 {
			t.Errorf("%d events, want one per ID", len(events))
		}
		if audit := rows[gormstore.AuditEntry](t, s.env, "id"); len(audit) != 1 {
			t.Errorf("audit = %+v, want the one change", audit)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// The subscription changes while events about it arrive in any order, twice or never,
// and several processes work on them, some too slowly. In the end everyone agrees.
func TestEvents_AnyOrderConverges(t *testing.T) {
	statuses := []billing.SubscriptionStatus{
		billing.StatusIncomplete, billing.StatusActive, billing.StatusPastDue, billing.StatusActive, billing.StatusUnpaid,
		billing.StatusPaused, billing.StatusActive, billing.StatusCanceled,
	}
	for seed := range uint64(4) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			forEachShop(t, func(t *testing.T, s *shop) {
				random := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // repeatable on purpose
				customerID := s.customerOf(t, user)
				deliveries := random.Perm(2 * len(statuses))
				slow := random.IntN(4) + 1
				var mu sync.Mutex
				s.provider.subscriptions = func(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
					list, err := s.provider.Provider.Subscriptions(ctx, customerID)
					mu.Lock()
					defer mu.Unlock()
					if slow--; slow == 0 {
						slow = 5
						s.clock.Advance(pastLease) // the answer is old by the time it is used
					}
					return list, err
				}
				processes := []*billing.Service{s.Service, s.process(t, func(c *billing.Config) { c.Store = s.newStore(t, s.namespace) })}
				for i, status := range statuses {
					s.provider.SetSubscriptions(customerID, subscribed(status, customerID))
					var wg sync.WaitGroup
					for _, service := range processes {
						wg.Go(func() {
							if _, err := service.ProcessEvents(ctx, 3); err != nil && !errors.Is(err, billing.ErrUnavailable) {
								t.Errorf("ProcessEvents: %v", err)
							}
						})
						wg.Go(func() {
							if err := service.Reconcile(ctx, user, ""); err != nil && !errors.Is(err, billing.ErrUnavailable) {
								t.Errorf("Reconcile: %v", err)
							}
						})
					}
					for _, n := range deliveries[2*i : 2*i+2] {
						s.receive(t, fmt.Sprintf("evt_%d", n/2), "customer.subscription.updated", customerID)
					}
					wg.Wait()
				}
				s.receive(t, "evt_last", "customer.subscription.deleted", customerID)
				for range 20 {
					s.clock.Advance(pastLease)
					must[int](t)(s.ProcessEvents(ctx, 100))
				}
				for _, event := range rows[gormstore.InboxEvent](t, s.env, "id") {
					if event.State != "done" {
						t.Errorf("event = %+v, want it done", event)
					}
				}
				s.wantPlan(t, "free", billing.ReasonEnded)
				// One unbroken history: every state was left as often as it was entered,
				// except for the first and the last one.
				balance := map[gormstore.ASCII]int{"": 1, "free//canceled/ended": -1}
				for _, entry := range rows[gormstore.AuditEntry](t, s.env, "id") {
					if entry.Before == entry.After {
						t.Errorf("audit entry without a change: %+v", entry)
					}
					balance[entry.Before]--
					balance[entry.After]++
				}
				for state, n := range balance {
					if n != 0 {
						t.Errorf("the audit trail is broken at %q: %d", state, n)
					}
				}
			})
		})
	}
}

// One worker reads "active", and then the subscription ends and another worker sees it.
func TestSync_SlowWorkerCannotOverwrite(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		other := s.process(t, nil)
		delay := 2 * time.Minute // the subject's lease, but not the event's
		stalled := func(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
			s.provider.subscriptions = nil
			list, err := s.provider.Provider.Subscriptions(ctx, customerID)
			wantErr(t, other.Reconcile(ctx, user, ""), billing.ErrUnavailable)
			s.clock.Advance(delay)
			s.provider.SetSubscriptions(customerID, subscribed(billing.StatusCanceled, customerID))
			if err := other.Reconcile(ctx, user, ""); err != nil {
				t.Errorf("Reconcile: %v", err)
			}
			return list, err
		}
		s.provider.subscriptions = stalled
		err := s.Reconcile(ctx, user, "")
		wantErr(t, err, billing.ErrUnavailable)
		wantErr(t, err, billing.ErrLeaseLost)
		s.wantPlan(t, "free", billing.ReasonEnded)

		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.receive(t, "evt_1", "customer.subscription.updated", customerID)
		s.provider.subscriptions = stalled
		s.processed(t, 1)
		s.wantPlan(t, "free", billing.ReasonEnded)
		if event := s.event(t, "evt_1"); event.State != "pending" || s.subject(t).SyncFailures != 0 {
			t.Errorf("event = %+v, subject = %+v, want the event to come back", event, s.subject(t))
		}
		// So slow that the event has to be claimed again as well.
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.provider.subscriptions, delay = stalled, pastLease
		s.clock.Advance(time.Minute)
		s.processed(t, 2)
		if event := s.event(t, "evt_1"); event.State != "done" || event.Attempts != 3 {
			t.Errorf("event = %+v", event)
		}
		if audit := rows[gormstore.AuditEntry](t, s.env, "id"); len(audit) != 1 {
			t.Errorf("audit = %+v", audit)
		}
	})
}

// The process dies before one statement after the other.
func TestProcessEvents_CrashAnywhere(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		checkoutID := s.provider.Checkouts()[0].ID
		s.provider.SetCheckout(checkoutID, billing.CheckoutComplete, "sub_1")
		count, dead := 0, 0
		crashing := s.process(t, func(c *billing.Config) {
			c.Store = s.watchedStore(t, func(tx *gorm.DB) {
				if count++; dead > 0 && count >= dead {
					_ = tx.AddError(errInjected)
				}
			})
		})
		for dead = 1; dead < 200; dead++ {
			// Every round changes the access, so that a half-written one shows.
			status, before := billing.StatusActive, "past_due"
			if dead%2 == 0 {
				status, before = billing.StatusPastDue, "active"
			}
			s.provider.SetSubscriptions(customerID, subscribed(status, customerID))
			id := fmt.Sprintf("evt_%d", dead)
			must[bool](t)(s.Receive(ctx, billing.Event{ID: id, Type: "checkout.session.completed", CustomerID: customerID, CheckoutID: checkoutID}))
			count = 0
			_, err := crashing.ProcessEvents(ctx, 1)
			access := rows[gormstore.Access](t, s.env, "subject_id")
			if finished := s.event(t, id).State == "done"; finished != (err == nil) {
				t.Fatalf("crash at %d: done = %t, error = %v", dead, finished, err)
			}
			if err == nil {
				if dead < 15 {
					t.Errorf("only %d statements were reached", dead-1)
				}
				return
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("the error repeats the database's message: %v", err)
			}
			if len(access) > 0 && string(access[0].Status) != before {
				t.Fatalf("crash at %d: access = %+v without its event", dead, access[0])
			}
			for range 2 {
				s.clock.Advance(pastLease)
				s.processed(t, s.pending(t))
			}
			if got := must[billing.Entitlements](t)(s.Entitlements(ctx, user)); got.Status != status || s.event(t, id).State != "done" {
				t.Fatalf("crash at %d: %+v, event = %+v", dead, got, s.event(t, id))
			}
		}
		t.Fatal("it never succeeded")
	})
}

// pending returns how many events are due.
func (s *shop) pending(t testing.TB) (due int) {
	t.Helper()
	for _, event := range rows[gormstore.InboxEvent](t, s.env, "id") {
		if event.State == "pending" && !event.DueAt.Time().After(s.clock.Now()) {
			due++
		}
	}
	return due
}

// A provider that does not answer must not take access away, and not extend it either.
func TestSync_OutageKeepsAccessUntilItEnds(t *testing.T) {
	failing := func(kind billing.ProviderErrorKind) func(context.Context, string) (billing.SubscriptionList, error) {
		return func(context.Context, string) (billing.SubscriptionList, error) {
			return billing.SubscriptionList{}, &billing.ProviderError{Kind: kind, Call: "Subscriptions"}
		}
	}
	for name, test := range map[string]struct {
		answer func(context.Context, string) (billing.SubscriptionList, error)
		code   string
	}{
		"unavailable":   {failing(billing.ProviderUnavailable), "unavailable"},
		"rate limited":  {failing(billing.ProviderRateLimited), "rate_limited"},
		"wrong key":     {failing(billing.ProviderMisconfigured), "misconfigured"},
		"other account": {failing(billing.ProviderNotFound), "not_found"},
		"incomplete list": {func(context.Context, string) (billing.SubscriptionList, error) {
			return billing.SubscriptionList{}, nil
		}, "store_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			forEachShop(t, func(t *testing.T, s *shop) {
				customerID := s.subscriber(t)
				until := s.wantPlan(t, "pro", billing.ReasonActive).ValidUntil
				s.provider.subscriptions = test.answer
				s.receive(t, "evt_1", "customer.subscription.updated", customerID)
				failures, last := 0, time.Duration(0)
				for s.clock.Now().Before(until) {
					s.wantPlan(t, "pro", billing.ReasonActive)
					if n, err := s.ReconcileDue(ctx, 10); n > 0 {
						if err == nil || !strings.Contains(err.Error(), "subject user:42: ") {
							t.Fatalf("error = %v", err)
						}
						failures++
						subject := s.subject(t)
						last = subject.NextSyncAt.Time().Sub(s.clock.Now())
						if subject.SyncFailures < failures || string(subject.SyncError) != test.code || last < time.Minute || last > 75*time.Minute {
							t.Fatalf("after %d failures: %+v, next after %v", failures, subject, last)
						}
					}
					if n, err := s.ProcessEvents(ctx, 10); n > 0 && (err == nil || !strings.Contains(err.Error(), "event evt_1: ")) {
						t.Fatalf("ProcessEvents = %d, %v", n, err)
					}
					s.clock.Advance(10 * time.Minute)
				}
				if failures < 10 || failures > 40 || last < time.Hour {
					t.Errorf("%d attempts in a day, the last wait was %v", failures, last)
				}
				s.wantPlan(t, "free", billing.ReasonStale)
				if got := rows[gormstore.Access](t, s.env, "subject_id"); got[0].Reason != "active" {
					t.Errorf("the outage changed the stored access: %+v", got[0])
				}

				s.provider.subscriptions = nil
				s.clock.Advance(2 * time.Hour)
				if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
					t.Fatalf("ReconcileDue = %d, %v", n, err)
				}
				s.wantPlan(t, "pro", billing.ReasonActive)
				if subject := s.subject(t); subject.SyncFailures != 0 || subject.SyncError != "" {
					t.Errorf("subject = %+v, want the failures forgotten", subject)
				}
			})
		})
	}
}

// An event that cannot be processed is given up, but its subject is not.
func TestProcessEvents_GivesUp(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.provider.subscriptions = func(context.Context, string) (billing.SubscriptionList, error) {
			return billing.SubscriptionList{}, &billing.ProviderError{Kind: billing.ProviderUnavailable}
		}
		s.receive(t, "evt_1", "customer.subscription.created", customerID)
		began := s.clock.Now()
		for attempt := 1; ; attempt++ {
			n, err := s.ProcessEvents(ctx, 10)
			event := s.event(t, "evt_1")
			if n != 1 || !errors.Is(err, billing.ErrUnavailable) || event.Attempts != attempt || event.ErrorCode != "unavailable" {
				t.Fatalf("attempt %d: %d, %v, event = %+v", attempt, n, err, event)
			}
			if event.State == "dead" {
				if attempt != 30 || !strings.Contains(err.Error(), "given up after 30 attempts (unavailable)") {
					t.Errorf("given up after %d attempts: %v", attempt, err)
				}
				break
			}
			wait, base := event.DueAt.Time().Sub(s.clock.Now()), min(time.Minute<<min(attempt-1, 10), time.Hour)
			if wait < base || wait > base*5/4 {
				t.Fatalf("attempt %d: wait = %v, want %v and up to a quarter more", attempt, wait, base)
			}
			s.clock.Advance(wait)
		}
		if took := s.clock.Now().Sub(began); took < day {
			t.Errorf("given up after %v", took)
		}
		s.clock.Advance(1000 * time.Hour)
		s.processed(t, 0)

		s.provider.subscriptions = nil
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v, want the subject to be tried again", n, err)
		}
		s.wantPlan(t, "free", billing.ReasonPeriodElapsed)
	})
}

func TestProcessEvents_UnknownCustomer(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.receive(t, "evt_1", "customer.subscription.created", "cus_foreign")
		s.receive(t, "evt_2", "customer.subscription.created", "cus_late")
		for attempt := 1; attempt <= 5; attempt++ {
			s.processed(t, 2) // not reported: it may still be linked
			if event := s.event(t, "evt_1"); event.State != "pending" || event.ErrorCode != "unknown_customer" {
				t.Fatalf("event = %+v", event)
			}
			s.clock.Advance(time.Hour)
		}
		if len(rows[gormstore.Subject](t, s.env, "id")) != 0 || s.calls() != 0 {
			t.Error("an unknown customer left traces or was looked up at the provider")
		}

		// The link was only slow. It comes from Billing's own operation, never from the event.
		operation := must[billing.Operation](t)(s.store.BeginOperation(ctx, billing.Intent{Subject: user, Kind: billing.OperationCustomer, RequestKey: "customer"}))
		lease := must[billing.OperationLease](t)(s.store.ClaimOperation(ctx, operation.ID, worker, ttl))
		must[billing.Operation](t)(s.store.SaveOperation(ctx, lease, billing.OperationUpdate{State: billing.OperationSucceeded, CustomerID: "cus_late"}))
		s.provider.subscriptions = func(_ context.Context, customerID string) (billing.SubscriptionList, error) {
			return billing.SubscriptionList{Complete: true, Items: []billing.Subscription{subscribed(billing.StatusActive, customerID)}}, nil
		}
		n, err := s.ProcessEvents(ctx, 10)
		if n != 2 || !errors.Is(err, billing.ErrNotFound) || !strings.Contains(err.Error(), "event evt_1: given up after 6 attempts (unknown_customer)") {
			t.Errorf("ProcessEvents = %d, %v, want the foreign event reported", n, err)
		}
		if s.event(t, "evt_1").State != "dead" || s.event(t, "evt_2").State != "done" {
			t.Errorf("events = %+v, %+v", s.event(t, "evt_1"), s.event(t, "evt_2"))
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// Waiting for another worker is normal, so it is neither reported nor given up.
func TestProcessEvents_BusySubject(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.receive(t, "evt_1", "customer.subscription.created", customerID)
		for attempt := 1; attempt <= 40; attempt++ {
			lease := must[billing.SubjectLease](t)(s.store.ClaimSubject(ctx, user, worker, billing.MaxLease))
			if n, err := s.ReconcileDue(ctx, 10); n != 0 || err != nil {
				t.Errorf("ReconcileDue = %d, %v", n, err)
			}
			s.processed(t, 1)
			event := s.event(t, "evt_1")
			wait, base := event.DueAt.Time().Sub(s.clock.Now()), min(5*time.Second<<min(attempt-1, 10), time.Minute)
			if event.State != "pending" || event.ErrorCode != "subject_busy" || wait < base || wait > base*5/4 {
				t.Fatalf("attempt %d: event = %+v, wait %v, want %v", attempt, event, wait, base)
			}
			if err := s.store.ReleaseSubject(ctx, lease, billing.SubjectResult{}); err != nil {
				t.Fatal(err)
			}
			s.clock.Advance(wait)
		}
		s.processed(t, 1)
		if event := s.event(t, "evt_1"); event.State != "done" {
			t.Errorf("event = %+v", event)
		}
	})
}

func TestProcessEvents_Limits(t *testing.T) {
	limited := billingtest.Fault{Kind: billing.ProviderRateLimited}
	forEachShop(t, func(t *testing.T, s *shop) {
		for i := range 3 {
			customerID := s.customerOf(t, billing.SubjectRef{Kind: "user", ID: fmt.Sprint(i)})
			s.provider.SetSubscriptions(customerID, func() billing.Subscription {
				subscription := subscribed(billing.StatusActive, customerID)
				subscription.ID = fmt.Sprintf("sub_%d", i)
				return subscription
			}())
			s.receive(t, fmt.Sprintf("evt_%d", i), "customer.subscription.created", customerID)
		}
		s.provider.Fail(billingtest.OpSubscriptions, limited)
		if n, err := s.ProcessEvents(ctx, 10); n != 1 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("rate limited: ProcessEvents = %d, %v, want it to stop", n, err)
		}
		if n, err := s.ProcessEvents(ctx, 1); n != 1 || err != nil {
			t.Errorf("ProcessEvents = %d, %v, want only one", n, err)
		}
		s.clock.Advance(2 * time.Minute)
		s.processed(t, 2)

		s.clock.Advance(6 * time.Hour)
		s.provider.Fail(billingtest.OpSubscriptions, limited)
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("rate limited: ReconcileDue = %d, %v, want it to stop", n, err)
		}
		if n, err := s.ReconcileDue(ctx, 1); n != 1 || err != nil {
			t.Errorf("ReconcileDue = %d, %v, want only one", n, err)
		}
		s.provider.Fail(billingtest.OpSubscriptions, billingtest.Fault{Kind: billing.ProviderUnavailable})
		s.clock.Advance(2 * time.Minute)
		if n, err := s.ReconcileDue(ctx, 10); n != 2 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("ReconcileDue = %d, %v, want the failure not to stop the other", n, err)
		}
		_, err := s.ReconcileDue(ctx, 0)
		wantErr(t, err, billing.ErrInvalidRequest)
	})
}

// Without the database nobody knows. That is not the free plan.
func TestEntitlements_DatabaseError(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.subscriber(t)
		store, fail := s.faultyStore(t)
		service := s.process(t, func(c *billing.Config) { c.Store = store })
		fail(1)
		got, err := service.Entitlements(ctx, user)
		wantErr(t, err, billing.ErrUnavailable)
		if got.Plan != "" || strings.Contains(err.Error(), "secret") {
			t.Errorf("Entitlements = %+v, %v, want none at all", got, err)
		}
		fail(1)
		_, err = service.Receive(ctx, billing.Event{ID: "evt_1", Type: "invoice.paid", CustomerID: "cus_1"})
		wantErr(t, err, billing.ErrUnavailable)
		fail(1)
		n, err := service.ProcessEvents(ctx, 10)
		if n != 0 || !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("ProcessEvents = %d, %v", n, err)
		}
		_, err = service.Entitlements(ctx, billing.SubjectRef{Kind: "user"})
		wantErr(t, err, billing.ErrInvalidSubject)
	})
}

// The period ends, and the provider needs a moment to start the next one.
// renewing is a subscription right after the end of a paid period: the next one has begun,
// and its invoice is not charged yet.
func renewing(customerID string, end time.Time) billing.Subscription {
	s := subscribed(billing.StatusActive, customerID)
	s.LatestInvoice = billing.InvoicePending
	s.Items[0].PeriodStart, s.Items[0].PeriodEnd = end, end.Add(30*day)
	return s
}

// The plan outlives the paid period for three hours at most, and only as long as nothing
// speaks against the payment.
func TestRenewal_GraceEnds(t *testing.T) {
	end := start.Add(30 * day)
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		reason billing.AccessReason
	}{
		"past due": {func(s *billing.Subscription) {
			s.Status, s.LatestInvoice = billing.StatusPastDue, billing.InvoiceFailed
		}, billing.ReasonDelinquent},
		"payment failed":    {func(s *billing.Subscription) { s.LatestInvoice = billing.InvoiceFailed }, billing.ReasonPeriodElapsed},
		"card removed":      {func(s *billing.Subscription) { s.Payment = billing.PaymentNone }, billing.ReasonPeriodElapsed},
		"another price now": {func(s *billing.Subscription) { s.Items[0].PriceID = "price_year" }, billing.ReasonPeriodElapsed},
	} {
		t.Run(name, func(t *testing.T) {
			forEachShop(t, func(t *testing.T, s *shop) {
				customerID := s.subscriber(t)
				s.clock.Advance(30*day + time.Minute)
				s.provider.SetSubscriptions(customerID, renewing(customerID, end))
				if err := s.Reconcile(ctx, user, ""); err != nil {
					t.Fatal(err)
				}
				s.wantPlan(t, "pro", billing.ReasonRenewalPending)

				bad := renewing(customerID, end)
				test.change(&bad)
				s.provider.SetSubscriptions(customerID, bad)
				s.clock.Advance(time.Minute)
				s.receive(t, "evt_1", "invoice.payment_failed", customerID)
				s.processed(t, 1)
				if got := s.wantPlan(t, "free", test.reason); !got.GraceUntil.IsZero() || !got.PaidThrough.IsZero() {
					t.Errorf("entitlements = %+v", got)
				}
			})
		})
	}
}

// Nothing that fails can make the grace longer.
func TestRenewal_OutageDoesNotExtendTheGrace(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		end := start.Add(30 * day)
		s.clock.Advance(30*day - time.Hour)
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		s.provider.SetSubscriptions(customerID, renewing(customerID, end))
		s.clock.Advance(time.Hour + time.Minute)
		if err := s.Reconcile(ctx, user, ""); err != nil { // the last answer for a while
			t.Fatal(err)
		}
		for s.clock.Now().Before(end.Add(3 * time.Hour)) {
			s.wantPlan(t, "pro", billing.ReasonRenewalPending)
			s.provider.Fail(billingtest.OpSubscriptions, billingtest.Fault{Kind: billing.ProviderUnavailable})
			wantErr(t, s.Reconcile(ctx, user, ""), billing.ErrUnavailable)
			s.clock.Advance(min(10*time.Minute, end.Add(3*time.Hour).Sub(s.clock.Now())))
		}
		s.wantPlan(t, "free", billing.ReasonPeriodElapsed)

		// The provider answers again, and has still not charged.
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		s.wantPlan(t, "free", billing.ReasonPeriodElapsed)
		s.clock.Advance(time.Hour)
		if got := must[billing.Health](t)(s.Health(ctx)); got.FailingSubjects != 0 || got.LapsedSubjects != 0 {
			t.Errorf("health = %+v", got)
		}
	})
}

// An operator sees a plan that ended in the grace, because nothing was heard any more.
func TestRenewal_LapsedInTheGrace(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		s.provider.SetSubscriptions(customerID, renewing(customerID, start.Add(30*day)))
		s.clock.Advance(30*day + time.Minute)
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		s.clock.Advance(4 * time.Hour)
		if got := must[billing.Health](t)(s.Health(ctx)); got.LapsedSubjects != 1 {
			t.Errorf("health = %+v, want one lapsed", got)
		}
		if got := must[[]billing.SubjectProblem](t)(s.SubjectProblems(ctx, 10)); len(got) != 1 || !got[0].Lapsed {
			t.Errorf("problems = %+v, want one lapsed", got)
		}
	})
}

func TestReconcileDue_Renewal(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		end := start.Add(30 * day)
		for s.clock.Now().Before(end.Add(-time.Minute)) { // a quiet month
			next := s.subject(t).NextSyncAt.Time()
			if wait := next.Sub(s.clock.Now()); wait > 6*time.Hour || wait < 4*time.Hour+30*time.Minute && !next.Equal(end.Add(10*time.Second)) {
				t.Fatalf("the next look is in %v", wait)
			}
			if !next.Before(end) {
				break
			}
			s.clock.Advance(next.Sub(s.clock.Now()))
			if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
				t.Fatalf("ReconcileDue = %d, %v", n, err)
			}
		}
		if got := s.wantPlan(t, "pro", billing.ReasonActive); !got.PaidThrough.Equal(end) || !got.GraceUntil.Equal(end.Add(3*time.Hour)) || !got.ValidUntil.Equal(got.GraceUntil) {
			t.Fatalf("paid through %v, grace until %v, valid until %v", got.PaidThrough, got.GraceUntil, got.ValidUntil)
		}
		s.clock.Advance(end.Sub(s.clock.Now()) - time.Microsecond)
		s.wantPlan(t, "pro", billing.ReasonActive)
		s.clock.Advance(time.Microsecond)
		s.wantPlan(t, "pro", billing.ReasonRenewalPending)
		if err := s.Reconcile(ctx, user, ""); err != nil { // not a moment after the end
			t.Fatal(err)
		}

		// The provider starts the new period at once, and charges for it an hour later. No
		// webhook says so.
		s.provider.SetSubscriptions(customerID, renewing(customerID, end))
		var waits []time.Duration
		for s.clock.Now().Before(end.Add(time.Hour)) {
			wait := s.subject(t).NextSyncAt.Time().Sub(s.clock.Now())
			waits = append(waits, wait)
			s.clock.Advance(wait)
			if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
				t.Fatalf("ReconcileDue = %d, %v", n, err)
			}
			if got := s.wantPlan(t, "pro", billing.ReasonRenewalPending); !got.PaidThrough.Equal(end) || !got.ValidUntil.Equal(end.Add(3*time.Hour)) {
				t.Fatalf("paid through %v, valid until %v: waiting is no payment", got.PaidThrough, got.ValidUntil)
			}
		}
		if want := []time.Duration{10 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}; !slices.Equal(waits[:4], want) || slices.Max(waits) != 15*time.Minute {
			t.Errorf("waits = %v, want %v and never more than 15 minutes", waits, want)
		}
		renewed := renewing(customerID, end)
		renewed.LatestInvoice, renewed.Items[0].Paid.Through = billing.InvoicePaid, end.Add(30*day)
		s.provider.SetSubscriptions(customerID, renewed)
		s.clock.Advance(s.subject(t).NextSyncAt.Time().Sub(s.clock.Now()))
		must[int](t)(s.ReconcileDue(ctx, 10))
		if got := s.wantPlan(t, "pro", billing.ReasonActive); !got.PaidThrough.Equal(end.Add(30 * day)) {
			t.Errorf("paid through %v", got.PaidThrough)
		}

		// Scheduled to end, earlier than the period. Then it does.
		renewed.CancelAt = s.clock.Now().Add(time.Hour)
		s.provider.SetSubscriptions(customerID, renewed)
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		if got := s.wantPlan(t, "pro", billing.ReasonActive); !got.Canceling || !got.ValidUntil.Equal(renewed.CancelAt) {
			t.Errorf("entitlements = %+v", got)
		}
		s.clock.Advance(time.Hour)
		s.wantPlan(t, "free", billing.ReasonPeriodElapsed)
		s.clock.Advance(10 * time.Second)
		must[int](t)(s.ReconcileDue(ctx, 10))
		for _, want := range []time.Duration{10 * time.Second, 20 * time.Second} {
			wait := s.subject(t).NextSyncAt.Time().Sub(s.clock.Now())
			if wait != want {
				t.Errorf("the provider is late to end it, and the next look is in %v, want %v", wait, want)
			}
			s.clock.Advance(wait)
			if want == 20*time.Second {
				s.provider.SetSubscriptions(customerID, subscribed(billing.StatusCanceled, customerID))
				continue
			}
			must[int](t)(s.ReconcileDue(ctx, 10))
		}
		must[int](t)(s.ReconcileDue(ctx, 10))
		s.wantPlan(t, "free", billing.ReasonEnded)
		if next := s.subject(t).NextSyncAt; next != 0 {
			t.Errorf("an ended subscription is looked at again at %v", next.Time())
		}
	})
}

// Everyone with a current subscription is looked at a few times a day, not all at once.
func TestReconcile_Schedule(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		waits := map[time.Duration]bool{}
		for i, status := range []billing.SubscriptionStatus{
			billing.StatusActive, billing.StatusPastDue, billing.StatusUnpaid, billing.StatusPaused, billing.StatusIncomplete,
			billing.StatusTrialing, "new_status",
		} {
			subject := billing.SubjectRef{Kind: "user", ID: fmt.Sprint(i)}
			customerID := s.customerOf(t, subject)
			subscription := subscribed(status, customerID)
			subscription.ID = fmt.Sprintf("sub_%d", i)
			s.provider.SetSubscriptions(customerID, subscription)
			var wait time.Duration
			for range 2 {
				if err := s.Reconcile(ctx, subject, ""); err != nil {
					t.Fatal(err)
				}
				lease := must[billing.SubjectLease](t)(s.store.ClaimSubject(ctx, subject, worker, ttl))
				if err := s.store.ReleaseSubject(ctx, lease, billing.SubjectResult{}); err != nil {
					t.Fatal(err)
				}
				again := lease.NextSync.Sub(s.clock.Now())
				if wait != 0 && again != wait {
					t.Errorf("%s: %v and then %v, want the same", status, wait, again)
				}
				wait = again
				s.clock.Advance(time.Hour)
			}
			if wait < 4*time.Hour+30*time.Minute || wait > 6*time.Hour {
				t.Errorf("%s: the next look is in %v", status, wait)
			}
			waits[wait] = true
		}
		if len(waits) < 5 {
			t.Errorf("the waits are not spread out: %v", waits)
		}
	})
}

// An instance with an older catalog must not take away what a newer one has sold.
func TestSync_UnknownPrice(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		old := must[*billing.Catalog](t)(billing.ParseCatalog([]byte(`{"version": 1, "default_plan": "free",
			"plans": [{"key": "free", "label": "Free"}, {"key": "pro", "label": "Pro"}],
			"offers": [{"key": "pro-annual-usd-v1", "plan": "pro", "amount_minor": 19000, "currency": "USD", "interval": "year", "price_ref": "BILLING_PRICE_YEAR"}]}`)))
		bindings := must[*billing.Bindings](t)(billing.NewBindings(s.namespace, old, []billing.OfferBinding{{Offer: annual, PriceID: "price_year"}}))
		before := s.process(t, func(c *billing.Config) { c.Bindings = bindings })
		wantErr(t, before.Reconcile(ctx, user, ""), billing.ErrSetupMismatch)
		s.wantPlan(t, "pro", billing.ReasonActive)
		if subject := s.subject(t); subject.SyncError != "price_not_bound" || subject.NextSyncAt.Time().Sub(s.clock.Now()) > 2*time.Minute {
			t.Errorf("subject = %+v, want another attempt soon", subject)
		}
		store, fail := s.faultyStore(t)
		broken := s.process(t, func(c *billing.Config) { c.Bindings, c.Store = bindings, store })
		for n := 1; n < 30; n++ { // if it cannot tell, it changes nothing either
			fail(n)
			s.clock.Advance(pastLease)
			if err := broken.Reconcile(ctx, user, ""); err == nil {
				t.Fatalf("no error with a failure at statement %d", n)
			}
			s.wantPlan(t, "pro", billing.ReasonActive)
		}

		// A price that nobody has ever sold.
		foreign := subscribed(billing.StatusActive, customerID)
		foreign.Items[0].PriceID = "price_foreign"
		s.provider.SetSubscriptions(customerID, foreign)
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		if got := s.wantPlan(t, "free", billing.ReasonUnknownPrice); !got.Quarantined {
			t.Errorf("entitlements = %+v", got)
		}
		_, err := s.Checkout(ctx, buy("click-2"))
		wantErr(t, err, billing.ErrQuarantined)
	})
}

// Nothing here is granted or adopted, and nothing breaks.
func TestSync_StrangeSubscriptions(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		second, foreign, live, unnamed := subscribed(billing.StatusActive, customerID), subscribed(billing.StatusActive, "cus_foreign"),
			subscribed(billing.StatusActive, customerID), subscribed(billing.StatusActive, customerID)
		second.ID, foreign.ID, live.ID, live.Mode, unnamed.ID = "sub_2", "sub_3", "sub_4", billing.ModeLive, ""
		for _, test := range []struct {
			extra  billing.Subscription
			reason billing.AccessReason
			stored int
		}{
			{foreign, billing.ReasonForeignSubscription, 1}, {live, billing.ReasonForeignSubscription, 1},
			{unnamed, billing.ReasonMalformed, 1}, {second, billing.ReasonMultipleSubscriptions, 2},
		} {
			s.provider.SetSubscriptions(customerID, subscribed(billing.StatusCanceled, customerID), test.extra)
			if test.extra.ID == "sub_2" {
				s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID), test.extra)
			}
			if err := s.Reconcile(ctx, user, ""); err != nil {
				t.Fatalf("%s: %v", test.reason, err)
			}
			if got := s.wantPlan(t, "free", test.reason); !got.Quarantined {
				t.Errorf("entitlements = %+v", got)
			}
			if stored := rows[gormstore.Subscription](t, s.env, "id"); len(stored) != test.stored {
				t.Errorf("%s: stored %+v", test.reason, stored)
			}
		}

		// Two subjects can never have the same subscription.
		other := billing.SubjectRef{Kind: "user", ID: "43"}
		otherCustomer := s.customerOf(t, other)
		s.provider.SetSubscriptions(otherCustomer, subscribed(billing.StatusActive, otherCustomer))
		wantErr(t, s.Reconcile(ctx, other, ""), billing.ErrConflict)
		if got := must[billing.Entitlements](t)(s.Entitlements(ctx, other)); got.Plan != "free" {
			t.Errorf("entitlements = %+v", got)
		}
	})
}

func TestReconcile_NeverACustomer(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		if got := rows[gormstore.Subject](t, s.env, "id"); len(got) != 0 || s.calls() != 0 {
			t.Errorf("subjects = %+v and %d calls, want nothing at all", got, s.calls())
		}
		wantErr(t, s.Reconcile(ctx, billing.SubjectRef{Kind: "user"}, ""), billing.ErrInvalidSubject)
	})
}

// The payment completes while an older answer of the provider is being stored.
func TestSync_KeepsTheReconciliationOfACheckout(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		for _, failure := range []error{nil, &billing.ProviderError{Kind: billing.ProviderUnavailable}} {
			s.provider.subscriptions = func(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
				s.provider.subscriptions = nil
				list, err := s.provider.Provider.Subscriptions(ctx, customerID)
				if checkout := s.provider.Checkouts()[0]; checkout.Status == billing.CheckoutOpen {
					s.provider.SetCheckout(checkout.ID, billing.CheckoutComplete, "sub_1")
				} else {
					must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
					s.provider.SetCheckout(s.provider.Checkouts()[1].ID, billing.CheckoutComplete, "sub_1")
				}
				s.clock.Advance(80 * time.Second)
				must[int](t)(s.RecoverOperations(ctx, 10))
				return list, errors.Join(err, failure)
			}
			if err := s.Reconcile(ctx, user, ""); (err == nil) != (failure == nil) {
				t.Fatalf("Reconcile: %v", err)
			}
			if subject := s.subject(t); !subject.NextSyncAt.Time().Equal(s.clock.Now()) {
				t.Errorf("failure = %v: next look at %v, want now", failure, subject.NextSyncAt.Time())
			}
			if failure == nil {
				must[int](t)(s.ReconcileDue(ctx, 10)) // no subscription yet, so nothing is due any more
			}
		}
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

func TestEvent_CheckoutIsOver(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		about := func(id, checkoutID string) {
			must[bool](t)(s.Receive(ctx, billing.Event{ID: id, Type: "checkout.session.expired", CustomerID: customerID, CheckoutID: checkoutID}))
			s.processed(t, 1)
		}
		lookups := s.provider.Calls(billingtest.OpCheckout)
		about("evt_1", "cs_other")
		if got := s.provider.Calls(billingtest.OpCheckout); got != lookups {
			t.Error("an event about another checkout made it look at this one")
		}
		s.provider.SetCheckout(s.provider.Checkouts()[0].ID, billing.CheckoutExpired, "")
		about("evt_2", s.provider.Checkouts()[0].ID)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationExpired, "")
		about("evt_3", s.provider.Checkouts()[0].ID) // once more, with no checkout left

		// The next one was requested, but not created. An event never does that.
		s.provider.Fail(billingtest.OpCreateCheckout, billingtest.Fault{Kind: billing.ProviderAmbiguous})
		s.clock.Advance(time.Second)
		_, err := s.Checkout(ctx, buy("click-2"))
		wantErr(t, err, billing.ErrUnavailable)
		about("evt_4", s.provider.Checkouts()[0].ID)
		s.wantOperation(t, billing.OperationCheckout, billing.OperationPending, "ambiguous")
		s.wantCreated(t, 1, 1)

		// Failing to look after the checkout does not hold up access.
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-2")))
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.provider.Fail(billingtest.OpCheckout, billingtest.Fault{Kind: billing.ProviderUnavailable})
		about("evt_5", s.provider.Checkouts()[1].ID)
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// Finding a subscription that is not stored yet makes the subject due.
func TestCheckout_AlreadySubscribedAsksForReconciliation(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		for i, test := range []struct {
			status billing.SubscriptionStatus
			want   error
			plan   billing.PlanKey
			reason billing.AccessReason
		}{
			{billing.StatusActive, billing.ErrAlreadySubscribed, "pro", billing.ReasonActive},
			{"new_status", billing.ErrQuarantined, "free", billing.ReasonUnknownStatus},
		} {
			subject := billing.SubjectRef{Kind: "user", ID: fmt.Sprint(i)}
			customerID := s.customerOf(t, subject)
			s.clock.Advance(day)
			subscription := subscribed(test.status, customerID)
			subscription.ID = fmt.Sprintf("sub_%d", i)
			s.provider.SetSubscriptions(customerID, subscription)
			_, err := s.Checkout(ctx, billing.Purchase{Subject: subject, Offer: monthly, RequestKey: "click-2"})
			wantErr(t, err, test.want)
			must[int](t)(s.ReconcileDue(ctx, 10))
			if got := must[billing.Entitlements](t)(s.Entitlements(ctx, subject)); got.Plan != test.plan || got.Reason != test.reason {
				t.Errorf("%s: entitlements = %+v", test.status, got)
			}
		}
	})
}

// A slow answer must not make access last longer.
func TestSync_ObservedBeforeTheCall(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.provider.subscriptions = func(context.Context, string) (billing.SubscriptionList, error) {
			s.clock.Advance(time.Minute)
			return billing.SubscriptionList{Complete: true, Items: []billing.Subscription{subscribed(billing.StatusActive, customerID)}}, nil
		}
		if err := s.Reconcile(ctx, user, ""); err != nil {
			t.Fatal(err)
		}
		if got := s.wantPlan(t, "pro", billing.ReasonActive); !got.ObservedAt.Equal(start) || !got.ValidUntil.Equal(start.Add(day)) {
			t.Errorf("observed at %v and valid until %v, want the time before the call", got.ObservedAt, got.ValidUntil)
		}
	})
}

func TestReconcileDue_LeavesWorkOfOthersAlone(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.subscriber(t)
		s.clock.Advance(6 * time.Hour)
		calls := s.calls()
		service := s.process(t, func(c *billing.Config) { c.Store = claimedStore{s.store} })
		if n, err := service.ReconcileDue(ctx, 10); n != 0 || err != nil || s.calls() != calls {
			t.Errorf("ReconcileDue = %d, %v and %d calls, want nothing done and no error", n, err, s.calls()-calls)
		}
	})
}

// slowList returns a list of due work only after another process has done all of it.
type slowList struct {
	billing.Store
	other *billing.Service
}

func (s slowList) DueSubjects(ctx context.Context, limit int) ([]billing.SubjectRef, error) {
	due, err := s.Store.DueSubjects(ctx, limit)
	_, failed := s.other.ReconcileDue(ctx, limit)
	return due, errors.Join(err, failed)
}

func (s slowList) DueOperations(ctx context.Context, limit int) ([]billing.OperationID, error) {
	due, err := s.Store.DueOperations(ctx, limit)
	_, failed := s.other.RecoverOperations(ctx, limit)
	return due, errors.Join(err, failed)
}

// Otherwise more processes would only ask the provider more often.
func TestDueWork_IsDoneOnce(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		service := s.process(t, func(c *billing.Config) { c.Store = slowList{s.store, s.Service} })
		must[billing.CheckoutSession](t)(s.Checkout(ctx, buy("click-1")))
		s.clock.Advance(time.Hour)
		looks := s.provider.Calls(billingtest.OpCheckout)
		if n, err := service.RecoverOperations(ctx, 10); n != 0 || err != nil {
			t.Errorf("RecoverOperations = %d, %v, want nothing left to do", n, err)
		}
		open := s.wantOperation(t, billing.OperationCheckout, billing.OperationOpen, "")
		if looks = s.provider.Calls(billingtest.OpCheckout) - looks; looks != 1 || open.Attempts != 2 {
			t.Errorf("the checkout was read %d times and has %d attempts, want 1 and 2", looks, open.Attempts)
		}

		s.subscriber(t)
		s.clock.Advance(6 * time.Hour)
		calls := s.calls()
		if n, err := service.ReconcileDue(ctx, 10); n != 0 || err != nil || s.calls() != calls+1 {
			t.Errorf("ReconcileDue = %d, %v and %d calls, want nothing left to do and one call", n, err, s.calls()-calls)
		}
		if subject := s.subject(t); subject.LeaseUntil != 0 || subject.SyncFailures != 0 || subject.NextSyncAt == 0 {
			t.Errorf("subject = %+v, want it free and scheduled", subject)
		}
	})
}

// A bad name in the audit trail is the caller's mistake, and says nothing about the subject.
func TestReconcile_BadActor(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.subscriber(t)
		before, calls := s.subject(t), s.calls()
		wantErr(t, s.Reconcile(ctx, user, "Jane Doe"), billing.ErrInvalidRequest)
		wantErr(t, s.Activate(ctx, "Jane Doe"), billing.ErrInvalidRequest)
		if after := s.subject(t); after != before || s.calls() != calls {
			t.Errorf("subject = %+v after %d calls, want %+v", after, s.calls()-calls, before)
		}
	})
}

// The event's lease ends while its checkout is looked at, before the subject is claimed.
func TestProcessEvents_EventLeaseLost(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		checkoutID := s.provider.Checkouts()[0].ID
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusActive, customerID))
		s.provider.checkout = func(ctx context.Context, id string) (billing.Checkout, error) {
			s.provider.checkout = nil
			s.clock.Advance(pastLease)
			return s.provider.Provider.Checkout(ctx, id)
		}
		must[bool](t)(s.Receive(ctx, billing.Event{ID: "evt_1", Type: "checkout.session.completed", CustomerID: customerID, CheckoutID: checkoutID}))
		if n, err := s.ProcessEvents(ctx, 1); n != 1 || err != nil {
			t.Errorf("ProcessEvents = %d, %v", n, err)
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
		if subject := s.subject(t); subject.SyncFailures != 0 || subject.LeaseUntil != 0 {
			t.Errorf("subject = %+v, want it free and without a failure", subject)
		}
		s.processed(t, 1)
		s.wantPlan(t, "pro", billing.ReasonActive)
	})
}

// The process is stopped while the provider is being asked. That is not a failure.
func TestSync_Stopping(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		s.receive(t, "evt_1", "invoice.paid", customerID)
		scheduled := s.subject(t).NextSyncAt
		stop := func(err error) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			s.provider.subscriptions = func(call context.Context, customerID string) (billing.SubscriptionList, error) {
				s.provider.subscriptions = nil
				if deadline, ok := call.Deadline(); !ok || time.Until(deadline) > 2*time.Minute {
					t.Errorf("deadline = %v, %t, want one within the lease", deadline, ok)
				}
				list, _ := s.provider.Provider.Subscriptions(call, customerID)
				cancel()
				return list, err
			}
			return ctx, cancel
		}
		ctx, cancel := stop(&billing.ProviderError{Kind: billing.ProviderUnavailable})
		defer cancel()
		if n, err := s.ProcessEvents(ctx, 10); n != 1 || err != nil {
			t.Errorf("ProcessEvents = %d, %v", n, err)
		}
		event, subject := s.event(t, "evt_1"), s.subject(t)
		if event.State != "pending" || !event.DueAt.Time().Equal(s.clock.Now()) || event.LeaseUntil != 0 {
			t.Errorf("event = %+v, want it due at once", event)
		}
		if subject.SyncFailures != 0 || subject.NextSyncAt != scheduled || subject.LeaseUntil != 0 {
			t.Errorf("subject = %+v, want it as before", subject)
		}

		// An answer that was received is stored.
		ctx, cancel = stop(nil)
		defer cancel()
		must[int](t)(s.ProcessEvents(ctx, 10))
		if event := s.event(t, "evt_1"); event.State != "done" {
			t.Errorf("event = %+v, want the result kept", event)
		}
	})
}

// Two processes share the work. Both are stopped in the middle of it, and a third one
// finds everything that is left.
func TestRun_StoppedAndResumed(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		const subjects = 30
		for i := range subjects {
			customerID := s.customerOf(t, billing.SubjectRef{Kind: "user", ID: fmt.Sprint(i)})
			subscription := subscribed(billing.StatusActive, customerID)
			subscription.ID = fmt.Sprintf("sub_%d", i)
			s.provider.SetSubscriptions(customerID, subscription)
			s.receive(t, fmt.Sprintf("evt_%d", i), "customer.subscription.created", customerID)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var mu sync.Mutex
		calls := 0
		s.provider.subscriptions = func(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
			list, err := s.provider.Provider.Subscriptions(ctx, customerID)
			mu.Lock()
			defer mu.Unlock()
			if calls++; calls == subjects/2 {
				cancel()
			}
			return list, err
		}
		report := func(err error) { // a busy SQLite is the only thing that may go wrong
			if !errors.Is(err, billing.ErrUnavailable) {
				t.Errorf("reported: %v", err)
			}
		}
		other := s.process(t, func(c *billing.Config) { c.Store = s.newStore(t, s.namespace) })
		var wg sync.WaitGroup
		wg.Go(func() { s.Run(ctx, report) })
		wg.Go(func() { other.Run(ctx, report) })
		wg.Wait()
		done := 0
		for _, event := range rows[gormstore.InboxEvent](t, s.env, "id") {
			if event.State == "done" {
				done++
			}
		}
		if done == 0 || done == subjects {
			t.Errorf("%d events were done when it stopped", done)
		}

		s.clock.Advance(pastLease)
		third := s.process(t, nil)
		must[int](t)(third.ProcessEvents(context.Background(), 2*subjects))
		for _, event := range rows[gormstore.InboxEvent](t, s.env, "id") {
			if event.State != "done" {
				t.Errorf("event = %+v", event)
			}
		}
		if audit := rows[gormstore.AuditEntry](t, s.env, "id"); len(audit) != subjects {
			t.Errorf("%d audit entries, want one for each of %d subjects", len(audit), subjects)
		}
	})
}
