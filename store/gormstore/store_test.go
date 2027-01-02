package gormstore_test

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

func TestNew_Refuses(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		_, err := gormstore.New(e.db, billing.Namespace{}, e.clock)
		wantErr(t, err, billing.ErrInvalidNamespace)
		_, err = gormstore.New(nil, e.namespace, e.clock)
		wantErr(t, err, billing.ErrInvalidRequest)
		_, err = gormstore.New(e.db, e.namespace, nil)
		wantErr(t, err, billing.ErrInvalidRequest)
		// In an open transaction a claim would not be visible to other workers.
		_ = e.db.Transaction(func(tx *gorm.DB) error {
			_, err := gormstore.New(tx, e.namespace, e.clock)
			wantErr(t, err, billing.ErrInvalidRequest)
			return nil
		})
	})
}

// A broken database must never look like a subject without a subscription.
func TestStore_DatabaseErrorsAreUnavailable(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		apply(t, e, paid(e))
		store, failAt := e.faultyStore(t)
		lease := claim(t, e, worker)
		operation := begin(t, e, checkout("click-1"))
		calls := map[string]func() error{
			"Access":          func() error { return second(store.Access(ctx, user)) },
			"ClaimSubject":    func() error { return second(store.ClaimSubject(ctx, user, worker, ttl)) },
			"ReleaseSubject":  func() error { return store.ReleaseSubject(ctx, lease, billing.SubjectResult{}) },
			"DueSubjects":     func() error { return second(store.DueSubjects(ctx, 1)) },
			"OpenCheckout":    func() error { return second(store.OpenCheckout(ctx, user)) },
			"Customer":        func() error { return second(store.Customer(ctx, user)) },
			"CustomerSubject": func() error { return second(store.CustomerSubject(ctx, "cus_1")) },
			"Operation":       func() error { return second(store.Operation(ctx, operation.ID)) },
			"ClaimOperation":  func() error { return second(store.ClaimOperation(ctx, operation.ID, worker, ttl)) },
			"DueOperations":   func() error { return second(store.DueOperations(ctx, 1)) },
			"ClaimEvent":      func() error { return second(store.ClaimEvent(ctx, worker, ttl)) },
			"OfferBindings":   func() error { return second(store.OfferBindings(ctx)) },
			"Activated":       func() error { return second(store.Activated(ctx, strings.Repeat("a", 64))) },
			"Sales":           func() error { return second(store.Sales(ctx)) },
			"SetSales":        func() error { return store.SetSales(ctx, true, "") },
			"RecordActivation": func() error {
				return store.RecordActivation(ctx, billing.ActivationCheck{Fingerprint: strings.Repeat("a", 64), CheckedAt: start})
			},
		}
		for name, call := range calls {
			failAt(1)
			err := call()
			if !errors.Is(err, billing.ErrUnavailable) || !errors.Is(err, errInjected) {
				t.Errorf("%s: error = %v, want ErrUnavailable and its cause", name, err)
			} else if strings.Contains(err.Error(), "secret") {
				t.Errorf("%s: the message repeats the database error: %v", name, err)
			}
		}

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err := e.store.Access(canceled, user)
		wantErr(t, err, billing.ErrUnavailable)
		wantErr(t, err, context.Canceled)

		closed := e.open()
		store, err = gormstore.New(closed, e.namespace, e.clock)
		if err != nil {
			t.Fatal(err)
		}
		closeDB(closed)
		access, err := store.Access(ctx, user)
		wantErr(t, err, billing.ErrUnavailable)
		if access != (billing.Access{}) {
			t.Errorf("Access = %+v with an error", access)
		}
	})
}

// GORM fills integer UpdatedAt columns with the system time in seconds unless told
// not to.
func TestStore_TakesTimesFromTheClock(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		apply(t, e, paid(e))
		id := begin(t, e, checkout("click-1")).ID
		e.clock.Advance(time.Second)
		if err := e.store.Apply(ctx, claim(t, e, worker), billing.Projection{
			Access: paid(e), Subscriptions: []billing.Subscription{subscription("sub_1")},
		}); err != nil {
			t.Fatal(err)
		}
		must[billing.Operation](t)(save(t, e, id, billing.OperationUpdate{State: billing.OperationPending}))
		now := e.clock.Now()
		subject, operation := rows[gormstore.Subject](t, e, "id")[0], rows[gormstore.Operation](t, e, "id")[0]
		access, sub := rows[gormstore.Access](t, e, "subject_id")[0], rows[gormstore.Subscription](t, e, "id")[0]
		for name, got := range map[string][2]time.Time{
			"subject created":      {subject.CreatedAt.Time(), start},
			"operation created":    {operation.CreatedAt.Time(), start},
			"operation updated":    {operation.UpdatedAt.Time(), now},
			"access updated":       {access.UpdatedAt.Time(), now},
			"subscription created": {sub.CreatedAt.Time(), now},
			"subscription updated": {sub.UpdatedAt.Time(), now},
		} {
			if !got[0].Equal(got[1]) {
				t.Errorf("%s = %v, want %v", name, got[0], got[1])
			}
		}
	})
}

// The database enforces these even against code that bypasses the store.
func TestSchema_Constraints(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		ns := gormstore.ASCII(e.namespace.String())
		elsewhere := ns + "x"
		insert := func(row any) error { return e.db.Create(row).Error }
		id := func(s string) gormstore.ASCII { return gormstore.ASCII(e.namespace.App[:20] + s) }
		for _, row := range []any{
			&gormstore.Subject{ID: id("s1"), Namespace: ns, Kind: "user", ExternalID: "1"},
			&gormstore.Subject{ID: id("s2"), Namespace: ns, Kind: "user", ExternalID: "2"},
			&gormstore.Customer{SubjectID: id("s1"), Namespace: ns, CustomerID: "cus_1"},
			&gormstore.Offer{ID: id("o1"), Namespace: ns, OfferKey: "pro", PriceID: "price_1"},
			&gormstore.Subscription{ID: id("b1"), Namespace: ns, SubjectID: id("s1"), SubscriptionID: "sub_1"},
			&gormstore.Operation{ID: id("p1"), Namespace: ns, SubjectID: id("s1"), Kind: "checkout", RequestKey: "k"},
			&gormstore.InboxEvent{ID: id("e1"), Namespace: ns, EventID: "evt_1"},
			&gormstore.Access{SubjectID: id("s1"), Namespace: ns},
		} {
			if err := insert(row); err != nil {
				t.Fatalf("%T: %v", row, err)
			}
		}
		for name, row := range map[string]any{
			"same subject":                   &gormstore.Subject{ID: id("x"), Namespace: ns, Kind: "user", ExternalID: "1"},
			"second customer of a subject":   &gormstore.Customer{SubjectID: id("s1"), Namespace: ns, CustomerID: "cus_2"},
			"customer of two subjects":       &gormstore.Customer{SubjectID: id("s2"), Namespace: ns, CustomerID: "cus_1"},
			"same offer":                     &gormstore.Offer{ID: id("x"), Namespace: ns, OfferKey: "pro", PriceID: "price_2"},
			"price of two offers":            &gormstore.Offer{ID: id("x"), Namespace: ns, OfferKey: "team", PriceID: "price_1"},
			"same subscription":              &gormstore.Subscription{ID: id("x"), Namespace: ns, SubjectID: id("s2"), SubscriptionID: "sub_1"},
			"same request key":               &gormstore.Operation{ID: id("x"), Namespace: ns, SubjectID: id("s1"), Kind: "checkout", RequestKey: "k"},
			"same event":                     &gormstore.InboxEvent{ID: id("x"), Namespace: ns, EventID: "evt_1"},
			"second access of a subject":     &gormstore.Access{SubjectID: id("s1"), Namespace: ns},
			"access of no subject":           &gormstore.Access{SubjectID: id("s9"), Namespace: ns},
			"access across namespaces":       &gormstore.Access{SubjectID: id("s2"), Namespace: elsewhere},
			"customer across namespaces":     &gormstore.Customer{SubjectID: id("s2"), Namespace: elsewhere, CustomerID: "cus_9"},
			"subscription across namespaces": &gormstore.Subscription{ID: id("x"), Namespace: elsewhere, SubjectID: id("s2"), SubscriptionID: "sub_9"},
			"operation across namespaces":    &gormstore.Operation{ID: id("x"), Namespace: elsewhere, SubjectID: id("s2"), Kind: "checkout", RequestKey: "k9"},
			"audit across namespaces":        &gormstore.AuditEntry{ID: id("x"), Namespace: elsewhere, SubjectID: id("s2")},
		} {
			if insert(row) == nil {
				t.Errorf("%s: the database accepted it", name)
			}
		}
		if e.db.Delete(&gormstore.Subject{ID: id("s1")}).Error == nil {
			t.Error("a subject with billing history was deleted")
		}
	})
}

// SQLite accepts NULL in a primary key unless it is told otherwise.
func TestSchema_HasNoNullableColumn(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		for _, model := range gormstore.Models() {
			columns, err := e.db.Migrator().ColumnTypes(model)
			if err != nil || len(columns) == 0 {
				t.Fatalf("%T: %d columns, %v", model, len(columns), err)
			}
			for _, column := range columns {
				if nullable, ok := column.Nullable(); nullable || !ok {
					t.Errorf("%T.%s may be NULL", model, column.Name())
				}
			}
		}
	})
}

func TestMigrations_LeaveApplicationTablesAlone(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		if e.dialect == "sqlite" {
			return // a new file; the other databases had a table before the migration
		}
		var ids []int
		if err := e.db.Raw("SELECT id FROM projects").Scan(&ids).Error; err != nil || !reflect.DeepEqual(ids, []int{42}) {
			t.Errorf("projects = %v, %v, want 42", ids, err)
		}
	})
}

func bindings(t testing.TB, e env, change func(*billing.Offer), priceID string) *billing.Bindings {
	t.Helper()
	offer := billing.Offer{
		Key: "pro-monthly-usd-v1", Plan: "pro", AmountMinor: 1900, Currency: "USD",
		Interval: billing.IntervalMonth, PriceRef: "BILLING_PRICE_PRO",
	}
	change(&offer)
	catalog, err := billing.NewCatalog(billing.CatalogSpec{
		Version: billing.CatalogVersion, DefaultPlan: "free",
		Plans:  []billing.Plan{{Key: "free", Label: "Free"}, {Key: offer.Plan, Label: "Paid", Archived: offer.Archived}},
		Offers: []billing.Offer{offer},
	})
	if err != nil {
		t.Fatal(err)
	}
	return must[*billing.Bindings](t)(billing.NewBindings(e.namespace, catalog, []billing.OfferBinding{{Offer: offer.Key, PriceID: priceID}}))
}

func TestSaveOffers(t *testing.T) {
	same := func(*billing.Offer) {}
	forEachDatabase(t, func(t *testing.T, e env) {
		var wg sync.WaitGroup
		for _, store := range []*gormstore.Store{e.store, e.newStore(t, e.namespace), e.store, e.store} {
			wg.Go(func() { // several processes start at once
				if err := store.SaveOffers(ctx, bindings(t, e, same, "price_1")); err != nil {
					t.Errorf("SaveOffers: %v", err)
				}
			})
		}
		wg.Wait()

		for name, change := range map[string]func(*billing.Offer){
			"amount":   func(o *billing.Offer) { o.AmountMinor = 2900 },
			"currency": func(o *billing.Offer) { o.Currency = "EUR" },
			"interval": func(o *billing.Offer) { o.Interval = billing.IntervalYear },
			"plan":     func(o *billing.Offer) { o.Plan = "team" },
		} {
			if err := e.store.SaveOffers(ctx, bindings(t, e, change, "price_1")); !errors.Is(err, billing.ErrConflict) {
				t.Errorf("changed %s: error = %v, want ErrConflict", name, err)
			}
		}
		wantErr(t, e.store.SaveOffers(ctx, bindings(t, e, same, "price_2")), billing.ErrConflict)
		renamed := func(o *billing.Offer) { o.Key = "pro-monthly-usd-v2" }
		wantErr(t, e.store.SaveOffers(ctx, bindings(t, e, renamed, "price_1")), billing.ErrConflict)

		archived := func(o *billing.Offer) { o.Archived = true }
		if err := e.store.SaveOffers(ctx, bindings(t, e, archived, "price_1")); err != nil {
			t.Errorf("archiving: %v", err)
		}
		if err := e.store.SaveOffers(ctx, bindings(t, e, renamed, "price_2")); err != nil {
			t.Errorf("a new offer: %v", err)
		}
		want := []billing.OfferBinding{{Offer: "pro-monthly-usd-v1", PriceID: "price_1"}, {Offer: "pro-monthly-usd-v2", PriceID: "price_2"}}
		if got := must[[]billing.OfferBinding](t)(e.store.OfferBindings(ctx)); !reflect.DeepEqual(got, want) {
			t.Errorf("OfferBindings = %v, want %v", got, want)
		}
		if got := rows[gormstore.Offer](t, e, "offer_key"); !got[0].Archived || got[1].Archived {
			t.Errorf("offers = %+v", got)
		}

		foreign := e.namespace
		foreign.Account = "acct_2"
		wantErr(t, e.newStore(t, foreign).SaveOffers(ctx, bindings(t, e, same, "price_1")), billing.ErrNamespaceMismatch)
		wantErr(t, e.store.SaveOffers(ctx, nil), billing.ErrInvalidBindings)
	})
}

// Applications choose their own driver, and Gombit stays optional.
func TestMigrations_KeepEarlierState(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		var subjects []gormstore.Subject
		if err := e.db.Where("namespace = ?", "old").Find(&subjects).Error; err != nil {
			t.Fatal(err)
		}
		if len(subjects) != 1 || subjects[0].ExternalID != "42" || subjects[0].LeaseEpoch != 7 {
			t.Errorf("subjects from before the upgrade = %+v", subjects)
		}
	})
}

func TestStoreImportsNoDriver(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, path := range strings.Fields(string(out)) {
		for _, banned := range []string{"gorm.io/driver", "gombit-dev/gombit/", "stripe", "gin-gonic", "huma", "atlas"} {
			if strings.Contains(path, banned) {
				t.Errorf("imports %s", path)
			}
		}
	}
}

// GORM reads a negative limit as no limit at all.
func TestDue_RefusesLimitBelowOne(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		for _, limit := range []int{0, -1} {
			_, err := e.store.DueSubjects(ctx, limit)
			wantErr(t, err, billing.ErrInvalidRequest)
			_, err = e.store.DueOperations(ctx, limit)
			wantErr(t, err, billing.ErrInvalidRequest)
		}
	})
}
