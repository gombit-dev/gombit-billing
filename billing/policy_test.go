package billing_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

// eligible returns a subscription that grants the pro plan.
func eligible() billing.Subscription {
	return billing.Subscription{
		ID: "sub_1", CustomerID: "cus_1", Mode: billing.ModeTest,
		Status: billing.StatusActive, Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard, LatestInvoice: billing.InvoicePaid,
		Items: []billing.SubscriptionItem{billingtest.PaidItem("price_month_v2", lastPeriod, periodEnd)},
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
		PaidThrough: periodEnd, GraceUntil: periodEnd.Add(3 * time.Hour),
		ValidUntil: observedAt.Add(24 * time.Hour), ObservedAt: observedAt,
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
		{"period already over", change(func(s *billing.Subscription) {
			s.Items[0] = billingtest.PaidItem("price_month_v2", lastPeriod, observedAt.Add(-3*time.Hour))
		}), billing.StatusActive, billing.ReasonPeriodElapsed, false},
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
		{"missing period start", change(func(s *billing.Subscription) { s.Items[0].PeriodStart = time.Time{} }), billing.StatusActive, billing.ReasonMalformed, true},
		{"nothing was ever paid", change(func(s *billing.Subscription) { s.Items[0].Paid = billing.PaidPeriod{} }), billing.StatusActive, billing.ReasonPaymentUnconfirmed, false},
		{"paid for an unknown price", change(func(s *billing.Subscription) { s.Items[0].Paid.PriceID = "price_other" }), billing.StatusActive, billing.ReasonUnknownPrice, true},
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
		s.Items[0] = billingtest.PaidItem(price, lastPeriod, periodEnd)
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
		{"period end before the maximum age", soon, time.Time{}, false, soon, soon.Add(3 * time.Hour)},
		{"cancel at period end keeps the period", soon, time.Time{}, true, soon, soon},
		{"cancellation date before period end", later, soon, false, soon, soon},
		{"cancellation date after period end", soon, later, false, soon, soon.Add(3 * time.Hour)},
		{"cancellation date during the grace", soon, soon.Add(time.Hour), false, soon, soon.Add(time.Hour)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := eligible()
			s.Items[0] = billingtest.PaidItem("price_month_v2", lastPeriod, tt.periodEnd)
			s.CancelAt, s.CancelAtPeriodEnd = tt.cancelAt, tt.cancelAtPeriodEnd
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

// Whoever removes the card keeps what is paid, and nothing after it: the next charge cannot
// succeed, so there is no grace. No operator has to look at it.
func TestEvaluate_RemovedCard(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		at     time.Time
		want   billing.AccessReason
	}{
		"renews":                        {func(*billing.Subscription) {}, observedAt, billing.ReasonActive},
		"just before the renewal":       {func(*billing.Subscription) {}, periodEnd.Add(-time.Second), billing.ReasonActive},
		"at the end of the period":      {func(*billing.Subscription) {}, periodEnd, billing.ReasonPeriodElapsed},
		"the next period has started":   {renew, periodEnd.Add(time.Minute), billing.ReasonPeriodElapsed},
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
			if access.PaidThrough.After(periodEnd) || access.ValidUntil.After(periodEnd) || !access.GraceUntil.IsZero() {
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

// renew starts the next period as Stripe does: the subscription stays active, and the invoice
// is a draft for about an hour.
func renew(s *billing.Subscription) {
	item := &s.Items[0]
	item.PeriodStart, item.PeriodEnd = item.PeriodEnd, item.PeriodEnd.Add(30*24*time.Hour)
	s.LatestInvoice = billing.InvoicePending
}

// A new period is not a paid one. Only the grace bridges the time until the charge, and it
// never counts as paid.
func TestEvaluate_Renewal(t *testing.T) {
	const grace = 3 * time.Hour
	nextEnd := periodEnd.Add(30 * 24 * time.Hour)
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		after  time.Duration // since the end of the paid period
		want   billing.AccessReason
	}{
		"not charged yet":              {func(*billing.Subscription) {}, time.Minute, billing.ReasonRenewalPending},
		"the provider starts it late":  {func(s *billing.Subscription) { *s = eligible() }, time.Minute, billing.ReasonRenewalPending},
		"no invoice for it yet":        {func(s *billing.Subscription) { s.LatestInvoice = billing.InvoicePaid }, time.Minute, billing.ReasonRenewalPending},
		"last moment of the grace":     {func(*billing.Subscription) {}, grace - 1, billing.ReasonRenewalPending},
		"the grace is over":            {func(*billing.Subscription) {}, grace, billing.ReasonPeriodElapsed},
		"still not charged days later": {func(*billing.Subscription) {}, 72 * time.Hour, billing.ReasonPeriodElapsed},
		"paid":                         {func(s *billing.Subscription) { s.Items[0].Paid.Through, s.LatestInvoice = nextEnd, billing.InvoicePaid }, time.Hour, billing.ReasonActive},
		"the charge failed": {func(s *billing.Subscription) {
			s.Status, s.LatestInvoice = billing.StatusPastDue, billing.InvoiceFailed
		}, time.Hour, billing.ReasonDelinquent},
		"failed, and still active":      {func(s *billing.Subscription) { s.LatestInvoice = billing.InvoiceFailed }, time.Minute, billing.ReasonPeriodElapsed},
		"invoice in an unknown state":   {func(s *billing.Subscription) { s.LatestInvoice = "" }, time.Minute, billing.ReasonPeriodElapsed},
		"paid, but without proof":       {func(s *billing.Subscription) { s.LatestInvoice = billing.InvoicePaid }, grace, billing.ReasonPaymentUnconfirmed},
		"another plan from now on":      {func(s *billing.Subscription) { s.Items[0].PriceID = "price_year" }, time.Minute, billing.ReasonPeriodElapsed},
		"the period before was unpaid":  {func(s *billing.Subscription) { s.Items[0].Paid.Through = lastPeriod }, time.Minute, billing.ReasonPaymentUnconfirmed},
		"first period, nothing is paid": {func(s *billing.Subscription) { s.Items[0].Paid = billing.PaidPeriod{} }, time.Minute, billing.ReasonPaymentUnconfirmed},
		"ended before it was charged":   {func(s *billing.Subscription) { s.CancelAt = periodEnd.Add(time.Minute) }, time.Minute, billing.ReasonPeriodElapsed},
	} {
		t.Run(name, func(t *testing.T) {
			s := eligible()
			renew(&s)
			test.change(&s)
			observation := observe(s)
			observation.ObservedAt = periodEnd.Add(test.after)
			access := evaluate(t, observation)
			granted := test.want == billing.ReasonActive || test.want == billing.ReasonRenewalPending
			if access.Reason != test.want || (access.Plan == "pro") != granted || access.Quarantined {
				t.Fatalf("access = %+v, want %s", access, test.want)
			}
			switch test.want {
			case billing.ReasonActive:
				if !access.PaidThrough.Equal(nextEnd) {
					t.Errorf("paid through %v, want %v", access.PaidThrough, nextEnd)
				}
			case billing.ReasonRenewalPending:
				if !access.PaidThrough.Equal(periodEnd) || !access.GraceUntil.Equal(periodEnd.Add(grace)) || !access.ValidUntil.Equal(access.GraceUntil) {
					t.Errorf("access = %+v, want it paid through %v, and %v of grace", access, periodEnd, grace)
				}
			default:
				if !access.PaidThrough.IsZero() || !access.GraceUntil.IsZero() || !access.ValidUntil.IsZero() {
					t.Errorf("a denial has times: %+v", access)
				}
			}
			if got := mustCatalog(t).Entitlements(access, observation.ObservedAt); got.HasFeature("export") != granted || got.Reason != test.want {
				t.Errorf("entitlements = %+v, want %s", got, test.want)
			}
		})
	}
}

// Writing off an invoice makes a subscription active again at Stripe, and pays nothing.
func TestEvaluate_UncollectibleInvoice(t *testing.T) {
	s := eligible()
	s.LatestInvoice = billing.InvoiceFailed
	s.Items[0].Paid = billing.PaidPeriod{PriceID: "price_month_v2", Through: lastPeriod}
	if access := evaluate(t, observe(s)); access.Plan != "free" || access.Reason != billing.ReasonPeriodElapsed {
		t.Errorf("access = %+v, want the free plan", access)
	}
}

// A switch counts once it is paid. Until then the plan is the one that was paid for.
func TestEvaluate_Switch(t *testing.T) {
	legacy := billing.PaidPeriod{PriceID: "price_legacy", Through: periodEnd}
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		plan   billing.PlanKey
		reason billing.AccessReason
		grace  bool
	}{
		"paid":       {func(*billing.Subscription) {}, "pro", billing.ReasonActive, true},
		"charging":   {func(s *billing.Subscription) { s.Items[0].Paid, s.LatestInvoice = legacy, billing.InvoicePending }, "legacy", billing.ReasonActive, false},
		"failed":     {func(s *billing.Subscription) { s.Items[0].Paid, s.LatestInvoice = legacy, billing.InvoiceFailed }, "legacy", billing.ReasonActive, false},
		"past due":   {func(s *billing.Subscription) { s.Items[0].Paid, s.Status = legacy, billing.StatusPastDue }, "free", billing.ReasonDelinquent, false},
		"never paid": {func(s *billing.Subscription) { s.Items[0].Paid = billing.PaidPeriod{} }, "free", billing.ReasonPaymentUnconfirmed, false},
	} {
		s := eligible()
		test.change(&s)
		access := evaluate(t, observe(s))
		if access.Plan != test.plan || access.Reason != test.reason || access.GraceUntil.IsZero() == test.grace {
			t.Errorf("%s: access = %+v, want %s (%s), grace = %t", name, access, test.plan, test.reason, test.grace)
		}
		if got := mustCatalog(t).Entitlements(access, observedAt); got.Plan != test.plan {
			t.Errorf("%s: entitlements = %+v, want %s", name, got, test.plan)
		}
	}
}

// A switch to another interval starts a new period at once. If it is not paid, the longer period
// that was bought before still counts to its own end.
func TestEvaluate_IntervalSwitchKeepsWhatWasPaid(t *testing.T) {
	paidThrough := periodEnd.AddDate(0, 9, 0)
	cancelAt := periodEnd.AddDate(0, 2, 0)
	for name, test := range map[string]struct {
		change func(*billing.Subscription)
		at     time.Time
		until  time.Time // zero if the plan is free
	}{
		"right after it": {nil, observedAt, paidThrough},
		"a month later": {func(s *billing.Subscription) {
			s.Items[0].PeriodStart, s.Items[0].PeriodEnd = periodEnd, periodEnd.AddDate(0, 1, 0)
		}, periodEnd.Add(time.Hour), paidThrough},
		"at the end":               {func(s *billing.Subscription) { s.Items[0].PeriodEnd = paidThrough.Add(time.Hour) }, paidThrough, time.Time{}},
		"ends with the new period": {func(s *billing.Subscription) { s.CancelAtPeriodEnd = true }, observedAt, periodEnd},
		"ends on a day":            {func(s *billing.Subscription) { s.CancelAt = cancelAt }, observedAt, cancelAt},
		// The same price for a shorter period: Stripe has taken the rest back.
		"no switch": {func(s *billing.Subscription) { s.Items[0].PriceID = "price_legacy" }, observedAt, periodEnd},
	} {
		s := eligible()
		s.LatestInvoice, s.Items[0].Paid = billing.InvoiceFailed, billing.PaidPeriod{PriceID: "price_legacy", Through: paidThrough}
		if test.change != nil {
			test.change(&s)
		}
		observation := observe(s)
		observation.ObservedAt = test.at
		access := evaluate(t, observation)
		if !access.PaidThrough.Equal(test.until) || (access.Plan == "legacy") == test.until.IsZero() || !access.GraceUntil.IsZero() {
			t.Errorf("%s: access = %+v, want it paid through %v", name, access, test.until)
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
		func(s *billing.Subscription) { s.Items[0].PeriodEnd = observedAt.Add(-4 * time.Hour) },
		func(s *billing.Subscription) { s.Items[0].Paid = billing.PaidPeriod{} },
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
			t.Fatalf("mask %011b: plan = %q", mask, access.Plan)
		}
	}
}
