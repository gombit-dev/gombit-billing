package gormstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

func TestActivation_LatestCheckDecides(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
		record := func(fingerprint string, verified bool, at time.Time) {
			t.Helper()
			if err := e.store.RecordActivation(ctx, billing.ActivationCheck{
				Fingerprint: fingerprint, Verified: verified, CheckedAt: at, Actor: "operator:7",
			}); err != nil {
				t.Fatal(err)
			}
		}
		want := func(fingerprint string, want bool, when string) {
			t.Helper()
			if got := must[bool](t)(e.store.Activated(ctx, fingerprint)); got != want {
				t.Errorf("%s: Activated = %t, want %t", when, got, want)
			}
		}
		want(first, false, "never checked")
		record(first, true, start)
		want(first, true, "verified")
		want(second, false, "another configuration")
		// Two versions of the application can run at once during a deployment.
		record(second, true, start.Add(time.Minute))
		want(first, true, "after another configuration was verified")

		// A slow check that started earlier does not undo a later one.
		record(first, false, start.Add(3*time.Minute))
		record(first, true, start.Add(2*time.Minute))
		want(first, false, "after an older success arrived late")
		record(first, true, start.Add(3*time.Minute))
		want(first, false, "success and failure at the same time")
		record(first, true, start.Add(4*time.Minute))
		want(first, true, "verified again")

		if got := rows[gormstore.Activation](t, e, "id"); len(got) != 6 {
			t.Errorf("%d checks were kept, want all 6", len(got))
		}
		other := e.namespace
		other.Mode = billing.ModeLive
		if must[bool](t)(e.newStore(t, other).Activated(ctx, first)) {
			t.Error("live mode is activated by a check in test mode")
		}
	})
}

func TestRecordActivation_RefusesInvalidChecks(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		valid := billing.ActivationCheck{Fingerprint: strings.Repeat("a", 64), Verified: true, CheckedAt: start}
		for name, change := range map[string]func(*billing.ActivationCheck){
			"no fingerprint":   func(c *billing.ActivationCheck) { c.Fingerprint = "" },
			"long fingerprint": func(c *billing.ActivationCheck) { c.Fingerprint += "a" },
			"no time":          func(c *billing.ActivationCheck) { c.CheckedAt = time.Time{} },
			"actor":            func(c *billing.ActivationCheck) { c.Actor = "two words" },
		} {
			check := valid
			change(&check)
			if err := e.store.RecordActivation(ctx, check); !errors.Is(err, billing.ErrInvalidRequest) {
				t.Errorf("%s: %v, want ErrInvalidRequest", name, err)
			}
		}
		if err := e.store.RecordActivation(ctx, valid); err != nil {
			t.Fatal(err)
		}
		if got := rows[gormstore.Activation](t, e, "id"); len(got) != 1 || got[0].Actor != "system" {
			t.Errorf("activations = %+v", got)
		}
	})
}

// The whole path: catalog, provider, service and a real database.
func TestService_ActivatesAgainstADatabase(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, e env) {
		catalog, err := billing.ParseCatalog([]byte(`{"version": 1, "default_plan": "free",
			"plans": [{"key": "free", "label": "Free"}, {"key": "pro", "label": "Pro"}],
			"offers": [{"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 1900, "currency": "USD",
				"interval": "month", "price_ref": "BILLING_PRICE_PRO"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		bindings, err := billing.NewBindings(e.namespace, catalog, []billing.OfferBinding{{Offer: "pro-monthly-usd-v1", PriceID: "price_1"}})
		if err != nil {
			t.Fatal(err)
		}
		provider := billingtest.NewProvider(e.clock)
		setup := billing.ProviderSetup{
			Account: e.namespace.Account, Mode: e.namespace.Mode,
			Prices: []billing.ProviderPrice{{ID: "price_1", Active: true, AmountMinor: 1900, Currency: "USD", Interval: billing.IntervalMonth}},
			Portal: billing.ProviderPortal{Active: true, CancelAtPeriodEnd: true},
		}
		provider.SetSetup(setup)
		service, err := billing.New(billing.Config{
			Bindings: bindings, Provider: provider, Store: e.store, Clock: e.clock, PortalReturnURL: "https://app.example/billing",
			CheckoutSuccessURL: "https://app.example/done", CheckoutCancelURL: "https://app.example/plans",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.Portal(ctx, user); !errors.Is(err, billing.ErrNotActivated) {
			t.Errorf("Portal before activation: %v", err)
		}
		if err := service.Activate(ctx, "operator:7"); err != nil {
			t.Fatal(err)
		}
		if got := must[[]billing.OfferBinding](t)(e.store.OfferBindings(ctx)); len(got) != 1 {
			t.Errorf("recorded offers = %v", got)
		}
		if _, err := service.Portal(ctx, user); !errors.Is(err, billing.ErrNotFound) {
			t.Errorf("Portal without a customer: %v", err)
		}

		e.clock.Advance(time.Hour)
		setup.Prices[0].AmountMinor = 2900
		provider.SetSetup(setup)
		if err := service.Activate(ctx, "operator:7"); !errors.Is(err, billing.ErrSetupMismatch) {
			t.Errorf("Activate = %v, want ErrSetupMismatch", err)
		}
		if err := service.CheckActivation(ctx); !errors.Is(err, billing.ErrNotActivated) {
			t.Errorf("CheckActivation = %v, want ErrNotActivated", err)
		}
	})
}

// A sold offer keeps its price: with another one, its subscribers would lose their plan.
func TestActivate_SoldOfferWithAnotherPrice(t *testing.T) {
	forEachShop(t, func(t *testing.T, s *shop) {
		bindings := must[*billing.Bindings](t)(billing.NewBindings(s.namespace, s.config.Bindings.Catalog(), []billing.OfferBinding{
			{Offer: monthly, PriceID: "price_new"}, {Offer: annual, PriceID: "price_year"}, {Offer: retired, PriceID: "price_old"},
		}))
		setup := must[billing.ProviderSetup](t)(s.provider.Inspect(ctx, nil))
		setup.Prices = []billing.ProviderPrice{
			{ID: "price_new", Active: true, AmountMinor: 1900, Currency: "USD", Interval: billing.IntervalMonth},
			{ID: "price_year", Active: true, AmountMinor: 19000, Currency: "USD", Interval: billing.IntervalYear},
			{ID: "price_old", AmountMinor: 900, Currency: "USD", Interval: billing.IntervalMonth},
		}
		s.provider.SetSetup(setup)
		changed := s.process(t, func(c *billing.Config) { c.Bindings = bindings })
		for name, err := range map[string]error{"CheckSetup": changed.CheckSetup(ctx), "Activate": changed.Activate(ctx, "operator:7")} {
			if !errors.Is(err, billing.ErrSetupMismatch) || !strings.Contains(err.Error(), "another price") {
				t.Errorf("%s = %v, want a mismatch", name, err)
			}
		}
	})
}
