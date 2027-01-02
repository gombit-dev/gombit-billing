package billing_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

func TestEntitlements_Lookup(t *testing.T) {
	e := mustCatalog(t).Entitlements(evaluate(t, observe(eligible())), observedAt)

	if !e.HasFeature("export") || e.HasFeature("unknown") || e.HasFeature("") {
		t.Error("only declared features may be granted")
	}
	if err := e.RequireFeature("export"); err != nil {
		t.Errorf("RequireFeature(export) = %v", err)
	}
	if err := e.RequireFeature("unknown"); !errors.Is(err, billing.ErrEntitlementDenied) {
		t.Errorf("RequireFeature(unknown) = %v, want ErrEntitlementDenied", err)
	}
	for key, want := range map[billing.LimitKey]struct {
		limit   int64
		granted bool
	}{"projects": {100, true}, "seats": {0, true}, "storage": {0, false}} {
		if limit, granted := e.Limit(key); limit != want.limit || granted != want.granted {
			t.Errorf("Limit(%q) = %d, %t, want %d, %t", key, limit, granted, want.limit, want.granted)
		}
	}
	if got := e.Features(); !reflect.DeepEqual(got, []billing.FeatureKey{"export"}) {
		t.Errorf("Features = %v", got)
	}
}

func TestEntitlements_SubjectWithoutProjectionIsFree(t *testing.T) {
	e := mustCatalog(t).Entitlements(billing.Access{}, observedAt)
	if e.Plan != "free" || e.Status != billing.StatusNone || e.Reason != billing.ReasonNoSubscription {
		t.Errorf("entitlements = %+v, want the free plan", e)
	}
	if limit, ok := e.Limit("projects"); !ok || limit != 3 {
		t.Errorf("Limit(projects) = %d, %t, want 3", limit, ok)
	}
}

// Callers that ignore an error hold a zero value, which must grant nothing.
func TestEntitlements_ZeroValueGrantsNothing(t *testing.T) {
	var none *billing.Catalog
	for _, e := range []billing.Entitlements{{}, none.Entitlements(evaluate(t, observe(eligible())), observedAt)} {
		if _, granted := e.Limit("projects"); granted || e.HasFeature("export") || e.Plan != "" {
			t.Errorf("entitlements = %+v, want nothing", e)
		}
	}
}

func TestEntitlements_ExpireWithoutAnyEvent(t *testing.T) {
	catalog := mustCatalog(t)
	s := eligible()
	stale := evaluate(t, observe(s))
	s.Items[0] = billingtest.PaidItem("price_month_v2", lastPeriod, observedAt.Add(time.Hour))
	renewing := evaluate(t, observe(s))
	s.CancelAtPeriodEnd = true
	ending := evaluate(t, observe(s))

	tests := []struct {
		name   string
		access billing.Access
		now    time.Time
		plan   billing.PlanKey
		reason billing.AccessReason
	}{
		{"last instant before the maximum age", stale, observedAt.Add(24*time.Hour - 1), "pro", billing.ReasonActive},
		{"maximum age reached", stale, observedAt.Add(24 * time.Hour), "free", billing.ReasonStale},
		{"last instant of the period", ending, observedAt.Add(time.Hour - 1), "pro", billing.ReasonActive},
		{"period end reached", ending, observedAt.Add(time.Hour), "free", billing.ReasonPeriodElapsed},
		{"renewal, last instant that is paid", renewing, observedAt.Add(time.Hour - 1), "pro", billing.ReasonActive},
		{"renewal, not confirmed yet", renewing, observedAt.Add(time.Hour), "pro", billing.ReasonRenewalPending},
		{"renewal, last instant of the grace", renewing, observedAt.Add(4*time.Hour - 1), "pro", billing.ReasonRenewalPending},
		{"renewal, never confirmed", renewing, observedAt.Add(4 * time.Hour), "free", billing.ReasonPeriodElapsed},
		{"other time zone", ending, observedAt.Add(time.Hour).In(time.FixedZone("", -5*3600)), "free", billing.ReasonPeriodElapsed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := catalog.Entitlements(tt.access, tt.now)
			if e.Plan != tt.plan || e.Reason != tt.reason {
				t.Errorf("plan, reason = %s, %s, want %s, %s", e.Plan, e.Reason, tt.plan, tt.reason)
			}
			if e.HasFeature("export") != (tt.plan == "pro") {
				t.Error("features do not match the plan")
			}
		})
	}
}

// Stored rows can be damaged or outlive the catalog that produced them.
func TestEntitlements_InconsistentAccessIsFree(t *testing.T) {
	for name, change := range map[string]func(*billing.Access){
		"denial reason":          func(a *billing.Access) { a.Reason = billing.ReasonDelinquent },
		"quarantined":            func(a *billing.Access) { a.Quarantined = true },
		"ineligible status":      func(a *billing.Access) { a.Status = billing.StatusPastDue },
		"no expiry":              func(a *billing.Access) { a.ValidUntil = time.Time{} },
		"no paid period":         func(a *billing.Access) { a.PaidThrough = time.Time{} },
		"valid past paid period": func(a *billing.Access) { a.PaidThrough = observedAt },
		"grace without a payment": func(a *billing.Access) {
			a.Reason, a.PaidThrough, a.GraceUntil = billing.ReasonRenewalPending, time.Time{}, observedAt.Add(time.Hour)
		},
		"grace that never ends": func(a *billing.Access) {
			a.PaidThrough, a.GraceUntil = observedAt, observedAt.Add(4*time.Hour)
		},
		"valid past maximum age": func(a *billing.Access) { a.ObservedAt = observedAt.Add(-25 * time.Hour) },
		"no observation":         func(a *billing.Access) { a.ObservedAt = time.Time{} },
		"removed plan":           func(a *billing.Access) { a.Plan = "gone" },
		"removed offer":          func(a *billing.Access) { a.Offer = "gone" },
		"offer of another plan":  func(a *billing.Access) { a.Offer = "legacy-monthly-usd-v1" },
	} {
		access := evaluate(t, observe(eligible()))
		change(&access)
		e := mustCatalog(t).Entitlements(access, observedAt)
		if e.Plan != "free" || e.HasFeature("export") || e.Reason == billing.ReasonActive || e.Reason == billing.ReasonRenewalPending {
			t.Errorf("%s: plan, reason = %s, %s, want a denial", name, e.Plan, e.Reason)
		}
		if broken := e.Reason == billing.ReasonMalformed || e.Reason == billing.ReasonUnknownPlan; broken && !e.Quarantined {
			t.Errorf("%s: reason %s must be quarantined", name, e.Reason)
		}
	}
}
