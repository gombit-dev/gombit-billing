package billing_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
)

// eligible returns a subscription that grants the pro plan.
func eligible() billing.Subscription {
	return billing.Subscription{
		ID: "sub_1", CustomerID: "cus_1", Mode: billing.ModeTest,
		Status: billing.StatusActive, Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard,
		Items: []billing.SubscriptionItem{{PriceID: "price_month_v2", Quantity: 1, PeriodEnd: periodEnd}},
	}
}

func observe(subscriptions ...billing.Subscription) billing.Observation {
	return billing.Observation{
		Namespace: namespace, CustomerID: "cus_1", ObservedAt: observedAt,
		Subscriptions: billing.SubscriptionList{Complete: true, Items: subscriptions},
	}
}

func evaluate(t *testing.T, observation billing.Observation) billing.Access {
	t.Helper()
	access, err := billing.Evaluate(mustBindings(t), observation)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return access
}

func TestEvaluate_EligibleSubscriptionGrantsItsPlan(t *testing.T) {
	access := evaluate(t, observe(eligible()))
	want := billing.Access{
		Plan: "pro", Offer: "pro-monthly-usd-v2", SubscriptionID: "sub_1",
		Status: billing.StatusActive, Reason: billing.ReasonActive,
		PaidThrough: periodEnd, ValidUntil: observedAt.Add(24 * time.Hour), ObservedAt: observedAt,
	}
	if access != want {
		t.Errorf("access = %+v\nwant     %+v", access, want)
	}
}

func TestEvaluate_Denies(t *testing.T) {
	change := func(f func(*billing.Subscription)) []billing.Subscription {
		s := eligible()
		f(&s)
		return []billing.Subscription{s}
	}
	status := func(status billing.SubscriptionStatus) []billing.Subscription {
		return change(func(s *billing.Subscription) { s.Status = status })
	}
	second := func(f func(*billing.Subscription)) []billing.Subscription {
		other := eligible()
		other.ID = "sub_2"
		f(&other)
		return []billing.Subscription{eligible(), other}
	}
	tests := []struct {
		name          string
		subscriptions []billing.Subscription
		status        billing.SubscriptionStatus
		reason        billing.AccessReason
		quarantined   bool
	}{
		{"no subscription", nil, billing.StatusNone, billing.ReasonNoSubscription, false},
		{"canceled", status(billing.StatusCanceled), billing.StatusCanceled, billing.ReasonEnded, false},
		{"incomplete expired", status(billing.StatusIncompleteExpired), billing.StatusIncompleteExpired, billing.ReasonEnded, false},
		{"incomplete", status(billing.StatusIncomplete), billing.StatusIncomplete, billing.ReasonPaymentIncomplete, false},
		{"past due", status(billing.StatusPastDue), billing.StatusPastDue, billing.ReasonDelinquent, false},
		{"unpaid", status(billing.StatusUnpaid), billing.StatusUnpaid, billing.ReasonDelinquent, false},
		{"paused", status(billing.StatusPaused), billing.StatusPaused, billing.ReasonPaused, false},
		{"trialing", status(billing.StatusTrialing), billing.StatusTrialing, billing.ReasonTrialUnsupported, false},
		{"unknown status", status("suspended"), billing.StatusUnknown, billing.ReasonUnknownStatus, true},
		{"missing status", status(""), billing.StatusUnknown, billing.ReasonUnknownStatus, true},

		{"active with paused collection", change(func(s *billing.Subscription) { s.CollectionPaused = true }), billing.StatusActive, billing.ReasonPaused, false},
		{"active item trial", change(func(s *billing.Subscription) { s.InTrial = true }), billing.StatusActive, billing.ReasonTrialUnsupported, false},
		{"period already over", change(func(s *billing.Subscription) { s.Items[0].PeriodEnd = observedAt }), billing.StatusActive, billing.ReasonPeriodElapsed, false},
		{"cancellation date reached", change(func(s *billing.Subscription) { s.CancelAt = observedAt }), billing.StatusActive, billing.ReasonPeriodElapsed, false},

		{"invoice collection", change(func(s *billing.Subscription) { s.Collection = billing.CollectionInvoice }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"unknown collection", change(func(s *billing.Subscription) { s.Collection = "" }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"non-card payment", change(func(s *billing.Subscription) { s.Payment = billing.PaymentOther }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"unknown payment", change(func(s *billing.Subscription) { s.Payment = "" }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"no items", change(func(s *billing.Subscription) { s.Items = nil }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"two items", change(func(s *billing.Subscription) { s.Items = append(s.Items, s.Items[0]) }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"quantity of two", change(func(s *billing.Subscription) { s.Items[0].Quantity = 2 }), billing.StatusActive, billing.ReasonUnsupportedBilling, true},
		{"unknown price", change(func(s *billing.Subscription) { s.Items[0].PriceID = "price_other" }), billing.StatusActive, billing.ReasonUnknownPrice, true},
		{"missing period end", change(func(s *billing.Subscription) { s.Items[0].PeriodEnd = time.Time{} }), billing.StatusActive, billing.ReasonMalformed, true},
		{"missing ID", change(func(s *billing.Subscription) { s.ID = "" }), billing.StatusActive, billing.ReasonMalformed, true},
		{"another customer", change(func(s *billing.Subscription) { s.CustomerID = "cus_2" }), billing.StatusActive, billing.ReasonForeignSubscription, true},
		{"another mode", change(func(s *billing.Subscription) { s.Mode = billing.ModeLive }), billing.StatusActive, billing.ReasonForeignSubscription, true},

		{"two active", second(func(*billing.Subscription) {}), billing.StatusActive, billing.ReasonMultipleSubscriptions, true},
		{"active and past due", second(func(s *billing.Subscription) { s.Status = billing.StatusPastDue }), billing.StatusActive, billing.ReasonMultipleSubscriptions, true},
		{"active and incomplete", second(func(s *billing.Subscription) { s.Status = billing.StatusIncomplete }), billing.StatusActive, billing.ReasonMultipleSubscriptions, true},
		{"active and unknown status", second(func(s *billing.Subscription) { s.Status = "new" }), billing.StatusUnknown, billing.ReasonUnknownStatus, true},
		{"same subscription listed twice", []billing.Subscription{eligible(), eligible()}, billing.StatusActive, billing.ReasonMalformed, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			access := evaluate(t, observe(tt.subscriptions...))
			if access.Plan != "free" || !access.ValidUntil.IsZero() {
				t.Errorf("granted %q until %v, want free", access.Plan, access.ValidUntil)
			}
			if access.Status != tt.status || access.Reason != tt.reason || access.Quarantined != tt.quarantined {
				t.Errorf("status, reason, quarantined = %s, %s, %t, want %s, %s, %t",
					access.Status, access.Reason, access.Quarantined, tt.status, tt.reason, tt.quarantined)
			}
			if got := mustCatalog(t).Entitlements(access, observedAt); got.HasFeature("export") {
				t.Error("denied access still has a paid feature")
			}
		})
	}
}

func TestEvaluate_IgnoresEndedSubscriptions(t *testing.T) {
	old := eligible()
	old.ID, old.Status = "sub_0", billing.StatusCanceled
	old.Items[0].PriceID = "price_from_before_this_catalog"
	for _, subscriptions := range [][]billing.Subscription{{old, eligible()}, {eligible(), old}} {
		if access := evaluate(t, observe(subscriptions...)); access.Plan != "pro" || access.SubscriptionID != "sub_1" {
			t.Errorf("access = %+v, want pro from sub_1", access)
		}
	}
}

func TestEvaluate_ArchivedOfferKeepsItsPlan(t *testing.T) {
	for price, plan := range map[string]billing.PlanKey{"price_month_v1": "pro", "price_legacy": "legacy"} {
		s := eligible()
		s.Items[0].PriceID = price
		if access := evaluate(t, observe(s)); access.Plan != plan {
			t.Errorf("%s: plan = %q, want %q", price, access.Plan, plan)
		}
	}
}

func TestEvaluate_ValidUntil(t *testing.T) {
	soon, later := observedAt.Add(time.Hour), observedAt.Add(48*time.Hour)
	tests := []struct {
		name                    string
		periodEnd, cancelAt     time.Time
		cancelAtPeriodEnd       bool
		paidThrough, validUntil time.Time
	}{
		{"period end after the maximum age", later, time.Time{}, false, later, observedAt.Add(24 * time.Hour)},
		{"period end before the maximum age", soon, time.Time{}, false, soon, soon},
		{"cancel at period end keeps the period", soon, time.Time{}, true, soon, soon},
		{"cancellation date before period end", later, soon, false, soon, soon},
		{"cancellation date after period end", soon, later, false, soon, soon},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := eligible()
			s.Items[0].PeriodEnd, s.CancelAt, s.CancelAtPeriodEnd = tt.periodEnd, tt.cancelAt, tt.cancelAtPeriodEnd
			access, err := billing.Evaluate(mustBindings(t), observe(s))
			if err != nil {
				t.Fatal(err)
			}
			if access.Plan != "pro" || !access.PaidThrough.Equal(tt.paidThrough) || !access.ValidUntil.Equal(tt.validUntil) {
				t.Errorf("access = %+v, want paid through %v, valid until %v", access, tt.paidThrough, tt.validUntil)
			}
			if want := tt.cancelAtPeriodEnd || !tt.cancelAt.IsZero(); access.Canceling != want {
				t.Errorf("Canceling = %t, want %t", access.Canceling, want)
			}
		})
	}
}

// An observation that proves nothing must not become a decision, or a partial
// response would revoke or grant access.
func TestEvaluate_RefusesUnusableObservations(t *testing.T) {
	partial := observe()
	partial.Subscriptions.Complete = false
	if _, err := billing.Evaluate(mustBindings(t), partial); !errors.Is(err, billing.ErrUnavailable) {
		t.Errorf("partial list: error = %v, want ErrUnavailable", err)
	}
	foreign := observe(eligible())
	foreign.Namespace.Account = "acct_2"
	if _, err := billing.Evaluate(mustBindings(t), foreign); !errors.Is(err, billing.ErrNamespaceMismatch) {
		t.Errorf("other account: error = %v, want ErrNamespaceMismatch", err)
	}
	for name, change := range map[string]func(*billing.Observation){
		"no time":     func(o *billing.Observation) { o.ObservedAt = time.Time{} },
		"no customer": func(o *billing.Observation) { o.CustomerID = "" },
	} {
		broken := observe()
		change(&broken)
		if _, err := billing.Evaluate(mustBindings(t), broken); !errors.Is(err, billing.ErrInvalidObservation) {
			t.Errorf("%s: error = %v, want ErrInvalidObservation", name, err)
		}
	}
	if _, err := billing.Evaluate(nil, observe()); !errors.Is(err, billing.ErrInvalidBindings) {
		t.Errorf("no bindings: error = %v, want ErrInvalidBindings", err)
	}
}

// Whoever removes the card keeps what is paid, and nothing after it. No operator has to
// look at it.
func TestEvaluate_RemovedCard(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		at     time.Time
		want   billing.AccessReason
	}{
		"renews":                        {func(*billing.Subscription) {}, observedAt, billing.ReasonActive},
		"just before the renewal":       {func(*billing.Subscription) {}, periodEnd.Add(-time.Second), billing.ReasonActive},
		"at the end of the period":      {func(*billing.Subscription) {}, periodEnd, billing.ReasonPeriodElapsed},
		"renewal could not be charged":  {func(s *billing.Subscription) { s.Status = billing.StatusPastDue }, observedAt, billing.ReasonDelinquent},
		"retries are over":              {func(s *billing.Subscription) { s.Status = billing.StatusUnpaid }, observedAt, billing.ReasonDelinquent},
		"ends with the period":          {func(s *billing.Subscription) { s.CancelAtPeriodEnd = true }, observedAt, billing.ReasonActive},
		"ends on the period's last day": {func(s *billing.Subscription) { s.CancelAt = periodEnd }, observedAt, billing.ReasonActive},
		"ends after another renewal":    {func(s *billing.Subscription) { s.CancelAt = periodEnd.Add(time.Second) }, observedAt, billing.ReasonActive},
	} {
		t.Run(name, func(t *testing.T) {
			s := eligible()
			s.Payment = billing.PaymentNone
			test.change(&s)
			observation := observe(s)
			observation.ObservedAt = test.at
			access := evaluate(t, observation)
			if access.Reason != test.want || (access.Plan == "pro") != (test.want == billing.ReasonActive) || access.Quarantined {
				t.Errorf("access = %+v, want %s without quarantine", access, test.want)
			}
			if access.PaidThrough.After(periodEnd) || access.ValidUntil.After(periodEnd) {
				t.Errorf("access = %+v, want nothing after %v", access, periodEnd)
			}
		})
	}
	// Only a card that is certainly gone is harmless.
	for _, method := range []billing.PaymentMethod{billing.PaymentOther, "", "new"} {
		s := eligible()
		s.Payment, s.CancelAtPeriodEnd = method, true
		if access := evaluate(t, observe(s)); access.Plan != "free" || !access.Quarantined {
			t.Errorf("method %q: access = %+v, want quarantine", method, access)
		}
	}
}

// Every combination of the eligibility facts: only the one where all hold pays off.
func TestEvaluate_PaidAccessNeedsEveryFact(t *testing.T) {
	bindings := mustBindings(t)
	breakers := []func(*billing.Subscription){
		func(s *billing.Subscription) { s.Status = billing.StatusPastDue },
		func(s *billing.Subscription) { s.Collection = billing.CollectionInvoice },
		func(s *billing.Subscription) { s.CollectionPaused = true },
		func(s *billing.Subscription) { s.Payment = billing.PaymentOther },
		func(s *billing.Subscription) { s.InTrial = true },
		func(s *billing.Subscription) { s.Items[0].PriceID = "price_other" },
		func(s *billing.Subscription) { s.Items[0].Quantity = 3 },
		func(s *billing.Subscription) { s.Items[0].PeriodEnd = observedAt.Add(-time.Hour) },
		func(s *billing.Subscription) { s.CustomerID = "cus_2" },
		func(s *billing.Subscription) { s.Mode = billing.ModeLive },
	}
	for mask := range 1 << len(breakers) {
		s := eligible()
		for i, apply := range breakers {
			if mask&(1<<i) != 0 {
				apply(&s)
			}
		}
		access, err := billing.Evaluate(bindings, observe(s))
		if err != nil {
			t.Fatal(err)
		}
		if paid := access.Plan != "free"; paid != (mask == 0) {
			t.Fatalf("mask %010b: plan = %q", mask, access.Plan)
		}
	}
}
