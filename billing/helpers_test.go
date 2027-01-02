package billing_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
)

const validCatalog = `{
  "version": 1,
  "default_plan": "free",
  "plans": [
    {"key": "free", "label": "Free", "features": [], "limits": {"projects": 3}},
    {"key": "pro", "label": "Pro", "features": ["export"], "limits": {"projects": 100, "seats": 0}},
    {"key": "legacy", "label": "Legacy", "features": ["export"], "archived": true}
  ],
  "offers": [
    {"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 1500,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_PRO_MONTHLY_V1", "archived": true},
    {"key": "pro-monthly-usd-v2", "plan": "pro", "amount_minor": 1900,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_PRO_MONTHLY_V2"},
    {"key": "pro-annual-usd-v1", "plan": "pro", "amount_minor": 19000,
     "currency": "USD", "interval": "year", "price_ref": "BILLING_PRICE_PRO_ANNUAL"},
    {"key": "legacy-monthly-usd-v1", "plan": "legacy", "amount_minor": 900,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_LEGACY", "archived": true}
  ]
}`

var (
	observedAt = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	periodEnd  = observedAt.Add(20 * 24 * time.Hour)
	lastPeriod = observedAt.Add(-10 * 24 * time.Hour) // when it ended, and this one started
	namespace  = billing.Namespace{Provider: "stripe", Account: "acct_1", Mode: billing.ModeTest, App: "projects"}
)

func mustCatalog(t testing.TB) *billing.Catalog {
	t.Helper()
	catalog, err := billing.ParseCatalog([]byte(validCatalog))
	if err != nil {
		t.Fatalf("ParseCatalog: %v", err)
	}
	return catalog
}

func mustBindings(t testing.TB) *billing.Bindings {
	t.Helper()
	bindings, err := billing.NewBindings(namespace, mustCatalog(t), []billing.OfferBinding{
		{Offer: "pro-monthly-usd-v1", PriceID: "price_month_v1"},
		{Offer: "pro-monthly-usd-v2", PriceID: "price_month_v2"},
		{Offer: "pro-annual-usd-v1", PriceID: "price_year"},
		{Offer: "legacy-monthly-usd-v1", PriceID: "price_legacy"},
	})
	if err != nil {
		t.Fatalf("NewBindings: %v", err)
	}
	return bindings
}

// wantProblem fails unless err is a ValidationError of kind that reports code at path.
func wantProblem(t *testing.T, err, kind error, code billing.ProblemCode, path string) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("error = %v, want %v", err, kind)
	}
	var invalid *billing.ValidationError
	if !errors.As(err, &invalid) {
		t.Fatalf("error %T is not a ValidationError", err)
	}
	if !slices.ContainsFunc(invalid.Problems, func(p billing.Problem) bool { return p.Code == code && p.Path == path }) {
		t.Fatalf("problems = %+v, want %s at %q", invalid.Problems, code, path)
	}
}
