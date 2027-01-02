package stripe_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
)

func priceObject(t testing.TB) object {
	return official(t, "price").with(object{
		"custom_unit_amount": nil, "transform_quantity": nil, "currency_options": object{"usd": object{"unit_amount": 2000}},
	})
}

func portalObject(t testing.TB) object {
	return official(t, "portal_configuration").with(object{
		"livemode":                               false,
		"features.payment_method_update.enabled": true,
		"features.payment_method_update.payment_method_configuration": "pmc_1",
		"features.subscription_cancel.enabled":                        true,
		"features.subscription_update.enabled":                        true,
		"features.subscription_update.default_allowed_updates":        []string{"price"},
		"features.subscription_update.proration_behavior":             "always_invoice",
		"features.subscription_update.products": []object{{
			"product": "prod_1", "prices": []string{"price_1"}, "adjustable_quantity": object{"enabled": false}}},
	})
}

// validAccount scripts an account that passes every check.
func validAccount(t testing.TB, a *api) {
	a.on("GET /v1/account", 200, official(t, "account").with(object{"id": "acct_1"}))
	a.on("GET /v1/prices/price_1", 200, priceObject(t))
	a.on("GET /v1/billing_portal/configurations/bpc_1", 200, portalObject(t))
	a.on("GET /v1/payment_method_configurations/pmc_1", 200, official(t, "payment_method_configuration"))
}

func validSetup() billing.ProviderSetup {
	return billing.ProviderSetup{
		Account: "acct_1", Mode: billing.ModeTest,
		Prices: []billing.ProviderPrice{{
			ID: "price_1", Active: true, AmountMinor: 2000, Currency: "USD", Interval: billing.IntervalMonth,
		}},
		Portal: billing.ProviderPortal{Active: true, CancelAtPeriodEnd: true, SwitchPrices: []string{"price_1"}},
	}
}

func TestInspect(t *testing.T) {
	a, p := newAPI(t)
	validAccount(t, a)
	got, err := p.Inspect(ctx, []string{"price_1"})
	if err != nil || !reflect.DeepEqual(got, validSetup()) {
		t.Fatalf("Inspect = %+v, %v", got, err)
	}
	if err := bindings(t).Verify(got); err != nil {
		t.Errorf("Verify: %v", err)
	}
	for _, r := range a.requests {
		if r.Method != "GET" {
			t.Errorf("inspecting sent %s %s", r.Method, r.Path)
		}
	}
	expand := map[string][]string{}
	for _, r := range a.requests {
		expand[r.Path] = []string{r.Form.Get("expand[0]"), r.Form.Get("expand[1]")}
	}
	if want := []string{"product", "currency_options"}; !reflect.DeepEqual(expand["/v1/prices/price_1"], want) {
		t.Errorf("price expands %v, want %v", expand["/v1/prices/price_1"], want)
	}
	if got := expand["/v1/billing_portal/configurations/bpc_1"][0]; got != "features.subscription_update.products" {
		t.Errorf("Portal expands %q: without it Stripe leaves the products out", got)
	}
}

func TestInspect_Prices(t *testing.T) {
	tests := map[string]struct {
		fields object
		change func(*billing.ProviderPrice)
	}{
		"inactive":         {object{"active": false}, func(p *billing.ProviderPrice) { p.Active = false }},
		"product archived": {object{"product.active": false}, func(p *billing.ProviderPrice) { p.Active = false }},
		"product unknown":  {object{"product": "prod_1"}, func(p *billing.ProviderPrice) { p.Active = false }},
		"yearly":           {object{"recurring.interval": "year"}, func(p *billing.ProviderPrice) { p.Interval = billing.IntervalYear }},
		"weekly":           {object{"recurring.interval": "week"}, func(p *billing.ProviderPrice) { p.Interval = "week" }},
		"quarterly":        {object{"recurring.interval_count": 3}, func(p *billing.ProviderPrice) { p.Unsupported = []string{"interval_count"} }},
		"metered":          {object{"recurring.usage_type": "metered"}, func(p *billing.ProviderPrice) { p.Unsupported = []string{"usage_type"} }},
		"one time": {object{"type": "one_time", "recurring": nil}, func(p *billing.ProviderPrice) {
			p.Interval, p.Unsupported = "", []string{"type"}
		}},
		"tiered": {object{"billing_scheme": "tiered", "unit_amount": nil, "unit_amount_decimal": nil}, func(p *billing.ProviderPrice) {
			p.AmountMinor, p.Unsupported = 0, []string{"billing_scheme"}
		}},
		"customer decides": {object{"custom_unit_amount": object{"minimum": 1}, "unit_amount": nil, "unit_amount_decimal": nil}, func(p *billing.ProviderPrice) {
			p.AmountMinor, p.Unsupported = 0, []string{"custom_unit_amount"}
		}},
		"packages": {object{"transform_quantity": object{"divide_by": 5, "round": "up"}}, func(p *billing.ProviderPrice) { p.Unsupported = []string{"transform_quantity"} }},
		"fraction of a cent": {object{"unit_amount": nil, "unit_amount_decimal": "1999.5"}, func(p *billing.ProviderPrice) {
			p.AmountMinor, p.Unsupported = 0, []string{"unit_amount_decimal"}
		}},
		"other prices abroad": {object{"currency_options": object{"usd": object{}, "eur": object{}}}, func(p *billing.ProviderPrice) { p.Unsupported = []string{"currency_options"} }},
		"yen":                 {object{"currency": "jpy"}, func(p *billing.ProviderPrice) { p.Currency = "JPY" }},
		"krona":               {object{"currency": "isk"}, func(p *billing.ProviderPrice) { p.Currency, p.AmountMinor = "ISK", 20 }},
		"shilling":            {object{"currency": "ugx"}, func(p *billing.ProviderPrice) { p.Currency, p.AmountMinor = "UGX", 20 }},
		"ariary":              {object{"currency": "mga"}, func(p *billing.ProviderPrice) { p.Currency, p.AmountMinor = "MGA", 200000 }},
		"fraction of a krona": {object{"currency": "isk", "unit_amount": 2050, "unit_amount_decimal": "2050"}, func(p *billing.ProviderPrice) {
			p.Currency, p.AmountMinor, p.Unsupported = "ISK", 0, []string{"currency"}
		}},
		"currency with unknown units": {object{"currency": "kwd"}, func(p *billing.ProviderPrice) {
			p.Currency, p.AmountMinor, p.Unsupported = "KWD", 0, []string{"currency"}
		}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, p := newAPI(t)
			validAccount(t, a)
			a.on("GET /v1/prices/price_1", 200, priceObject(t).with(test.fields))
			want := validSetup()
			test.change(&want.Prices[0])
			if got, err := p.Inspect(ctx, []string{"price_1"}); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("Inspect = %+v, %v\nwant %+v", got, err, want)
			}
		})
	}
}

func TestInspect_Portal(t *testing.T) {
	unsupported := func(reasons ...string) func(*billing.ProviderPortal) {
		return func(p *billing.ProviderPortal) { p.Unsupported = reasons }
	}
	tests := map[string]struct {
		fields object
		change func(*billing.ProviderPortal)
	}{
		"inactive":              {object{"active": false}, func(p *billing.ProviderPortal) { p.Active = false }},
		"no cancellation":       {object{"features.subscription_cancel.enabled": false}, func(p *billing.ProviderPortal) { p.CancelAtPeriodEnd = false }},
		"cancels at once":       {object{"features.subscription_cancel.mode": "immediately"}, func(p *billing.ProviderPortal) { p.CancelAtPeriodEnd = false }},
		"no switching":          {object{"features.subscription_update.enabled": false}, func(p *billing.ProviderPortal) { p.SwitchPrices = nil }},
		"upgrade before paying": {object{"features.subscription_update.proration_behavior": "create_prorations"}, unsupported("proration_behavior")},
		"free upgrade":          {object{"features.subscription_update.proration_behavior": "none"}, unsupported("proration_behavior")},
		"seats":                 {object{"features.subscription_update.default_allowed_updates": []string{"price", "quantity"}}, unsupported("default_allowed_updates")},
		"promotion codes":       {object{"features.subscription_update.default_allowed_updates": []string{"promotion_code"}}, unsupported("default_allowed_updates")},
		"adjustable quantity": {object{"features.subscription_update.products": []object{{
			"product": "prod_1", "prices": []string{"price_1"}, "adjustable_quantity": object{"enabled": true}}}}, unsupported("adjustable_quantity")},
		"products left out": {object{"features.subscription_update.products": nil}, func(p *billing.ProviderPortal) {
			p.SwitchPrices, p.Unsupported = nil, []string{"products"}
		}},
		"keeps trials":                 {object{"features.subscription_update.trial_update_behavior": "continue_trial"}, unsupported("trial_update_behavior")},
		"pause":                        {object{"features.subscription_pause": object{"enabled": true}}, unsupported("subscription_pause")},
		"any payment method":           {object{"features.payment_method_update.payment_method_configuration": nil}, unsupported("payment_method_update")},
		"payment method update is off": {object{"features.payment_method_update.enabled": false}, func(*billing.ProviderPortal) {}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, p := newAPI(t)
			validAccount(t, a)
			a.on("GET /v1/billing_portal/configurations/bpc_1", 200, portalObject(t).with(test.fields))
			want := validSetup()
			test.change(&want.Portal)
			if got, err := p.Inspect(ctx, []string{"price_1"}); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("Inspect = %+v, %v\nwant %+v", got, err, want)
			}
		})
	}

	// A customer who switched to one of these would pay and lose access.
	for _, method := range []string{"link", "sepa_debit", "paypal", "a_method_of_the_future"} {
		a, p := newAPI(t)
		validAccount(t, a)
		a.on("GET /v1/payment_method_configurations/pmc_1", 200,
			official(t, "payment_method_configuration").with(object{method: object{"available": true}}))
		got, err := p.Inspect(ctx, []string{"price_1"})
		if err != nil || !reflect.DeepEqual(got.Portal.Unsupported, []string{"payment_method_update"}) {
			t.Errorf("%s: Portal = %+v, %v", method, got.Portal, err)
		}
	}
	a, p := newAPI(t)
	validAccount(t, a)
	a.on("GET /v1/payment_method_configurations/pmc_1", 200,
		official(t, "payment_method_configuration").with(object{"card": object{"available": false}}))
	got, err := p.Inspect(ctx, []string{"price_1"})
	if err != nil || !reflect.DeepEqual(got.Portal.Unsupported, []string{"payment_method_update"}) {
		t.Errorf("no cards: Portal = %+v, %v", got.Portal, err)
	}
}

func TestInspect_MissingObjectsAreReported(t *testing.T) {
	a, p := newAPI(t)
	validAccount(t, a)
	missing := failure("invalid_request_error", "resource_missing")
	a.on("GET /v1/prices/price_1", 404, missing)
	a.on("GET /v1/billing_portal/configurations/bpc_1", 404, missing)
	got, err := p.Inspect(ctx, []string{"price_1"})
	if want := (billing.ProviderSetup{Account: "acct_1", Mode: billing.ModeTest}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Inspect = %+v, %v, want %+v", got, err, want)
	}
}

func TestInspect_FailuresAreNotResults(t *testing.T) {
	routes := []string{
		"GET /v1/account", "GET /v1/prices/price_1",
		"GET /v1/billing_portal/configurations/bpc_1", "GET /v1/payment_method_configurations/pmc_1",
	}
	for _, route := range routes {
		for status, want := range map[int]billing.ProviderErrorKind{
			500: billing.ProviderUnavailable, 429: billing.ProviderRateLimited, 403: billing.ProviderMisconfigured,
		} {
			a, p := newAPI(t)
			validAccount(t, a)
			a.on(route, status, failure("api_error", ""))
			got, err := p.Inspect(ctx, []string{"price_1"})
			if wantKind(t, err, want); !reflect.DeepEqual(got, billing.ProviderSetup{}) {
				t.Errorf("%s: a partial setup was returned: %+v", route, got)
			}
		}
	}
	// A test key only ever sees test objects. Anything else is not to be trusted.
	for route, body := range map[string]object{
		routes[1]: priceObject(t).with(object{"livemode": true}),
		routes[2]: portalObject(t).with(object{"livemode": true}),
		routes[3]: official(t, "payment_method_configuration").with(object{"livemode": true}),
	} {
		a, p := newAPI(t)
		validAccount(t, a)
		a.on(route, 200, body)
		_, err := p.Inspect(ctx, []string{"price_1"})
		wantKind(t, err, billing.ProviderMisconfigured)
	}
	for route, body := range map[string]object{
		routes[1]: priceObject(t).with(object{"id": "price_2"}),
		routes[2]: portalObject(t).with(object{"id": "bpc_2"}),
		routes[3]: official(t, "payment_method_configuration").with(object{"id": "pmc_2"}),
	} {
		a, p := newAPI(t)
		validAccount(t, a)
		a.on(route, 200, body)
		_, err := p.Inspect(ctx, []string{"price_1"})
		if wantKind(t, err, billing.ProviderUnavailable); !errors.Is(err, billing.ErrUnavailable) {
			t.Errorf("%s: another object: %v, want ErrUnavailable", route, err)
		}
	}
}

// Without this permission Billing could sell, and would never see that anybody has paid.
func TestInspect_NeedsInvoices(t *testing.T) {
	a, p := newAPI(t)
	validAccount(t, a)
	a.on("GET /v1/invoices", 403, failure("invalid_request_error", ""))
	_, err := p.Inspect(ctx, []string{"price_1"})
	wantKind(t, err, billing.ProviderMisconfigured)
}
