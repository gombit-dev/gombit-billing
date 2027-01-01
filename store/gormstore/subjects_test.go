package gormstore_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// paid is a decision for the pro plan, observed now.
func paid(e env) billing.Access {
	now := e.clock.Now()
	return billing.Access{
		Plan: "pro", Offer: "pro-monthly-usd-v1", SubscriptionID: "sub_1",
		Status: billing.StatusActive, Reason: billing.ReasonActive,
		PaidThrough: now.Add(20 * 24 * time.Hour), ValidUntil: now.Add(24 * time.Hour), ObservedAt: now,
	}
}

func free(e env, status billing.SubscriptionStatus, reason billing.AccessReason) billing.Access {
	return billing.Access{Plan: "free", Status: status, Reason: reason, ObservedAt: e.clock.Now()}
}

func subscription(id string) billing.Subscription {
	return billing.Subscription{
		ID: id, CustomerID: "cus_1", Mode: billing.ModeTest, Status: billing.StatusActive,
		Items: []billing.SubscriptionItem{{PriceID: "price_1", Quantity: 1, PeriodEnd: start.Add(20 * 24 * time.Hour)}},
	}
}

func claim(t testing.TB, e env, owner string) billing.SubjectLease {
	t.Helper()
	return must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, user, owner, ttl))
}

func apply(t testing.TB, e env, access billing.Access) {
	t.Helper()
	if err := e.store.Apply(ctx, claim(t, e, worker), billing.Projection{Access: access}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

func TestAccess_UnknownSubjectHasNoDecision(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		if access, err := e.store.Access(ctx, user); err != nil || access != (billing.Access{}) {
			t.Errorf("Access = %+v, %v, want a zero value", access, err)
		}
		if got := rows[gormstore.Subject](t, e, "id"); len(got) != 0 {
			t.Errorf("reading created %d subjects", len(got))
		}
	})
}

func TestApply_RoundTrip(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		e.clock.Advance(123456 * time.Microsecond)
		want := paid(e)
		want.Canceling = true
		apply(t, e, want)
		if got := must[billing.Access](t)(e.store.Access(ctx, user)); got != want {
			t.Errorf("Access = %+v\nwant     %+v", got, want)
		}

		e.clock.Advance(time.Second)
		want = free(e, billing.StatusActive, billing.ReasonUnknownPrice)
		want.Quarantined = true
		apply(t, e, want)
		if got := must[billing.Access](t)(e.store.Access(ctx, user)); got != want {
			t.Errorf("Access = %+v\nwant     %+v", got, want)
		}
	})
}

// Rounding up would extend access.
func TestApply_RoundsTimesDown(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		access := paid(e)
		access.ValidUntil = start.Add(time.Hour + 999*time.Nanosecond)
		apply(t, e, access)
		if got := must[billing.Access](t)(e.store.Access(ctx, user)); !got.ValidUntil.Equal(start.Add(time.Hour)) {
			t.Errorf("ValidUntil = %v, want %v", got.ValidUntil, start.Add(time.Hour))
		}
	})
}

func TestClaimSubject(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		first := claim(t, e, worker)
		if first.Epoch != 1 || !first.ClaimedAt.Equal(start) || !first.Until.Equal(start.Add(ttl)) {
			t.Errorf("lease = %+v", first)
		}
		for _, owner := range []string{worker, other} {
			_, err := e.store.ClaimSubject(ctx, user, owner, ttl)
			wantErr(t, err, billing.ErrLeaseHeld)
		}

		e.clock.Advance(ttl - time.Microsecond)
		_, err := e.store.ClaimSubject(ctx, user, other, ttl)
		wantErr(t, err, billing.ErrLeaseHeld)
		e.clock.Advance(time.Microsecond)
		second := claim(t, e, other)
		if second.Epoch != 2 {
			t.Errorf("Epoch = %d, want 2", second.Epoch)
		}

		wantErr(t, e.store.ReleaseSubject(ctx, first, billing.SubjectResult{}), billing.ErrLeaseLost)
		if err := e.store.ReleaseSubject(ctx, second, billing.SubjectResult{}); err != nil {
			t.Fatal(err)
		}
		wantErr(t, e.store.ReleaseSubject(ctx, second, billing.SubjectResult{}), billing.ErrLeaseLost)
		if third := claim(t, e, worker); third.Epoch != 3 {
			t.Errorf("Epoch = %d, want 3: a release must not reuse an epoch", third.Epoch)
		}
	})
}

func TestClaimSubject_RefusesInvalidRequests(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		_, err := e.store.ClaimSubject(ctx, billing.SubjectRef{Kind: "user"}, worker, ttl)
		wantErr(t, err, billing.ErrInvalidSubject)
		for _, tt := range []struct {
			owner string
			ttl   time.Duration
		}{{"", ttl}, {"a b", ttl}, {strings.Repeat("a", 65), ttl}, {worker, 0}, {worker, billing.MinLease - 1}, {worker, billing.MaxLease + 1}} {
			_, err := e.store.ClaimSubject(ctx, user, tt.owner, tt.ttl)
			wantErr(t, err, billing.ErrInvalidRequest)
		}
	})
}

// MySQL's default collation would make these one subject.
func TestSubjects_DifferInCase(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		lower, upper := billing.SubjectRef{Kind: "user", ID: "abc"}, billing.SubjectRef{Kind: "user", ID: "ABC"}
		lease := must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, lower, worker, ttl))
		if err := e.store.Apply(ctx, lease, billing.Projection{Access: paid(e)}); err != nil {
			t.Fatal(err)
		}
		if access := must[billing.Access](t)(e.store.Access(ctx, upper)); access != (billing.Access{}) {
			t.Errorf("%s got the access of %s: %+v", upper, lower, access)
		}
		must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, upper, worker, ttl))
		if got := rows[gormstore.Subject](t, e, "id"); len(got) != 2 {
			t.Errorf("%d subjects, want 2", len(got))
		}
	})
}

func TestNamespaces_AreSeparate(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		apply(t, e, paid(e))
		live := e.namespace
		live.Mode = billing.ModeLive
		store := e.newStore(t, live)
		if access := must[billing.Access](t)(store.Access(ctx, user)); access != (billing.Access{}) {
			t.Errorf("live mode sees test access: %+v", access)
		}
		claim(t, e, worker)
		must[billing.SubjectLease](t)(store.ClaimSubject(ctx, user, worker, ttl))

		id := begin(t, e, checkout("click-1")).ID
		_, err := store.Operation(ctx, id)
		wantErr(t, err, billing.ErrNotFound)
		_, err = store.ClaimOperation(ctx, id, worker, ttl)
		wantErr(t, err, billing.ErrNotFound)

		// A lease from one namespace is worth nothing in the other.
		e.clock.Advance(ttl)
		lease := claim(t, e, worker)
		wantErr(t, store.Apply(ctx, lease, billing.Projection{Access: paid(e)}), billing.ErrLeaseLost)
		wantErr(t, store.ReleaseSubject(ctx, lease, billing.SubjectResult{}), billing.ErrLeaseLost)
	})
}

func TestApply_StaleWorkerCannotOverwrite(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		stale := claim(t, e, worker)
		old := billing.Projection{Access: paid(e), Subscriptions: []billing.Subscription{subscription("sub_1")}}

		e.clock.Advance(ttl)
		// Nobody else has claimed it yet, but the time is up.
		wantErr(t, e.store.Apply(ctx, stale, old), billing.ErrLeaseLost)

		current := claim(t, e, other)
		wantErr(t, e.store.Apply(ctx, stale, old), billing.ErrLeaseLost)
		want := free(e, billing.StatusCanceled, billing.ReasonEnded)
		if err := e.store.Apply(ctx, current, billing.Projection{Access: want}); err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, e)
		wantErr(t, e.store.Apply(ctx, stale, old), billing.ErrLeaseLost)

		// From here on the observation is fresh, so that only the lease is wrong.
		fresh := billing.Projection{Access: paid(e), Subscriptions: old.Subscriptions}
		wantErr(t, e.store.Apply(ctx, current, fresh), billing.ErrLeaseLost) // applied already

		// The same owner with an older epoch is stale too.
		again := claim(t, e, other)
		forged := again
		forged.Epoch = current.Epoch
		wantErr(t, e.store.Apply(ctx, forged, fresh), billing.ErrLeaseLost)
		forged = again
		forged.Owner = worker
		wantErr(t, e.store.Apply(ctx, forged, fresh), billing.ErrLeaseLost)
		if err := e.store.ReleaseSubject(ctx, again, billing.SubjectResult{}); err != nil {
			t.Fatal(err)
		}

		if got := must[billing.Access](t)(e.store.Access(ctx, user)); got != want {
			t.Errorf("Access = %+v, want %+v", got, want)
		}
		if after := rows[gormstore.Subscription](t, e, "id"); len(after) != 0 {
			t.Errorf("a stale worker stored subscriptions: %+v\nbefore: %s", after, before)
		}
	})
}

func TestApply_LastMomentOfTheLease(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		lease := claim(t, e, worker)
		e.clock.Advance(ttl - time.Microsecond)
		if err := e.store.Apply(ctx, lease, billing.Projection{Access: paid(e)}); err != nil {
			t.Errorf("Apply within the lease: %v", err)
		}
	})
}

// Fetching first and claiming afterwards would let an old answer win.
func TestApply_RefusesObservationFromBeforeTheClaim(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		early := paid(e)
		e.clock.Advance(time.Microsecond)
		lease := claim(t, e, worker)
		wantErr(t, e.store.Apply(ctx, lease, billing.Projection{Access: early}), billing.ErrInvalidObservation)
		wantErr(t, e.store.Apply(ctx, lease, billing.Projection{}), billing.ErrInvalidObservation)
		if err := e.store.Apply(ctx, lease, billing.Projection{Access: paid(e)}); err != nil {
			t.Errorf("the lease must survive a refused observation: %v", err)
		}
	})
}

func TestApply_AuditsTransitionsOnly(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		apply(t, e, paid(e))
		e.clock.Advance(time.Hour)
		apply(t, e, paid(e)) // later ValidUntil, same decision
		e.clock.Advance(time.Hour)
		if err := e.store.Apply(ctx, claim(t, e, worker), billing.Projection{
			Access: free(e, billing.StatusPastDue, billing.ReasonDelinquent), Actor: "operator:7",
		}); err != nil {
			t.Fatal(err)
		}

		audit := rows[gormstore.AuditEntry](t, e, "occurred_at")
		if len(audit) != 2 {
			t.Fatalf("audit = %+v, want 2 entries", audit)
		}
		if audit[0].Before != "" || audit[0].After != "pro/pro-monthly-usd-v1/active/active" || audit[0].Actor != "system" {
			t.Errorf("first entry = %+v", audit[0])
		}
		if audit[1].Before != audit[0].After || audit[1].After != "free//past_due/delinquent" || audit[1].Actor != "operator:7" {
			t.Errorf("second entry = %+v", audit[1])
		}
		if access := rows[gormstore.Access](t, e, "subject_id"); len(access) != 1 || access[0].Generation != 3 {
			t.Errorf("access = %+v, want one row at generation 3", access)
		}
	})
}

func TestApply_KeepsEndedSubscriptions(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store := func(subscriptions ...billing.Subscription) {
			t.Helper()
			if err := e.store.Apply(ctx, claim(t, e, worker), billing.Projection{Access: paid(e), Subscriptions: subscriptions}); err != nil {
				t.Fatal(err)
			}
		}
		ended := subscription("sub_1")
		store(ended)
		store(ended) // the same values again, which MySQL reports as no change
		ended.Status, ended.CancelAt = billing.StatusCanceled, start.Add(time.Hour)
		store(ended, subscription("sub_2"))
		store(subscription("sub_2"))

		got := rows[gormstore.Subscription](t, e, "subscription_id")
		if len(got) != 2 || got[0].Status != "canceled" || got[0].CancelAt.Time() != start.Add(time.Hour) || got[1].Status != "active" {
			t.Errorf("subscriptions = %+v", got)
		}
	})
}

func TestApply_NeverMovesASubscriptionToAnotherSubject(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		projection := billing.Projection{Access: paid(e), Subscriptions: []billing.Subscription{subscription("sub_1")}}
		if err := e.store.Apply(ctx, claim(t, e, worker), projection); err != nil {
			t.Fatal(err)
		}
		thief := billing.SubjectRef{Kind: "user", ID: "43"}
		lease := must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, thief, worker, ttl))
		wantErr(t, e.store.Apply(ctx, lease, projection), billing.ErrConflict)
		if access := must[billing.Access](t)(e.store.Access(ctx, thief)); access != (billing.Access{}) {
			t.Errorf("access was stored despite the conflict: %+v", access)
		}
		projection.Subscriptions = []billing.Subscription{{ID: ""}}
		wantErr(t, e.store.Apply(ctx, lease, projection), billing.ErrInvalidRequest)
	})
}

func TestApply_FinishesTheEventInTheSameTransaction(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		must[bool](t)(e.store.ReceiveEvent(ctx, billing.Event{ID: "evt_1", Type: "customer.subscription.updated"}))
		stale := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl))
		e.clock.Advance(ttl)
		event := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, other, ttl))

		lease := claim(t, e, worker)
		before := snapshot(t, e)
		wantErr(t, e.store.Apply(ctx, lease, billing.Projection{Access: paid(e), Event: &stale}), billing.ErrLeaseLost)
		if after := snapshot(t, e); after != before {
			t.Errorf("a lost event lease left changes:\n%s\nbefore:\n%s", after, before)
		}
		if err := e.store.Apply(ctx, lease, billing.Projection{Access: paid(e), Event: &event}); err != nil {
			t.Fatal(err)
		}
		inbox := rows[gormstore.InboxEvent](t, e, "id")
		if inbox[0].State != "done" || inbox[0].CompletedAt.Time() != e.clock.Now() {
			t.Errorf("event = %+v, want done", inbox[0])
		}
		if audit := rows[gormstore.AuditEntry](t, e, "id"); len(audit) != 1 || audit[0].CorrelationID != "evt_1" {
			t.Errorf("audit = %+v, want the event as correlation ID", audit)
		}
		_, err := e.store.ClaimEvent(ctx, worker, ttl)
		wantErr(t, err, billing.ErrNotFound)
	})
}

// Whichever statement fails, nothing is stored and the same lease still works.
func TestApply_IsAtomic(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store, failAt := e.faultyStore(t)
		must[bool](t)(e.store.ReceiveEvent(ctx, billing.Event{ID: "evt_1", Type: "invoice.paid"}))
		event := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl))
		lease := claim(t, e, worker)
		projection := billing.Projection{
			Access: paid(e), Event: &event, NextSync: start.Add(time.Hour),
			Subscriptions: []billing.Subscription{subscription("sub_1"), subscription("sub_2")},
		}
		before := snapshot(t, e)
		for n := 1; ; n++ {
			if n > 50 {
				t.Fatal("Apply never succeeded")
			}
			failAt(n)
			err := store.Apply(ctx, lease, projection)
			if err == nil {
				if n < 8 {
					t.Errorf("only %d statements were failed", n-1)
				}
				break
			}
			wantErr(t, err, billing.ErrUnavailable)
			if after := snapshot(t, e); after != before {
				t.Fatalf("failing statement %d left changes:\n%s\nbefore:\n%s", n, after, before)
			}
		}
		if got := must[billing.Access](t)(e.store.Access(ctx, user)); got != projection.Access {
			t.Errorf("Access = %+v", got)
		}
	})
}

// A transaction that waited for a lock can outlive its lease. Another worker may
// then hold the next one, so nothing may be committed.
func TestApply_LeaseEndsDuringTheTransaction(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store, waitAt := e.slowStore(t)
		must[bool](t)(e.store.ReceiveEvent(ctx, billing.Event{ID: "evt_1", Type: "invoice.paid"}))
		for name, leases := range map[string]struct{ subject, event time.Duration }{
			"subject": {time.Minute, 2 * time.Minute},
			"event":   {2 * time.Minute, time.Minute},
		} {
			for n := 1; n <= 5; n++ {
				event := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, leases.event))
				lease := must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, user, worker, leases.subject))
				before := snapshot(t, e)
				waitAt(n, time.Minute)
				err := store.Apply(ctx, lease, billing.Projection{
					Access: paid(e), Event: &event, Subscriptions: []billing.Subscription{subscription("sub_1")},
				})
				if !errors.Is(err, billing.ErrLeaseLost) {
					t.Fatalf("%s lease ended at statement %d: error = %v, want ErrLeaseLost", name, n, err)
				}
				if after := snapshot(t, e); after != before {
					t.Fatalf("%s lease ended at statement %d, but something was stored:\n%s", name, n, after)
				}
				e.clock.Advance(time.Hour)
			}
		}
	})
}

func TestApply_SubscriptionTakenByAnotherSubjectMeanwhile(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		rival := must[billing.SubjectLease](t)(e.store.ClaimSubject(ctx, billing.SubjectRef{Kind: "user", ID: "43"}, other, ttl))
		taken := false
		store := e.watchedStore(t, func(tx *gorm.DB) {
			// The lookup has an empty row to fill. The insert has one with an ID.
			if row, ok := tx.Statement.Dest.(*gormstore.Subscription); !ok || row.ID == "" || taken {
				return
			}
			taken = true
			_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Create(&gormstore.Subscription{
				ID: gormstore.ASCII(rival.RowID), Namespace: gormstore.ASCII(e.namespace.String()),
				SubjectID: gormstore.ASCII(rival.RowID), SubscriptionID: "sub_1",
			}).Error)
		})
		err := store.Apply(ctx, claim(t, e, worker), billing.Projection{
			Access: paid(e), Subscriptions: []billing.Subscription{subscription("sub_1")},
		})
		if !taken {
			t.Fatal("the rival never acted")
		}
		wantErr(t, err, billing.ErrConflict)
		if access := must[billing.Access](t)(e.store.Access(ctx, user)); access != (billing.Access{}) {
			t.Errorf("access was stored despite the conflict: %+v", access)
		}
	})
}

func TestDueSubjects(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		due := func() []billing.SubjectRef { return must[[]billing.SubjectRef](t)(e.store.DueSubjects(ctx, 10)) }
		lease := claim(t, e, worker)
		if err := e.store.Apply(ctx, lease, billing.Projection{Access: paid(e), NextSync: start.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(time.Hour - time.Microsecond)
		if got := due(); len(got) != 0 {
			t.Errorf("due too early: %v", got)
		}
		e.clock.Advance(time.Microsecond)
		if got := due(); len(got) != 1 || got[0] != user {
			t.Errorf("DueSubjects = %v, want %v", got, user)
		}
		claim(t, e, worker)
		if got := due(); len(got) != 0 {
			t.Errorf("a claimed subject is not due: %v", got)
		}
		e.clock.Advance(ttl) // the worker crashed
		if got := due(); len(got) != 1 {
			t.Errorf("DueSubjects = %v, want the abandoned subject", got)
		}
		apply(t, e, paid(e))
		if got := due(); len(got) != 0 {
			t.Errorf("nothing is scheduled: %v", got)
		}
	})
}

func TestClaimSubject_ConcurrentlyHasOneWinner(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		stores := []*gormstore.Store{e.store, e.newStore(t, e.namespace)}
		for round := range 5 {
			var won atomic.Int32
			var wg sync.WaitGroup
			for i := range 12 {
				wg.Go(func() {
					_, err := stores[i%2].ClaimSubject(ctx, user, fmt.Sprintf("worker-%d", i), ttl)
					switch {
					case err == nil:
						won.Add(1)
					case !errors.Is(err, billing.ErrLeaseHeld) && !errors.Is(err, billing.ErrUnavailable):
						t.Errorf("unexpected error: %v", err)
					}
				})
			}
			wg.Wait()
			if won.Load() != 1 {
				t.Fatalf("round %d: %d winners, want 1", round, won.Load())
			}
			if got := rows[gormstore.Subject](t, e, "id"); len(got) != 1 || int(got[0].LeaseEpoch) != round+1 {
				t.Fatalf("subjects = %+v, want one at epoch %d", got, round+1)
			}
			e.clock.Advance(ttl)
		}
	})
}

// Workers race on one subject while leases expire under them. The provider's state
// is a counter. Stored state must only ever move forward.
func TestApply_ConcurrentWorkersConverge(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		var version, applied, lost atomic.Int64
		stores := []*gormstore.Store{e.store, e.newStore(t, e.namespace)}
		var wg sync.WaitGroup
		for i := range 8 {
			random := rand.New(rand.NewPCG(1, uint64(i))) //nolint:gosec // repeatable on purpose
			wg.Go(func() {
				// Until both outcomes happened often enough, however fast the database is.
				for try := 0; try < 5000 && (applied.Load() < 20 || lost.Load() < 10); try++ {
					store := stores[i%2]
					lease, err := store.ClaimSubject(ctx, user, fmt.Sprintf("worker-%d", i), time.Minute)
					if errors.Is(err, billing.ErrLeaseHeld) || errors.Is(err, billing.ErrUnavailable) {
						// Time has to pass, in case the holder failed and never returns.
						e.clock.Advance(100 * time.Millisecond)
						continue
					}
					if err != nil {
						t.Errorf("ClaimSubject: %v", err)
						return
					}
					access := paid(e) // the time is read before the fetch
					access.Offer = billing.OfferKey(fmt.Sprintf("v%06d", version.Add(1)))
					if random.IntN(3) == 0 {
						e.clock.Advance(time.Minute) // too slow: somebody else may go on
					}
					switch err := store.Apply(ctx, lease, billing.Projection{Access: access}); {
					case err == nil:
						applied.Add(1)
					case errors.Is(err, billing.ErrLeaseLost):
						lost.Add(1)
					case !errors.Is(err, billing.ErrUnavailable):
						t.Errorf("Apply: %v", err)
					}
				}
			})
		}
		wg.Wait()
		if applied.Load() < 20 || lost.Load() < 10 {
			t.Fatalf("applied %d, lost %d: the test needs more of both", applied.Load(), lost.Load())
		}

		// Each entry continues where another one ended, so they form one history.
		audit := rows[gormstore.AuditEntry](t, e, "after_state")
		if int64(len(audit)) != applied.Load() {
			t.Errorf("%d audit entries for %d applied projections", len(audit), applied.Load())
		}
		previous := gormstore.ASCII("")
		for _, entry := range audit {
			if entry.Before != previous {
				t.Fatalf("history goes from %q to %q, but the state before was %q", entry.Before, entry.After, previous)
			}
			previous = entry.After
		}
	})
}

func TestReleaseSubject_AfterAFailure(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		stored := func() gormstore.Subject { return rows[gormstore.Subject](t, e, "id")[0] }
		if err := e.store.Apply(ctx, claim(t, e, worker), billing.Projection{Access: paid(e), NextSync: start.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		lease := claim(t, e, worker)
		if !lease.NextSync.Equal(start.Add(time.Hour)) || lease.Failures != 0 {
			t.Errorf("lease = %+v", lease)
		}
		for _, result := range []billing.SubjectResult{{ErrorCode: "unavailable"}, {RetryAt: start, ErrorCode: "No such customer"}} {
			wantErr(t, e.store.ReleaseSubject(ctx, lease, result), billing.ErrInvalidRequest)
		}
		if err := e.store.ReleaseSubject(ctx, lease, billing.SubjectResult{}); err != nil {
			t.Fatal(err)
		}
		if got := stored(); !got.NextSyncAt.Time().Equal(start.Add(time.Hour)) || got.SyncFailures != 0 || got.LeaseUntil != 0 {
			t.Errorf("subject = %+v, want only the lease ended", got)
		}

		for n := 1; n <= 2; n++ {
			retryAt := start.Add(time.Duration(n) * time.Minute)
			if err := e.store.ReleaseSubject(ctx, claim(t, e, worker), billing.SubjectResult{RetryAt: retryAt, ErrorCode: "unavailable"}); err != nil {
				t.Fatal(err)
			}
			if got := stored(); !got.NextSyncAt.Time().Equal(retryAt) || got.SyncFailures != n || got.SyncError != "unavailable" {
				t.Errorf("after %d failures: %+v", n, got)
			}
		}
		apply(t, e, paid(e))
		if got := stored(); got.NextSyncAt != 0 || got.SyncFailures != 0 || got.SyncError != "" {
			t.Errorf("subject = %+v, want the failures forgotten", got)
		}
	})
}

// A checkout that finishes while a subject is claimed must be looked at again.
func TestSaveOperation_SyncsTheSubject(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		_, err := e.store.OpenCheckout(ctx, user)
		wantErr(t, err, billing.ErrNotFound)
		_, err = e.store.OpenCheckout(ctx, billing.SubjectRef{})
		wantErr(t, err, billing.ErrInvalidSubject)
		for i, end := range []func(billing.SubjectLease) error{
			func(lease billing.SubjectLease) error {
				return e.store.Apply(ctx, lease, billing.Projection{Access: paid(e), NextSync: start.Add(time.Hour)})
			},
			func(lease billing.SubjectLease) error {
				return e.store.ReleaseSubject(ctx, lease, billing.SubjectResult{RetryAt: e.clock.Now().Add(time.Hour)})
			},
		} {
			id := begin(t, e, checkout(fmt.Sprintf("click-%d", i))).ID
			if got := must[billing.OperationID](t)(e.store.OpenCheckout(ctx, user)); got != id {
				t.Errorf("OpenCheckout = %q, want %q", got, id)
			}
			lease := claim(t, e, worker)
			must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{
				State: billing.OperationSucceeded, CheckoutID: fmt.Sprintf("cs_%d", i), SyncSubject: true,
			}))
			finished := e.clock.Now()
			if got := rows[gormstore.Subject](t, e, "id")[0].NextSyncAt.Time(); !got.Equal(finished) {
				t.Errorf("next sync = %v, want %v", got, finished)
			}
			if err := end(lease); err != nil {
				t.Fatal(err)
			}
			if got := rows[gormstore.Subject](t, e, "id")[0].NextSyncAt.Time(); !got.Equal(finished) {
				t.Errorf("next sync = %v, want it kept at %v", got, finished)
			}
			if due := must[[]billing.SubjectRef](t)(e.store.DueSubjects(ctx, 10)); len(due) != 1 {
				t.Errorf("DueSubjects = %v", due)
			}
			e.clock.Advance(time.Second)
		}
		_, err = e.store.OpenCheckout(ctx, user)
		wantErr(t, err, billing.ErrNotFound)

		id := begin(t, e, checkout("click-9")).ID
		before := rows[gormstore.Subject](t, e, "id")[0].NextSyncAt
		must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationFailed}))
		if got := rows[gormstore.Subject](t, e, "id")[0].NextSyncAt; got != before {
			t.Errorf("next sync = %v, want %v: nobody asked for it", got, before)
		}
	})
}
