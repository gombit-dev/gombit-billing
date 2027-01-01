package gormstore_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

func event(id string) billing.Event {
	return billing.Event{ID: id, Type: "customer.subscription.updated", CustomerID: "cus_1", SubscriptionID: "sub_1"}
}

func TestReceiveEvent(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		for i, want := range []bool{true, false, false} {
			if got := must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_1"))); got != want {
				t.Errorf("delivery %d: recorded = %t, want %t", i+1, got, want)
			}
		}
		if !must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_A"))) || !must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_a"))) {
			t.Error("event IDs that differ in case are different events")
		}
		live := e.namespace
		live.Mode = billing.ModeLive
		if !must[bool](t)(e.newStore(t, live).ReceiveEvent(ctx, event("evt_1"))) {
			t.Error("another namespace has its own events")
		}

		for name, broken := range map[string]billing.Event{
			"no ID":              {Type: "invoice.paid"},
			"no type":            {ID: "evt_2"},
			"malformed type":     {ID: "evt_2", Type: "invoice paid"},
			"overlong type":      {ID: "evt_2", Type: strings.Repeat("a", 101)},
			"malformed customer": {ID: "evt_2", Type: "invoice.paid", CustomerID: "joe@example.com"},
		} {
			if _, err := e.store.ReceiveEvent(ctx, broken); !errors.Is(err, billing.ErrInvalidRequest) {
				t.Errorf("%s: error = %v, want ErrInvalidRequest", name, err)
			}
		}
	})
}

func TestReceiveEvent_ConcurrentDuplicates(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		stores := []*gormstore.Store{e.store, e.newStore(t, e.namespace)}
		var recorded, failed atomic.Int32
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				switch ok, err := stores[i%2].ReceiveEvent(ctx, event("evt_1")); {
				case err != nil:
					failed.Add(1)
				case ok:
					recorded.Add(1)
				}
			})
		}
		wg.Wait()
		if recorded.Load() != 1 || failed.Load() != 0 || len(rows[gormstore.InboxEvent](t, e, "id")) != 1 {
			t.Errorf("recorded %d times, %d failures, want 1 and 0", recorded.Load(), failed.Load())
		}
	})
}

// The handler answers 2xx if there is no error, so a failure must be one.
func TestReceiveEvent_FailureIsNeverSuccess(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store, failAt := e.faultyStore(t)
		for n := 1; n <= 2; n++ {
			failAt(n)
			recorded, err := store.ReceiveEvent(ctx, event(fmt.Sprintf("evt_%d", n)))
			if recorded {
				t.Errorf("statement %d failed but the event counts as recorded", n)
			}
			wantErr(t, err, billing.ErrUnavailable)
		}
		failAt(0)
		must[bool](t)(store.ReceiveEvent(ctx, event("evt_1"))) // the provider delivers again
		if got := rows[gormstore.InboxEvent](t, e, "id"); len(got) != 2 {
			t.Errorf("%d events, want 2", len(got))
		}
	})
}

func TestClaimEvent_Lifecycle(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		none := func(when string) {
			t.Helper()
			if got, err := e.store.ClaimEvent(ctx, other, ttl); !errors.Is(err, billing.ErrNotFound) {
				t.Fatalf("%s: ClaimEvent = %+v, %v, want ErrNotFound", when, got, err)
			}
		}
		none("empty inbox")
		must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_1")))
		first := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl))
		if first.Event != event("evt_1") || first.Attempts != 1 || first.Epoch != 1 {
			t.Errorf("lease = %+v", first)
		}
		none("claimed")

		e.clock.Advance(ttl) // the worker crashed
		again := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, other, ttl))
		if again.Attempts != 2 || again.Epoch != 2 {
			t.Errorf("lease = %+v, want the second attempt", again)
		}
		wantErr(t, e.store.FinishEvent(ctx, first, billing.EventResult{}), billing.ErrLeaseLost)

		retryAt := e.clock.Now().Add(time.Hour)
		wantErr(t, e.store.FinishEvent(ctx, again, billing.EventResult{RetryAt: retryAt, Dead: true}), billing.ErrInvalidRequest)
		wantErr(t, e.store.FinishEvent(ctx, again, billing.EventResult{ErrorCode: "No such customer"}), billing.ErrInvalidRequest)
		if err := e.store.FinishEvent(ctx, again, billing.EventResult{RetryAt: retryAt, ErrorCode: "unknown_customer"}); err != nil {
			t.Fatal(err)
		}
		none("waiting for the retry")
		e.clock.Advance(time.Hour)
		third := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl))
		if third.Attempts != 3 {
			t.Errorf("Attempts = %d, want 3", third.Attempts)
		}
		if err := e.store.FinishEvent(ctx, third, billing.EventResult{Dead: true, ErrorCode: "unknown_customer"}); err != nil {
			t.Fatal(err)
		}
		wantErr(t, e.store.FinishEvent(ctx, third, billing.EventResult{}), billing.ErrLeaseLost)
		e.clock.Advance(1000 * time.Hour)
		none("dead")
		if must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_1"))) {
			t.Error("a dead event must still be recognized as a duplicate")
		}
		if got := rows[gormstore.InboxEvent](t, e, "id")[0]; got.State != "dead" || got.ErrorCode != "unknown_customer" {
			t.Errorf("event = %+v", got)
		}

		must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_2")))
		if err := e.store.FinishEvent(ctx, must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl)), billing.EventResult{}); err != nil {
			t.Fatal(err)
		}
		none("done")
	})
}

func TestClaimEvent_ExpiredLeaseCannotFinish(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		must[bool](t)(e.store.ReceiveEvent(ctx, event("evt_1")))
		lease := must[billing.EventLease](t)(e.store.ClaimEvent(ctx, worker, ttl))
		e.clock.Advance(ttl)
		wantErr(t, e.store.FinishEvent(ctx, lease, billing.EventResult{}), billing.ErrLeaseLost)
	})
}

func TestClaimEvent_ConcurrentWorkersShareTheWork(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		const events = 24
		for i := range events {
			must[bool](t)(e.store.ReceiveEvent(ctx, event(fmt.Sprintf("evt_%d", i))))
		}
		stores := []*gormstore.Store{e.store, e.newStore(t, e.namespace)}
		var mu sync.Mutex
		claims := map[string]int{}
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Go(func() {
				for misses := 0; misses < 50; {
					lease, err := stores[i%2].ClaimEvent(ctx, fmt.Sprintf("worker-%d", i), ttl)
					if errors.Is(err, billing.ErrNotFound) || errors.Is(err, billing.ErrUnavailable) {
						misses++
						continue
					}
					if err != nil {
						t.Errorf("ClaimEvent: %v", err)
						return
					}
					mu.Lock()
					claims[lease.Event.ID]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if len(claims) != events {
			t.Errorf("%d events claimed, want %d", len(claims), events)
		}
		for id, n := range claims {
			if n != 1 {
				t.Errorf("%s was claimed %d times", id, n)
			}
		}
	})
}
