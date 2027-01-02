package gormstore_test

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// These tests follow docs/operations.md, on real databases.

// backup copies the test's rows, and returns a function that puts the database back to
// this state, as restoring a dump does.
func (s *shop) backup(t testing.TB) (restore func()) {
	t.Helper()
	tables := []any{
		rows[gormstore.Subject](t, s.env, "id"), rows[gormstore.Customer](t, s.env, "subject_id"), rows[gormstore.Offer](t, s.env, "id"),
		rows[gormstore.Subscription](t, s.env, "id"), rows[gormstore.Access](t, s.env, "subject_id"),
		rows[gormstore.Operation](t, s.env, "id"), rows[gormstore.InboxEvent](t, s.env, "id"),
		rows[gormstore.AuditEntry](t, s.env, "id"), rows[gormstore.Activation](t, s.env, "id"),
		rows[gormstore.SalesChange](t, s.env, "id"),
	}
	want := snapshot(t, s.env)
	return func() {
		t.Helper()
		models := gormstore.Models()
		for i := len(models) - 1; i >= 0; i-- { // children first
			if err := s.db.Where("namespace = ?", s.namespace.String()).Delete(models[i]).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, table := range tables {
			if err := s.db.Create(table).Error; err != nil && !errors.Is(err, gorm.ErrEmptySlice) {
				t.Fatal(err)
			}
		}
		if got := snapshot(t, s.env); got != want {
			t.Fatalf("restored\n%s\nwant\n%s", got, want)
		}
	}
}

// settle does all the work that is due, as Run does.
func (s *shop) settle(t testing.TB) {
	t.Helper()
	for range 5 {
		if _, err := s.ProcessEvents(ctx, 100); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReconcileDue(ctx, 100); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecoverOperations(ctx, 100); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *shop) checkoutsOf(customerID string) []billing.Checkout {
	return slices.DeleteFunc(s.provider.Checkouts(), func(c billing.Checkout) bool { return c.CustomerID != customerID })
}

func (s *shop) planOf(t testing.TB, id string) billing.PlanKey {
	t.Helper()
	return must[billing.Entitlements](t)(s.Entitlements(ctx, billing.SubjectRef{Kind: "user", ID: id})).Plan
}

func TestRunbook_RestoreABackup(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		ref := func(id string) billing.SubjectRef { return billing.SubjectRef{Kind: "user", ID: id} }
		subscribe := func(customerID, id string, status billing.SubscriptionStatus) {
			subscription := subscribed(status, customerID)
			subscription.ID = id
			s.provider.SetSubscriptions(customerID, subscription)
		}
		pay := func(customerID string, id string) {
			for _, checkout := range s.provider.Checkouts() {
				if checkout.CustomerID == customerID && checkout.Status == billing.CheckoutOpen {
					s.provider.SetCheckout(checkout.ID, billing.CheckoutComplete, id)
				}
			}
			subscribe(customerID, id, billing.StatusActive)
		}

		// When the backup is made, one customer is subscribed, and another was once.
		leaving, returning := s.customerOf(t, ref("leaving")), s.customerOf(t, ref("returning"))
		pay(leaving, "sub_leaving")
		pay(returning, "sub_old")
		s.clock.Advance(2 * time.Minute)
		s.settle(t)
		subscribe(returning, "sub_old", billing.StatusCanceled)
		if err := s.Reconcile(ctx, ref("returning"), ""); err != nil {
			t.Fatal(err)
		}
		waiting := s.customerOf(t, ref("waiting"))
		s.provider.SetCheckout(s.checkoutsOf(waiting)[0].ID, billing.CheckoutExpired, "")
		s.clock.Advance(2 * time.Minute)
		s.settle(t)
		restore := s.backup(t)

		// What the backup does not know: one leaves, one comes back, and one is new.
		s.clock.Advance(time.Hour)
		subscribe(leaving, "sub_leaving", billing.StatusCanceled)
		must[billing.CheckoutSession](t)(s.Checkout(ctx, billing.Purchase{Subject: ref("returning"), Offer: monthly, RequestKey: "click-2"}))
		pay(returning, "sub_again")
		// Another known customer has a payment page open, which the backup does not know either.
		must[billing.CheckoutSession](t)(s.Checkout(ctx, billing.Purchase{Subject: ref("waiting"), Offer: monthly, RequestKey: "click-2"}))
		added := s.customerOf(t, ref("new"))
		pay(added, "sub_new")
		s.clock.Advance(2 * time.Minute)
		s.settle(t)
		for id, want := range map[string]billing.PlanKey{"leaving": "pro", "returning": "pro", "new": "pro"} {
			if got := s.planOf(t, id); got != want { // nobody has told Billing that one left
				t.Fatalf("before the restore %s has %s, want %s", id, got, want)
			}
		}

		restore()
		s.clock.Advance(time.Second)
		if err := s.CheckActivation(ctx); err != nil {
			t.Fatalf("a restored database should still be activated, which is the danger: %v", err)
		}
		if err := s.SuspendSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		// The new customer is unknown now. Selling would make a second subscription.
		for _, id := range []string{"new", "returning"} {
			_, err := s.Checkout(ctx, billing.Purchase{Subject: ref(id), Offer: monthly, RequestKey: "click-3"})
			wantErr(t, err, billing.ErrSalesSuspended)
		}
		if n := must[int](t)(s.ReconcileAll(ctx)); n != 3 {
			t.Errorf("ReconcileAll = %d, want all linked customers", n)
		}
		s.settle(t)
		for id, want := range map[string]billing.PlanKey{"leaving": "free", "returning": "pro", "new": "free"} {
			if got := s.planOf(t, id); got != want {
				t.Errorf("after reconciling %s has %s, want %s", id, got, want)
			}
		}
		if len(s.provider.Customers()) != 4 {
			t.Errorf("customers = %+v", s.provider.Customers())
		}

		// The operator expires the pages that are still open, cancels the new customer's
		// subscription, and sells again.
		for _, customerID := range []string{leaving, returning, waiting, added} {
			for _, checkout := range s.checkoutsOf(customerID) {
				if checkout.Status == billing.CheckoutOpen {
					s.provider.SetCheckout(checkout.ID, billing.CheckoutExpired, "")
				}
			}
		}
		subscribe(added, "sub_new", billing.StatusCanceled)
		s.clock.Advance(time.Second)
		if err := s.ResumeSales(ctx, operator); err != nil {
			t.Fatal(err)
		}
		_, err := s.Checkout(ctx, billing.Purchase{Subject: ref("returning"), Offer: monthly, RequestKey: "click-3"})
		wantErr(t, err, billing.ErrAlreadySubscribed)
		must[billing.CheckoutSession](t)(s.Checkout(ctx, billing.Purchase{Subject: ref("new"), Offer: monthly, RequestKey: "click-3"}))
		must[billing.CheckoutSession](t)(s.Checkout(ctx, billing.Purchase{Subject: ref("waiting"), Offer: monthly, RequestKey: "click-3"}))
		open := 0
		for _, checkout := range s.checkoutsOf(waiting) {
			if checkout.Status == billing.CheckoutOpen {
				open++
			}
		}
		if open != 1 {
			t.Errorf("the customer can pay on %d pages, want 1", open)
		}
	})
}

func TestDeactivate(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.subscriber(t)
		wantErr(t, s.Deactivate(ctx, "not a name"), billing.ErrInvalidRequest)
		if err := s.CheckActivation(ctx); err != nil {
			t.Fatal(err)
		}
		calls := s.provider.Calls(billingtest.OpInspect)
		if err := s.Deactivate(ctx, operator); err != nil { // at the time of the activation
			t.Fatal(err)
		}
		if s.provider.Calls(billingtest.OpInspect) != calls {
			t.Error("closing sales asked the provider, which may be what is broken")
		}
		wantErr(t, s.process(t, nil).CheckActivation(ctx), billing.ErrNotActivated)
		_, err := s.Portal(ctx, user)
		wantErr(t, err, billing.ErrNotActivated)

		// Subscribers notice nothing.
		s.wantPlan(t, "pro", billing.ReasonActive)
		s.clock.Advance(6 * time.Hour)
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Errorf("ReconcileDue = %d, %v", n, err)
		}
		checks := rows[gormstore.Activation](t, s.env, "checked_at, verified DESC")
		if len(checks) != 2 || checks[1].Verified || checks[1].Actor != operator {
			t.Errorf("activations = %+v", checks)
		}
		if err := s.Activate(ctx, operator); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckActivation(ctx); err != nil {
			t.Error(err)
		}
	})
}

// Each machine has its own clock. Closing sales has to work on one that is late, and
// opening them must not claim to have worked.
func TestDeactivate_LateClock(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		s.clock.Advance(-time.Minute)
		if err := s.Deactivate(ctx, operator); err != nil {
			t.Fatal(err)
		}
		wantErr(t, s.CheckActivation(ctx), billing.ErrNotActivated)
		wantErr(t, s.Activate(ctx, operator), billing.ErrNotActivated)
		s.clock.Advance(2 * time.Minute)
		if err := s.Activate(ctx, operator); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckActivation(ctx); err != nil {
			t.Error(err)
		}
	})
}

func TestReconcileAll(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		if n := must[int](t)(s.ReconcileAll(ctx)); n != 0 {
			t.Errorf("ReconcileAll = %d without customers", n)
		}
		customerID := s.subscriber(t)
		never := billing.SubjectRef{Kind: "user", ID: "never"}
		lease := must[billing.SubjectLease](t)(s.store.ClaimSubject(ctx, never, worker, ttl))
		if err := s.store.ReleaseSubject(ctx, lease, billing.SubjectResult{}); err != nil {
			t.Fatal(err)
		}
		foreign := s.newStore(t, newNamespace())
		if n := must[int](t)(foreign.ScheduleAll(ctx)); n != 0 {
			t.Errorf("another application scheduled %d subjects", n)
		}

		// A reconciliation that is under way may have asked before the change.
		s.clock.Advance(time.Second)
		lease = must[billing.SubjectLease](t)(s.store.ClaimSubject(ctx, user, worker, ttl))
		if n := must[int](t)(s.ReconcileAll(ctx)); n != 1 {
			t.Errorf("ReconcileAll = %d, want the only customer", n)
		}
		if n := must[int](t)(s.ReconcileAll(ctx)); n != 0 {
			t.Errorf("ReconcileAll = %d, want nothing to do again", n)
		}
		access := must[billing.Access](t)(s.store.Access(ctx, user))
		access.ObservedAt = s.clock.Now()
		if err := s.store.Apply(ctx, lease, billing.Projection{Access: access, NextSync: s.clock.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		s.wantPlan(t, "pro", billing.ReasonActive) // asking again changes nothing by itself
		s.provider.SetSubscriptions(customerID, subscribed(billing.StatusCanceled, customerID))
		if n, err := s.ReconcileDue(ctx, 10); n != 1 || err != nil {
			t.Fatalf("ReconcileDue = %d, %v", n, err)
		}
		s.wantPlan(t, "free", billing.ReasonEnded)
	})
}

// runbookSQL returns the SQL of the section with the given heading in the runbook.
func runbookSQL(t *testing.T, heading string, values ...string) []string {
	t.Helper()
	page, err := os.ReadFile("../../docs/operations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(page), "\n## "+heading+"\n")
	if !ok {
		t.Fatalf("docs/operations.md has no section %q", heading)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var statements []string
	for _, block := range regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(section, -1) {
		for statement := range strings.SplitSeq(strings.NewReplacer(values...).Replace(block[1]), ";\n") {
			if statement = strings.TrimSpace(statement); statement != "" {
				statements = append(statements, statement)
			}
		}
	}
	if len(statements) == 0 {
		t.Fatalf("the section %q has no SQL", heading)
	}
	return statements
}

func TestRunbook_DeleteOldEvents(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.customerOf(t, user)
		s.receive(t, "evt_done", "invoice.paid", customerID)
		s.processed(t, 1)
		s.dead(t, "evt_dead", "cus_foreign", billing.ErrorCodeUnknownCustomer)
		s.receive(t, "evt_recent", "invoice.paid", customerID)
		s.processed(t, 1)
		s.receive(t, "evt_pending", "invoice.paid", customerID)
		// Other tests share the database, so only this one's events are that old.
		old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
		if err := s.db.Model(&gormstore.InboxEvent{}).Where("namespace = ? AND event_id IN ?", s.namespace.String(), []string{"evt_done", "evt_dead"}).
			Update("completed_at", old).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.db.Model(&gormstore.InboxEvent{}).Where("namespace = ?", s.namespace.String()).Update("received_at", old).Error; err != nil {
			t.Fatal(err)
		}
		for _, statement := range runbookSQL(t, "Keep the tables small", "<cutoff>", "1600000000000000") {
			if err := s.db.Exec(statement).Error; err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		var left []string
		for _, event := range rows[gormstore.InboxEvent](t, s.env, "event_id") {
			left = append(left, string(event.EventID))
		}
		if got := strings.Join(left, " "); got != "evt_pending evt_recent" {
			t.Errorf("events left: %s", got)
		}
		// Stripe or an operator can still deliver an old one again. It only asks again.
		s.receive(t, "evt_done", "invoice.paid", customerID)
		s.processed(t, 2)
	})
}

func TestRunbook_EraseASubject(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		customerID := s.subscriber(t)
		s.receive(t, "evt_1", "invoice.paid", customerID)
		s.processed(t, 1)
		gone := s.subject(t)
		other := billing.SubjectRef{Kind: "user", ID: "43"}
		s.provider.SetSubscriptions(s.customerOf(t, other))
		statements := runbookSQL(t, "Delete a user",
			"<kind>", string(gone.Kind), "<id>", string(gone.ExternalID), "<namespace>", s.namespace.String())
		if !strings.HasPrefix(statements[0], "SELECT") {
			t.Fatalf("the runbook starts with %s", statements[0])
		}
		var found struct{ SubjectID, CustomerID string }
		if err := s.db.Raw(statements[0]).Scan(&found).Error; err != nil || found.SubjectID != string(gone.ID) || found.CustomerID != customerID {
			t.Fatalf("%s: %+v, %v", statements[0], found, err)
		}
		if err := s.db.Transaction(func(tx *gorm.DB) error {
			for _, statement := range statements[1:] {
				if err := tx.Exec(strings.NewReplacer("<subject_id>", found.SubjectID, "<customer_id>", found.CustomerID).Replace(statement)).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if stored := snapshot(t, s.env); strings.Contains(stored, string(gone.ID)) || strings.Contains(stored, customerID+" ") {
			t.Errorf("something is left of the subject:\n%s", stored)
		}
		if left := s.subject(t); string(left.ExternalID) != other.ID {
			t.Errorf("subject = %+v, want the other one", left)
		}
		if got := must[string](t)(s.store.Customer(ctx, other)); got == "" {
			t.Error("the other customer is gone")
		}
		s.wantPlan(t, "free", billing.ReasonNoSubscription)
	})
}
