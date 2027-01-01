package gormstore_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

func checkout(key string) billing.Intent {
	return billing.Intent{
		Subject: user, Kind: billing.OperationCheckout, RequestKey: key, Offer: "pro-monthly-usd-v1", PriceID: "price_1",
	}
}

func customer(subject billing.SubjectRef) billing.Intent {
	return billing.Intent{Subject: subject, Kind: billing.OperationCustomer, RequestKey: "customer"}
}

func begin(t testing.TB, e env, intent billing.Intent) billing.Operation {
	t.Helper()
	return must[billing.Operation](t)(e.store.BeginOperation(ctx, intent))
}

// save claims the operation and stores update.
func save(t testing.TB, e env, id billing.OperationID, update billing.OperationUpdate) (billing.Operation, error) {
	t.Helper()
	lease := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
	return e.store.SaveOperation(ctx, lease, update)
}

func TestBeginOperation_RepeatedKey(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		first := begin(t, e, checkout("click-1"))
		want := billing.Operation{
			Intent: checkout("click-1"), ID: first.ID, State: billing.OperationPending,
			DueAt: start.Add(billing.OperationGrace), CreatedAt: start,
		}
		if first != want || first.ID.Validate() != nil {
			t.Errorf("operation = %+v\nwant       %+v", first, want)
		}
		e.clock.Advance(time.Second)
		if again := begin(t, e, checkout("click-1")); again != first {
			t.Errorf("repeated = %+v\nwant       %+v", again, first)
		}
		if stored := must[billing.Operation](t)(e.store.Operation(ctx, first.ID)); stored != first {
			t.Errorf("stored = %+v\nwant     %+v", stored, first)
		}
		changed := checkout("click-1")
		changed.Offer = "pro-annual-usd-v1"
		_, err := e.store.BeginOperation(ctx, changed)
		wantErr(t, err, billing.ErrConflict)

		// The same key of another subject is another action.
		stranger := checkout("click-1")
		stranger.Subject.ID = "43"
		if got := begin(t, e, stranger); got.ID == first.ID {
			t.Error("two subjects share an operation")
		}
		_, err = e.store.Operation(ctx, "missing")
		wantErr(t, err, billing.ErrNotFound)
	})
}

func TestBeginOperation_RefusesInvalidIntents(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		for name, change := range map[string]func(*billing.Intent){
			"kind":              func(i *billing.Intent) { i.Kind = "refund" },
			"no key":            func(i *billing.Intent) { i.RequestKey = "" },
			"key with spaces":   func(i *billing.Intent) { i.RequestKey = "a b" },
			"no offer":          func(i *billing.Intent) { i.Offer = "" },
			"no price":          func(i *billing.Intent) { i.PriceID = "" },
			"offer on customer": func(i *billing.Intent) { i.Kind = billing.OperationCustomer },
		} {
			intent := checkout("click-1")
			change(&intent)
			if _, err := e.store.BeginOperation(ctx, intent); !errors.Is(err, billing.ErrInvalidRequest) {
				t.Errorf("%s: error = %v, want ErrInvalidRequest", name, err)
			}
		}
	})
}

func TestBeginOperation_OneOpenCheckout(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		first := begin(t, e, checkout("click-1"))
		for _, update := range []billing.OperationUpdate{
			{State: billing.OperationPending, ErrorCode: "timeout"},
			{State: billing.OperationOpen, CheckoutID: "cs_1"},
			{State: billing.OperationOpen},
			{State: billing.OperationExpired},
		} {
			open, err := e.store.BeginOperation(ctx, checkout("click-2"))
			wantErr(t, err, billing.ErrCheckoutOpen)
			if open.ID != first.ID {
				t.Errorf("open operation = %+v, want %s", open, first.ID)
			}
			must[billing.Operation](t)(save(t, e, first.ID, update))
		}

		second := begin(t, e, checkout("click-2"))
		if second.ID == first.ID {
			t.Fatal("an expired checkout was reused for another action")
		}
		// Repeating the finished action neither opens a checkout nor frees the slot.
		if again := begin(t, e, checkout("click-1")); again.ID != first.ID || again.State != billing.OperationExpired {
			t.Errorf("repeated = %+v, want the expired operation", again)
		}
		must[billing.Operation](t)(save(t, e, second.ID, billing.OperationUpdate{State: billing.OperationQuarantined}))
		_, err := e.store.BeginOperation(ctx, checkout("click-3"))
		wantErr(t, err, billing.ErrCheckoutOpen)
		// A customer operation does not need the slot.
		begin(t, e, customer(user))
	})
}

func TestBeginOperation_ConcurrentClicks(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		stores := []*gormstore.Store{e.store, e.newStore(t, e.namespace)}
		for name, key := range map[string]func(i int) string{
			"same key":       func(int) string { return "click" },
			"different keys": func(i int) string { return fmt.Sprintf("click-%d", i) },
		} {
			subject := billing.SubjectRef{Kind: "user", ID: fmt.Sprintf("%d", len(name))}
			var mu sync.Mutex
			ids := map[billing.OperationID]int{}
			var wg sync.WaitGroup
			for i := range 12 {
				intent := checkout(key(i))
				intent.Subject = subject
				wg.Go(func() {
					operation, err := stores[i%2].BeginOperation(ctx, intent)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil || errors.Is(err, billing.ErrCheckoutOpen):
						ids[operation.ID]++
					case !errors.Is(err, billing.ErrUnavailable):
						t.Errorf("%s: %v", name, err)
					}
				})
			}
			wg.Wait()
			if len(ids) != 1 || ids[""] != 0 {
				t.Errorf("%s: operations = %v, want one", name, ids)
			}
		}
		if got := rows[gormstore.Operation](t, e, "id"); len(got) != 2 {
			t.Errorf("%d operations stored, want one per subject", len(got))
		}
	})
}

func TestClaimOperation(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		id := begin(t, e, checkout("click-1")).ID
		e.clock.Advance(time.Second)
		stale := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		if stale.Operation.Attempts != 1 || !stale.Operation.FirstAttemptAt.Equal(start.Add(time.Second)) {
			t.Errorf("operation = %+v, want the first attempt recorded", stale.Operation)
		}
		_, err := e.store.ClaimOperation(ctx, id, other, ttl)
		wantErr(t, err, billing.ErrLeaseHeld)

		e.clock.Advance(ttl) // the worker crashed during the call
		wantErr(t, second(e.store.SaveOperation(ctx, stale, billing.OperationUpdate{State: billing.OperationFailed})), billing.ErrLeaseLost)
		current := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, other, ttl))
		if current.Operation.Attempts != 2 || !current.Operation.FirstAttemptAt.Equal(start.Add(time.Second)) {
			t.Errorf("operation = %+v, want the first attempt's time kept", current.Operation)
		}
		before := snapshot(t, e)
		wantErr(t, second(e.store.SaveOperation(ctx, stale, billing.OperationUpdate{State: billing.OperationFailed})), billing.ErrLeaseLost)
		if after := snapshot(t, e); after != before {
			t.Errorf("a stale worker changed something:\n%s\nbefore:\n%s", after, before)
		}
		saved := must[billing.Operation](t)(e.store.SaveOperation(ctx, current, billing.OperationUpdate{State: billing.OperationOpen, CheckoutID: "cs_1"}))
		if stored := must[billing.Operation](t)(e.store.Operation(ctx, id)); stored != saved || stored.CheckoutID != "cs_1" {
			t.Errorf("stored = %+v\nreturned %+v", stored, saved)
		}
		wantErr(t, second(e.store.SaveOperation(ctx, current, billing.OperationUpdate{State: billing.OperationExpired})), billing.ErrLeaseLost)
		_, err = e.store.ClaimOperation(ctx, "missing", worker, ttl)
		wantErr(t, err, billing.ErrNotFound)
	})
}

// Time moves between two readings of a real clock.
type tickingClock struct{ *billingtest.Clock }

func (c tickingClock) Now() time.Time {
	c.Advance(time.Microsecond)
	return c.Clock.Now()
}

func TestSaveOperation_Unsent(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store := must[*gormstore.Store](t)(gormstore.New(e.open(), e.namespace, tickingClock{e.clock}))
		id := begin(t, e, checkout("click-1")).ID
		attempt := func(first bool, update billing.OperationUpdate) time.Time {
			t.Helper()
			lease := must[billing.OperationLease](t)(store.ClaimOperation(ctx, id, worker, ttl))
			if lease.First != first {
				t.Errorf("attempt %d: First = %t, want %t", lease.Operation.Attempts, lease.First, first)
			}
			must[billing.Operation](t)(store.SaveOperation(ctx, lease, update))
			return must[billing.Operation](t)(store.Operation(ctx, id)).FirstAttemptAt
		}
		pending := billing.OperationUpdate{State: billing.OperationPending}
		unsent := billing.OperationUpdate{State: billing.OperationPending, Unsent: true}
		for range 2 {
			if at := attempt(true, unsent); !at.IsZero() {
				t.Errorf("FirstAttemptAt = %v, but nothing was sent", at)
			}
		}
		sent := attempt(true, pending)
		if sent.IsZero() {
			t.Error("FirstAttemptAt is not set")
		}
		if at := attempt(false, unsent); !at.Equal(sent) {
			t.Errorf("FirstAttemptAt = %v, want the time of the request that was sent, %v", at, sent)
		}
		// A crash leaves no result, so the request may have been sent.
		id = begin(t, e, customer(user)).ID
		must[billing.OperationLease](t)(store.ClaimOperation(ctx, id, worker, ttl))
		e.clock.Advance(ttl)
		attempt(false, unsent)
		lease := must[billing.OperationLease](t)(store.ClaimOperation(ctx, id, worker, ttl))
		wantErr(t, second(store.SaveOperation(ctx, lease, billing.OperationUpdate{State: billing.OperationSucceeded, CustomerID: "cus_1", Unsent: true})),
			billing.ErrInvalidRequest)
	})
}

func second[T any](_ T, err error) error { return err }

func TestSaveOperation_Transitions(t *testing.T) {
	const (
		pending, open, quarantined = billing.OperationPending, billing.OperationOpen, billing.OperationQuarantined
		succeeded, expired, failed = billing.OperationSucceeded, billing.OperationExpired, billing.OperationFailed
	)
	type update = billing.OperationUpdate
	tests := []struct {
		name  string
		kind  billing.OperationKind
		first *update // applied before, if set
		next  update
		want  error
	}{
		{"checkout opens", "checkout", nil, update{State: open, CheckoutID: "cs_1"}, nil},
		{"checkout opens without an ID", "checkout", nil, update{State: open}, billing.ErrInvalidRequest},
		{"recovered checkout was already paid", "checkout", nil, update{State: succeeded, CheckoutID: "cs_1"}, nil},
		{"succeeds without an ID", "checkout", nil, update{State: succeeded}, billing.ErrInvalidRequest},
		{"expires without an ID", "checkout", nil, update{State: expired}, billing.ErrInvalidRequest},
		{"fails", "checkout", nil, update{State: failed, ErrorCode: "rejected"}, nil},
		{"open checkout syncs the subject", "checkout", nil, update{State: open, CheckoutID: "cs_1", SyncSubject: true}, billing.ErrInvalidRequest},
		{"customer syncs the subject", "customer", nil, update{State: succeeded, CustomerID: "cus_1", SyncSubject: true}, billing.ErrInvalidRequest},
		{"open checkout expires", "checkout", &update{State: open, CheckoutID: "cs_1"}, update{State: expired}, nil},
		{"open checkout gets another ID", "checkout", &update{State: open, CheckoutID: "cs_1"}, update{State: open, CheckoutID: "cs_2"}, billing.ErrConflict},
		{"open checkout goes back", "checkout", &update{State: open, CheckoutID: "cs_1"}, update{State: pending}, billing.ErrConflict},
		{"customer succeeds", "customer", nil, update{State: succeeded, CustomerID: "cus_1"}, nil},
		{"customer succeeds without an ID", "customer", nil, update{State: succeeded}, billing.ErrInvalidRequest},
		{"customer opens", "customer", nil, update{State: open, CheckoutID: "cs_1"}, billing.ErrInvalidRequest},
		{"quarantined", "customer", nil, update{State: quarantined, ErrorCode: "ambiguous"}, nil},
		{"unknown state", "checkout", nil, update{State: "paid"}, billing.ErrInvalidRequest},
		{"provider message as code", "checkout", nil, update{State: failed, ErrorCode: "No such price: 'x'"}, billing.ErrInvalidRequest},
		{"malformed ID", "checkout", nil, update{State: open, CheckoutID: "cs 1"}, billing.ErrInvalidRequest},
	}
	forEachDatabase(t, func(t *testing.T, e env) {
		for i, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				intent := checkout("click-1")
				if tt.kind == "customer" {
					intent = customer(user)
				}
				intent.Subject.ID = fmt.Sprint(i)
				if tt.next.CustomerID != "" {
					tt.next.CustomerID = fmt.Sprintf("cus_%d", i)
				}
				id := begin(t, e, intent).ID
				if tt.first != nil {
					must[billing.Operation](t)(save(t, e, id, *tt.first))
				}
				got, err := save(t, e, id, tt.next)
				if !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				if err != nil {
					return
				}
				if got.State != tt.next.State {
					t.Errorf("state = %s, want %s", got.State, tt.next.State)
				}
				if got.State.Final() || got.State == quarantined {
					if !got.DueAt.IsZero() {
						t.Errorf("DueAt = %v, want none", got.DueAt)
					}
					_, err := e.store.ClaimOperation(ctx, id, worker, ttl)
					wantErr(t, err, billing.ErrConflict)
				}
			})
		}
	})
}

func TestSaveOperation_LinksTheCustomer(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		_, err := e.store.Customer(ctx, user)
		wantErr(t, err, billing.ErrNotFound)
		_, err = e.store.CustomerSubject(ctx, "cus_a")
		wantErr(t, err, billing.ErrNotFound)

		succeed := func(subject billing.SubjectRef, customerID string) error {
			id := begin(t, e, customer(subject)).ID
			_, err := save(t, e, id, billing.OperationUpdate{State: billing.OperationSucceeded, CustomerID: customerID})
			return err
		}
		if err := succeed(user, "cus_a"); err != nil {
			t.Fatal(err)
		}
		if got := must[string](t)(e.store.Customer(ctx, user)); got != "cus_a" {
			t.Errorf("Customer = %q", got)
		}
		if got := must[billing.SubjectRef](t)(e.store.CustomerSubject(ctx, "cus_a")); got != user {
			t.Errorf("CustomerSubject = %v", got)
		}

		// A customer never moves to another subject, and the operation stays open.
		thief := billing.SubjectRef{Kind: "user", ID: "43"}
		wantErr(t, succeed(thief, "cus_a"), billing.ErrConflict)
		_, err = e.store.Customer(ctx, thief)
		wantErr(t, err, billing.ErrNotFound)
		if got := begin(t, e, customer(thief)); got.State != billing.OperationPending {
			t.Errorf("operation = %+v, want it pending", got)
		}
		// Stripe IDs are case-sensitive, so this is a different customer.
		if err := succeed(billing.SubjectRef{Kind: "user", ID: "44"}, "cus_A"); err != nil {
			t.Errorf("cus_A: %v", err)
		}
		// A subject never gets a second customer.
		another := customer(user)
		another.RequestKey = "customer-2"
		id := begin(t, e, another).ID
		_, err = save(t, e, id, billing.OperationUpdate{State: billing.OperationSucceeded, CustomerID: "cus_b"})
		wantErr(t, err, billing.ErrConflict)
	})
}

func TestDueOperations(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		due := func(want int, when string) {
			t.Helper()
			if got := must[[]billing.OperationID](t)(e.store.DueOperations(ctx, 10)); len(got) != want {
				t.Errorf("%s: DueOperations = %v, want %d", when, got, want)
			}
		}
		id := begin(t, e, checkout("click-1")).ID
		due(0, "just created")
		e.clock.Advance(billing.OperationGrace)
		due(1, "abandoned before the first attempt")
		must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		due(0, "claimed")
		e.clock.Advance(ttl)
		due(1, "worker crashed")
		lease := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		must[billing.Operation](t)(e.store.SaveOperation(ctx, lease, billing.OperationUpdate{
			State: billing.OperationOpen, CheckoutID: "cs_1", DueAt: e.clock.Now().Add(time.Hour),
		}))
		due(0, "open and not due")
		e.clock.Advance(time.Hour)
		due(1, "open and due")
		must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationExpired, DueAt: start}))
		due(0, "finished")
	})
}

func TestOperations_AreAtomic(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		claim(t, e, worker) // creates the subject, which is not part of the transaction
		store, failAt := e.faultyStore(t)
		// untilSuccess fails one statement after the other and checks what is left.
		untilSuccess := func(name string, minimum int, call func() error) {
			t.Helper()
			before := snapshot(t, e)
			for n := 1; n < 50; n++ {
				failAt(n)
				err := call()
				if err == nil {
					if n <= minimum {
						t.Errorf("%s: only %d statements were failed", name, n-1)
					}
					return
				}
				wantErr(t, err, billing.ErrUnavailable)
				if after := snapshot(t, e); after != before {
					t.Fatalf("%s: failing statement %d left changes:\n%s\nbefore:\n%s", name, n, after, before)
				}
			}
			t.Fatalf("%s never succeeded", name)
		}

		var id billing.OperationID
		untilSuccess("BeginOperation", 3, func() error {
			operation, err := store.BeginOperation(ctx, checkout("click-1"))
			id = operation.ID
			return err
		})
		lease := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		untilSuccess("SaveOperation(expired)", 2, func() error {
			_, err := store.SaveOperation(ctx, lease, billing.OperationUpdate{State: billing.OperationExpired, CheckoutID: "cs_1"})
			return err
		})
		id = begin(t, e, customer(user)).ID
		lease = must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		untilSuccess("SaveOperation(customer)", 2, func() error {
			_, err := store.SaveOperation(ctx, lease, billing.OperationUpdate{State: billing.OperationSucceeded, CustomerID: "cus_1"})
			return err
		})
	})
}

func TestSaveOperation_LeaseEndsDuringTheTransaction(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		store, waitAt := e.slowStore(t)
		id := begin(t, e, checkout("click-1")).ID
		// Two statements look the operation up, two store the result.
		for n := 1; n <= 4; n++ {
			lease := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
			before := snapshot(t, e)
			waitAt(n, ttl)
			_, err := store.SaveOperation(ctx, lease, billing.OperationUpdate{State: billing.OperationExpired, CheckoutID: "cs_1"})
			if !errors.Is(err, billing.ErrLeaseLost) {
				t.Fatalf("lease ended at statement %d: error = %v, want ErrLeaseLost", n, err)
			}
			if after := snapshot(t, e); after != before {
				t.Fatalf("lease ended at statement %d, but something was stored:\n%s", n, after)
			}
		}
	})
}

// A finished checkout frees its own slot and no other.
func TestSaveOperation_LeavesAnotherCheckoutOpen(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		id := begin(t, e, checkout("click-1")).ID
		if err := e.db.Model(&gormstore.Subject{}).Where("checkout_operation = ?", string(id)).
			Update("checkout_operation", "another").Error; err != nil {
			t.Fatal(err)
		}
		must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationFailed}))
		if got := rows[gormstore.Subject](t, e, "id")[0].CheckoutOperation; got != "another" {
			t.Errorf("slot = %q, want it untouched", got)
		}
	})
}

// The same request can arrive twice at once, and one wins after the other looked.
func TestBeginOperation_SameRequestWinsElsewhere(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		for _, intent := range []billing.Intent{checkout("click-1"), customer(user)} {
			var winner billing.Operation
			store := e.watchedStore(t, func(tx *gorm.DB) {
				// The transaction has begun but holds no lock before its first statement.
				if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); ok && winner.ID == "" {
					winner = begin(t, e, intent)
				}
			})
			claim(t, e, worker) // the subject exists, so only the operation is contested
			e.clock.Advance(ttl)
			got := must[billing.Operation](t)(store.BeginOperation(ctx, intent))
			if winner.ID == "" {
				t.Fatalf("%s: the rival never acted", intent.Kind)
			}
			if got != winner {
				t.Errorf("%s: got %+v, want the winner %+v", intent.Kind, got, winner)
			}
		}
	})
}

func TestSaveOperation_StaleWorker(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		id := begin(t, e, checkout("click-1")).ID
		stale := must[billing.OperationLease](t)(e.store.ClaimOperation(ctx, id, worker, ttl))
		e.clock.Advance(ttl)
		done := must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationSucceeded, CheckoutID: "cs_2"}))
		_, err := e.store.SaveOperation(ctx, stale, billing.OperationUpdate{State: billing.OperationFailed})
		wantErr(t, err, billing.ErrLeaseLost)
		if got := must[billing.Operation](t)(e.store.Operation(ctx, id)); got != done {
			t.Errorf("operation = %+v, want %+v", got, done)
		}
	})
}
