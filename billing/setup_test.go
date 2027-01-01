package billing_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
)

// validSetup matches mustBindings.
func validSetup() billing.ProviderSetup {
	price := func(id string, amount int64, interval billing.Interval) billing.ProviderPrice {
		return billing.ProviderPrice{ID: id, Active: true, AmountMinor: amount, Currency: "USD", Interval: interval}
	}
	retired := price("price_month_v1", 1500, billing.IntervalMonth)
	retired.Active = false
	return billing.ProviderSetup{
		Account: "acct_1", Mode: billing.ModeTest,
		Prices: []billing.ProviderPrice{
			retired,
			price("price_month_v2", 1900, billing.IntervalMonth),
			price("price_year", 19000, billing.IntervalYear),
			price("price_legacy", 900, billing.IntervalMonth),
		},
		Portal: billing.ProviderPortal{
			Active: true, CancelAtPeriodEnd: true, SwitchPrices: []string{"price_month_v2", "price_year"},
		},
	}
}

func TestVerify_AcceptsAMatchingSetup(t *testing.T) {
	setup := validSetup()
	if err := mustBindings(t).Verify(setup); err != nil {
		t.Errorf("Verify: %v", err)
	}
	setup.Portal.SwitchPrices = nil // switching is off
	if err := mustBindings(t).Verify(setup); err != nil {
		t.Errorf("without switching: %v", err)
	}
}

func TestVerify_ReportsEveryDifference(t *testing.T) {
	tests := map[string]struct {
		change func(*billing.ProviderSetup)
		want   string // "code path"
	}{
		"other account": {func(s *billing.ProviderSetup) { s.Account = "acct_2" }, "account_mismatch account"},
		"no account":    {func(s *billing.ProviderSetup) { s.Account = "" }, "account_mismatch account"},
		"other mode":    {func(s *billing.ProviderSetup) { s.Mode = billing.ModeLive }, "mode_mismatch mode"},
		"price is gone": {func(s *billing.ProviderSetup) { s.Prices = s.Prices[:3] }, "price_not_found legacy-monthly-usd-v1"},
		"price is off":  {func(s *billing.ProviderSetup) { s.Prices[1].Active = false }, "price_inactive pro-monthly-usd-v2"},
		"amount":        {func(s *billing.ProviderSetup) { s.Prices[1].AmountMinor = 1901 }, "price_mismatch pro-monthly-usd-v2.amount_minor"},
		"amount of an archived offer": {
			func(s *billing.ProviderSetup) { s.Prices[0].AmountMinor = 1 }, "price_mismatch pro-monthly-usd-v1.amount_minor"},
		"currency": {func(s *billing.ProviderSetup) { s.Prices[2].Currency = "EUR" }, "price_mismatch pro-annual-usd-v1.currency"},
		"interval": {func(s *billing.ProviderSetup) { s.Prices[2].Interval = billing.IntervalMonth }, "price_mismatch pro-annual-usd-v1.interval"},
		"price type": {
			func(s *billing.ProviderSetup) { s.Prices[1].Unsupported = []string{"metered"} }, "unsupported_price pro-monthly-usd-v2"},
		"portal is off": {
			func(s *billing.ProviderSetup) { s.Portal = billing.ProviderPortal{} }, "portal_inactive portal"},
		"portal cancels at once": {
			func(s *billing.ProviderSetup) { s.Portal.CancelAtPeriodEnd = false }, "unsupported_portal portal.cancellation"},
		"portal feature": {
			func(s *billing.ProviderSetup) { s.Portal.Unsupported = []string{"quantity"} }, "unsupported_portal portal"},
		"portal sells an unknown price": {
			func(s *billing.ProviderSetup) { s.Portal.SwitchPrices = append(s.Portal.SwitchPrices, "price_other") },
			"unsupported_portal portal.prices"},
		"portal sells an archived offer": {
			func(s *billing.ProviderSetup) {
				s.Portal.SwitchPrices = append(s.Portal.SwitchPrices, "price_month_v1")
			},
			"unsupported_portal portal.prices"},
	}
	for name, test := range tests {
		setup := validSetup()
		test.change(&setup)
		if got := problemsOf(t, mustBindings(t).Verify(setup)); !slices.Equal(got, []string{test.want}) {
			t.Errorf("%s: problems = %v, want [%s]", name, got, test.want)
		}
	}

	// A provider that reports nothing confirms nothing.
	if got := problemsOf(t, mustBindings(t).Verify(billing.ProviderSetup{})); len(got) != 7 {
		t.Errorf("empty setup: problems = %v, want 7", got)
	}
}

func problemsOf(t *testing.T, err error) []string {
	t.Helper()
	var invalid *billing.ValidationError
	if !errors.As(err, &invalid) || !errors.Is(err, billing.ErrSetupMismatch) {
		t.Errorf("error = %v, want a ValidationError for ErrSetupMismatch", err)
		return nil
	}
	if strings.Contains(err.Error(), "price_month") || strings.Contains(err.Error(), "acct_") {
		t.Errorf("the message repeats a provider ID: %v", err)
	}
	var got []string
	for _, p := range invalid.Problems {
		got = append(got, string(p.Code)+" "+p.Path)
	}
	return got
}

func TestValidateReturnURL(t *testing.T) {
	tests := []struct {
		url        string
		test, live bool
	}{
		{"https://app.example/billing?from=checkout", true, true},
		{"http://localhost:5173/billing", true, false},
		{"http://127.0.0.1/billing", true, false},
		{"http://[::1]:8080/", true, false},
		{"http://app.example/billing", false, false},
		{"http://localhost.evil.example/", false, false},
		{"//app.example/billing", false, false},
		{"/billing", false, false},
		{"", false, false},
		{"https:///billing", false, false},
		{"https://user:secret@app.example/", false, false},
		{"javascript:alert(1)", false, false},
		{"https://app.example/\nbilling", false, false},
		{"https://app.example/" + strings.Repeat("a", 2048), false, false},
	}
	for _, test := range tests {
		for mode, want := range map[billing.Mode]bool{billing.ModeTest: test.test, billing.ModeLive: test.live} {
			err := billing.ValidateReturnURL(test.url, mode)
			if (err == nil) != want || err != nil && !errors.Is(err, billing.ErrUnconfigured) {
				t.Errorf("ValidateReturnURL(%.60q, %s) = %v, want valid = %t", test.url, mode, err, want)
			}
		}
	}
}
