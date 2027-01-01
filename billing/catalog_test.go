package billing_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
)

func TestParseCatalog_Valid(t *testing.T) {
	catalog := mustCatalog(t)

	if got := catalog.DefaultPlan().Key; got != "free" {
		t.Errorf("DefaultPlan = %q, want free", got)
	}
	if got := len(catalog.Plans()); got != 3 {
		t.Errorf("len(Plans) = %d, want 3", got)
	}
	offer, err := catalog.PurchasableOffer("pro-monthly-usd-v2")
	if err != nil {
		t.Fatalf("PurchasableOffer: %v", err)
	}
	want := billing.Offer{
		Key: "pro-monthly-usd-v2", Plan: "pro", AmountMinor: 1900, Currency: "USD",
		Interval: billing.IntervalMonth, PriceRef: "BILLING_PRICE_PRO_MONTHLY_V2",
	}
	if offer != want {
		t.Errorf("offer = %+v, want %+v", offer, want)
	}
}

func TestParseCatalog_FreeOnly(t *testing.T) {
	_, err := billing.ParseCatalog([]byte(`{"version":1,"default_plan":"free","plans":[{"key":"free","label":"Free"}]}`))
	if err != nil {
		t.Fatalf("a catalog without paid plans must be valid: %v", err)
	}
}

func TestCatalog_ArchivedOfferResolvesButCannotBeBought(t *testing.T) {
	catalog := mustCatalog(t)
	if _, ok := catalog.Offer("pro-monthly-usd-v1"); !ok {
		t.Error("an archived offer must still resolve")
	}
	if _, err := catalog.PurchasableOffer("pro-monthly-usd-v1"); !errors.Is(err, billing.ErrOfferArchived) {
		t.Errorf("error = %v, want ErrOfferArchived", err)
	}
	if _, err := catalog.PurchasableOffer("price_month_v2"); !errors.Is(err, billing.ErrUnknownOffer) {
		t.Errorf("a provider price ID must not select an offer: %v", err)
	}
}

// Each case changes one thing in the valid document.
func TestParseCatalog_Rejects(t *testing.T) {
	const monthly = `"amount_minor": 1900,`
	tests := []struct {
		name     string
		old, new string
		code     billing.ProblemCode
		path     string
	}{
		{"unsupported version", `"version": 1`, `"version": 2`, billing.CodeUnsupportedVersion, "version"},
		{"missing version", `"version": 1,`, ``, billing.CodeUnsupportedVersion, "version"},
		{"unknown default plan", `"default_plan": "free"`, `"default_plan": "basic"`, billing.CodeUnknownReference, "default_plan"},
		{"missing default plan", `"default_plan": "free",`, ``, billing.CodeUnknownReference, "default_plan"},
		{"archived default plan", `"label": "Free",`, `"label": "Free", "archived": true,`, billing.CodeArchivedReference, "default_plan"},
		{"second free plan", `"plans": [`, `"plans": [{"key": "trial", "label": "Trial"},`, billing.CodeMultipleFreePlans, "plans[0]"},
		{"duplicate plan", `"key": "legacy", "label"`, `"key": "pro", "label"`, billing.CodeDuplicate, "plans[2].key"},
		{"empty plan key", `"key": "legacy", "label"`, `"key": "", "label"`, billing.CodeInvalidKey, "plans[2].key"},
		{"uppercase plan key", `"key": "legacy", "label"`, `"key": "Legacy", "label"`, billing.CodeInvalidKey, "plans[2].key"},
		{"overlong plan key", `"key": "legacy", "label"`, `"key": "` + strings.Repeat("a", 65) + `", "label"`, billing.CodeInvalidKey, "plans[2].key"},
		{"empty label", `"label": "Pro"`, `"label": ""`, billing.CodeInvalidLabel, "plans[1].label"},
		{"padded label", `"label": "Pro"`, `"label": " Pro"`, billing.CodeInvalidLabel, "plans[1].label"},
		{"control character in label", `"label": "Pro"`, `"label": "Pr\u0000o"`, billing.CodeInvalidLabel, "plans[1].label"},
		{"lone surrogate in label", `"label": "Pro"`, `"label": "Pr\ud800o"`, billing.CodeInvalidLabel, "plans[1].label"},
		{"invalid feature", `"features": ["export"], "limits"`, `"features": ["Export!"], "limits"`, billing.CodeInvalidKey, "plans[1].features[0]"},
		{"duplicate feature", `"features": ["export"], "limits"`, `"features": ["export", "export"], "limits"`, billing.CodeDuplicate, "plans[1].features[1]"},
		{"negative limit", `"projects": 100`, `"projects": -1`, billing.CodeInvalidLimit, "plans[1].limits.projects"},
		{"limit beyond exact JSON numbers", `"projects": 100`, `"projects": 9007199254740992`, billing.CodeInvalidLimit, "plans[1].limits.projects"},
		{"invalid limit key", `"projects": 100`, `"-projects": 100`, billing.CodeInvalidKey, "plans[1].limits.-projects"},

		{"duplicate offer", `"key": "pro-annual-usd-v1"`, `"key": "pro-monthly-usd-v2"`, billing.CodeDuplicate, "offers[2].key"},
		{"invalid offer key", `"key": "pro-annual-usd-v1"`, `"key": "pro annual"`, billing.CodeInvalidKey, "offers[2].key"},
		{"offer for unknown plan", `"plan": "pro", "amount_minor": 1900,`, `"plan": "team", "amount_minor": 1900,`, billing.CodeUnknownReference, "offers[1].plan"},
		{"offer for the free plan", `"plan": "pro", "amount_minor": 1900,`, `"plan": "free", "amount_minor": 1900,`, billing.CodePaidDefaultPlan, "offers[1].plan"},
		{"active offer for archived plan", `"plan": "pro", "amount_minor": 1900,`, `"plan": "legacy", "amount_minor": 1900,`, billing.CodeArchivedReference, "offers[1].plan"},
		{"zero amount", monthly, `"amount_minor": 0,`, billing.CodeInvalidAmount, "offers[1].amount_minor"},
		{"missing amount", monthly, ``, billing.CodeInvalidAmount, "offers[1].amount_minor"},
		{"negative amount", monthly, `"amount_minor": -1900,`, billing.CodeInvalidAmount, "offers[1].amount_minor"},
		{"amount over 12 digits", monthly, `"amount_minor": 1000000000000,`, billing.CodeInvalidAmount, "offers[1].amount_minor"},
		{"unknown currency", monthly + "\n     " + `"currency": "USD"`, monthly + `"currency": "USX"`, billing.CodeInvalidCurrency, "offers[1].currency"},
		{"lowercase currency", monthly + "\n     " + `"currency": "USD"`, monthly + `"currency": "usd"`, billing.CodeInvalidCurrency, "offers[1].currency"},
		{"precious metal code", monthly + "\n     " + `"currency": "USD"`, monthly + `"currency": "XAU"`, billing.CodeInvalidCurrency, "offers[1].currency"},
		{"unsupported interval", `"interval": "year"`, `"interval": "week"`, billing.CodeInvalidInterval, "offers[2].interval"},
		{"raw price ID as reference", `"BILLING_PRICE_PRO_ANNUAL"`, `"price_1Abc"`, billing.CodeInvalidPriceRef, "offers[2].price_ref"},
		{"secret variable as reference", `"BILLING_PRICE_PRO_ANNUAL"`, `"BILLING_STRIPE_SECRET_KEY"`, billing.CodeInvalidPriceRef, "offers[2].price_ref"},
		{"duplicate reference", `"BILLING_PRICE_PRO_ANNUAL"`, `"BILLING_PRICE_PRO_MONTHLY_V2"`, billing.CodeDuplicate, "offers[2].price_ref"},

		{"unknown field", `"version": 1,`, `"version": 1, "trial_days": 7,`, billing.CodeInvalidJSON, ""},
		{"unknown nested field", monthly, monthly + `"price_id": "price_1",`, billing.CodeInvalidJSON, ""},
		{"duplicate field", monthly, monthly + `"amount_minor": 1,`, billing.CodeInvalidJSON, "offers[1].amount_minor"},
		{"duplicate limit", `"projects": 100`, `"projects": 100, "projects": 1`, billing.CodeInvalidJSON, "plans[1].limits.projects"},
		{"differently cased field", monthly, monthly + `"Amount_Minor": 1,`, billing.CodeInvalidJSON, "offers[1].Amount_Minor"},
		{"field that Unicode folds to a known one", `"interval": "year",`, `"interval": "year", "price_ref\u017f": "x",`, billing.CodeInvalidJSON, "offers[2].price_refſ"},
		{"null value", `"projects": 100`, `"projects": null`, billing.CodeInvalidJSON, "plans[1].limits.projects"},
		{"fractional amount", monthly, `"amount_minor": 19.5,`, billing.CodeInvalidJSON, ""},
		{"exponent amount", monthly, `"amount_minor": 1e3,`, billing.CodeInvalidJSON, ""},
		{"amount beyond int64", monthly, `"amount_minor": 9223372036854775808,`, billing.CodeInvalidJSON, ""},
		{"string amount", monthly, `"amount_minor": "1900",`, billing.CodeInvalidJSON, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Count(validCatalog, tt.old) != 1 {
				t.Fatalf("%q must occur exactly once in the fixture", tt.old)
			}
			_, err := billing.ParseCatalog([]byte(strings.Replace(validCatalog, tt.old, tt.new, 1)))
			wantProblem(t, err, billing.ErrInvalidCatalog, tt.code, tt.path)
		})
	}
}

func TestParseCatalog_RejectsMalformedDocuments(t *testing.T) {
	tests := map[string]string{
		"empty":            ``,
		"null":             `null`,
		"array":            `[]`,
		"truncated":        validCatalog[:len(validCatalog)-1],
		"trailing object":  validCatalog + `{}`,
		"trailing garbage": validCatalog + `x`,
		"invalid UTF-8":    strings.Replace(validCatalog, `"label": "Pro"`, "\"label\": \"Pr\xffo\"", 1),
		"deep nesting":     strings.Repeat(`[`, 100_000),
		"oversized":        validCatalog + strings.Repeat(" ", billing.MaxCatalogBytes),
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := billing.ParseCatalog([]byte(document)); !errors.Is(err, billing.ErrInvalidCatalog) {
				t.Fatalf("error = %v, want ErrInvalidCatalog", err)
			}
		})
	}
}

func TestNewCatalog_ReportsEveryProblem(t *testing.T) {
	_, err := billing.NewCatalog(billing.CatalogSpec{
		Version:     1,
		DefaultPlan: "free",
		Plans:       []billing.Plan{{Key: "free", Label: "Free"}, {Key: "pro"}},
		Offers:      []billing.Offer{{Key: "pro-v1", Plan: "pro", Interval: "day"}},
	})
	for path, code := range map[string]billing.ProblemCode{
		"plans[1].label":         billing.CodeInvalidLabel,
		"offers[0].amount_minor": billing.CodeInvalidAmount,
		"offers[0].currency":     billing.CodeInvalidCurrency,
		"offers[0].interval":     billing.CodeInvalidInterval,
		"offers[0].price_ref":    billing.CodeInvalidPriceRef,
	} {
		wantProblem(t, err, billing.ErrInvalidCatalog, code, path)
	}
}

func TestCatalog_IsImmutable(t *testing.T) {
	spec := billing.CatalogSpec{
		Version:     1,
		DefaultPlan: "free",
		Plans: []billing.Plan{{
			Key: "free", Label: "Free",
			Features: []billing.FeatureKey{"read"}, Limits: map[billing.LimitKey]int64{"projects": 3},
		}},
	}
	catalog, err := billing.NewCatalog(spec)
	if err != nil {
		t.Fatal(err)
	}
	// Written out: a value read from the catalog could share the memory under test.
	want := billing.Plan{
		Key: "free", Label: "Free",
		Features: []billing.FeatureKey{"read"}, Limits: map[billing.LimitKey]int64{"projects": 3},
	}

	spec.Plans[0].Features[0] = "export"
	spec.Plans[0].Limits["projects"] = 1000
	plan := catalog.DefaultPlan()
	plan.Features[0] = "export"
	plan.Limits["projects"] = 1000
	plans := catalog.Plans()
	plans[0].Features[0] = "export"
	plans[0].Limits["projects"] = 1000
	limits := catalog.Entitlements(billing.Access{}, observedAt).Limits()
	limits["projects"] = 1000

	if got := catalog.DefaultPlan(); !reflect.DeepEqual(got, want) {
		t.Errorf("catalog changed through a returned value: %+v, want %+v", got, want)
	}
}

func TestCurrency_MinorUnits(t *testing.T) {
	for currency, want := range map[billing.Currency]int{"USD": 2, "JPY": 0, "KWD": 3, "ISK": 0} {
		if got, ok := currency.MinorUnits(); !ok || got != want {
			t.Errorf("%s.MinorUnits() = %d, %t, want %d", currency, got, ok, want)
		}
	}
	if _, ok := billing.Currency("XXX").MinorUnits(); ok {
		t.Error("XXX must not be a supported currency")
	}
}

// Whatever ParseCatalog accepts must survive a round trip unchanged.
func FuzzParseCatalog(f *testing.F) {
	f.Add([]byte(validCatalog))
	f.Add([]byte(`{"version":1,"default_plan":"free","plans":[{"key":"free","label":"Free"}]}`))
	f.Fuzz(func(t *testing.T, document []byte) {
		catalog, err := billing.ParseCatalog(document)
		if err != nil {
			if !errors.Is(err, billing.ErrInvalidCatalog) {
				t.Fatalf("unclassified error: %v", err)
			}
			return
		}
		encoded, err := json.Marshal(billing.CatalogSpec{
			Version: billing.CatalogVersion, DefaultPlan: catalog.DefaultPlan().Key,
			Plans: catalog.Plans(), Offers: catalog.Offers(),
		})
		if err != nil {
			t.Fatal(err)
		}
		again, err := billing.ParseCatalog(encoded)
		if err != nil {
			t.Fatalf("round trip: %v\n%s", err, encoded)
		}
		if !reflect.DeepEqual(again.Plans(), catalog.Plans()) || !reflect.DeepEqual(again.Offers(), catalog.Offers()) {
			t.Fatalf("round trip changed the catalog: %s", encoded)
		}
	})
}
