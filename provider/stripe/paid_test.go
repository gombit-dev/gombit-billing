package stripe_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
)

// charge is the line of an invoice for one period of sub_1.
func charge(t testing.TB, price string, from, until time.Time) object {
	t.Helper()
	lines := official(t, "invoice")["lines"].(map[string]any)["data"].([]any)
	return object(lines[0].(map[string]any)).with(object{
		"amount": 2000, "period": object{"start": from.Unix(), "end": until.Unix()},
		"pricing": object{"type": "price_details", "price_details": object{"price": price, "product": "prod_1"}},
		"parent": object{"type": "subscription_item_details", "subscription_item_details": object{
			"subscription": "sub_1", "subscription_item": "si_1", "proration": false,
		}},
	})
}

// invoiceItem is a line that Stripe made from an invoice item, as it does for a switch in the
// classic billing mode, and for fees that somebody adds.
func invoiceItem(line object, proration bool) object {
	return line.with(object{"parent": object{"type": "invoice_item_details", "invoice_item_details": object{
		"invoice_item": "ii_1", "subscription": "sub_1", "proration": proration,
	}}})
}

func settled(t testing.TB, lines ...object) object {
	t.Helper()
	return official(t, "invoice").with(object{"status": "paid", "attempted": true, "lines": items(lines...)})
}

func TestSubscriptions_Paid(t *testing.T) {
	before := periodStart.Add(-30 * 24 * time.Hour)
	line := func(price string) object { return charge(t, price, periodStart, periodEnd) }
	last := settled(t, charge(t, "price_1", before, periodStart))
	// What a switch invoices: a credit for the rest of the old price, and a charge for the new one.
	rest := func(price string) object { return charge(t, price, observedAt, periodEnd) }
	switched := func(from, to string) object {
		return settled(t, rest(from).with(object{"amount": -700}), rest(to))
	}
	tests := map[string]struct {
		invoices []object
		want     billing.PaidPeriod
	}{
		"this period":             {[]object{settled(t, line("price_1")), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		"only the last period":    {[]object{last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"nothing":                 {nil, billing.PaidPeriod{}},
		"an unpaid one is listed": {[]object{settled(t, line("price_1")).with(object{"status": "open"}), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"switch": {
			[]object{switched("price_0", "price_1"), settled(t, line("price_0")), last},
			billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		"switch in the classic billing mode": {
			[]object{settled(t, invoiceItem(rest("price_0").with(object{"amount": -700}), true), invoiceItem(rest("price_1"), true)), settled(t, line("price_0"))},
			billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		"two switches": {
			[]object{switched("price_2", "price_1"), switched("price_0", "price_2"), settled(t, line("price_0"))},
			billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		"two switches on one invoice": {
			[]object{settled(t, rest("price_0").with(object{"amount": -700}), rest("price_2"), rest("price_2").with(object{"amount": -900}), rest("price_1")),
				settled(t, line("price_0"))},
			billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		// Stripe credits what it has invoiced, whether that was paid or not.
		"switch before the renewal is paid": {
			[]object{switched("price_0", "price_1"), settled(t, charge(t, "price_0", before, periodStart))},
			billing.PaidPeriod{PriceID: "price_0", Through: periodStart}},
		"switch after a switch that was not paid": {
			[]object{switched("price_2", "price_1"), settled(t, line("price_0"))},
			billing.PaidPeriod{PriceID: "price_0", Through: periodEnd}},
		"switch without any payment before": {[]object{switched("price_0", "price_1")}, billing.PaidPeriod{}},
		"switch that is not paid":           {[]object{settled(t, line("price_0"))}, billing.PaidPeriod{PriceID: "price_0", Through: periodEnd}},
		"two charges, in any order": {
			[]object{settled(t, line("price_1"), charge(t, "price_0", periodStart, periodEnd.Add(time.Hour)), line("price_2"))},
			billing.PaidPeriod{PriceID: "price_1", Through: periodEnd}},
		"only a credit":     {[]object{settled(t, line("price_1").with(object{"amount": -700})), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"a fee":             {[]object{settled(t, invoiceItem(line("price_1"), false)), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"no service period": {[]object{settled(t, charge(t, "price_1", periodEnd, periodEnd)), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"no price":          {[]object{settled(t, line("price_1").with(object{"pricing": nil})), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"no parent":         {[]object{settled(t, line("price_1").with(object{"parent": nil})), last}, billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
		"another subscription": {
			[]object{settled(t, line("price_1").with(object{"parent.subscription_item_details.subscription": "sub_2"})), last},
			billing.PaidPeriod{PriceID: "price_1", Through: periodStart}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, p := newAPI(t)
			a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t)))
			a.on("GET /v1/invoices", 200, list(false, test.invoices...))
			got, err := p.Subscriptions(ctx, "cus_1")
			if err != nil || len(got.Items) != 1 || got.Items[0].Items[0].Paid != test.want {
				t.Errorf("Subscriptions = %+v, %v, want %+v", got, err, test.want)
			}
			if form := a.last().Form; form.Get("subscription") != "sub_1" || form.Get("status") != "paid" {
				t.Errorf("parameters = %v", form)
			}
		})
	}
}

// The invoice contains only its first lines. The one that counts may not be among them.
func TestSubscriptions_PaidOnALaterLine(t *testing.T) {
	a, p := newAPI(t)
	a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t)))
	a.on("GET /v1/invoices", 200, list(false, settled(t, invoiceItem(charge(t, "price_9", periodStart, periodEnd), false)).
		with(object{"lines.has_more": true})))
	a.on("GET /v1/invoices/in_1/lines", 200, list(false, charge(t, "price_1", periodStart, periodEnd)))
	got, err := p.Subscriptions(ctx, "cus_1")
	if err != nil || !got.Items[0].Items[0].Paid.Through.Equal(periodEnd) {
		t.Errorf("Subscriptions = %+v, %v", got, err)
	}
	a.on("GET /v1/invoices/in_1/lines", 500, failure("api_error", ""))
	_, err = p.Subscriptions(ctx, "cus_1")
	wantKind(t, err, billing.ProviderUnavailable)
}

// Not knowing whether it was paid is an error. It must not end a paying customer's access.
func TestSubscriptions_PaidIsNotKnown(t *testing.T) {
	a, p := newAPI(t)
	a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t)))
	for name, answer := range map[string]struct {
		status int
		body   any
		want   billing.ProviderErrorKind
	}{
		"outage":        {500, failure("api_error", ""), billing.ProviderUnavailable},
		"no answer":     {0, errors.New("connection reset"), billing.ProviderUnavailable},
		"no permission": {403, failure("invalid_request_error", ""), billing.ProviderMisconfigured},
		"not a list":    {200, `{}`, billing.ProviderUnavailable},
		"endless":       {200, list(true, settled(t)), billing.ProviderUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			a.on("GET /v1/invoices", answer.status, answer.body)
			got, err := p.Subscriptions(ctx, "cus_1")
			if wantKind(t, err, answer.want); got.Complete || got.Items != nil {
				t.Errorf("Subscriptions = %+v, want nothing", got)
			}
		})
	}
}

// Nothing but an active subscription can grant a plan, so the others cost no request.
func TestSubscriptions_PaidIsOnlyAskedIfItMatters(t *testing.T) {
	a, p := newAPI(t)
	for _, status := range []string{"past_due", "canceled", "incomplete", "trialing", "unpaid", "paused"} {
		a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t).with(object{"status": status})))
		if _, err := p.Subscriptions(ctx, "cus_1"); err != nil {
			t.Fatal(err)
		}
		if got := a.last().Path; got != "/v1/subscriptions" {
			t.Errorf("%s: asked for %s", status, got)
		}
	}
}

func TestSubscriptions_LatestInvoice(t *testing.T) {
	a, p := newAPI(t)
	for name, test := range map[string]struct {
		invoice any
		want    billing.InvoiceState
	}{
		"paid":              {object{"status": "paid", "attempted": true}, billing.InvoicePaid},
		"draft":             {object{"status": "draft", "attempted": false}, billing.InvoicePending},
		"about to charge":   {object{"status": "open", "attempted": false}, billing.InvoicePending},
		"failed":            {object{"status": "open", "attempted": true}, billing.InvoiceFailed},
		"failed as a draft": {object{"status": "draft", "attempted": true}, billing.InvoiceFailed},
		"written off":       {object{"status": "uncollectible", "attempted": true}, billing.InvoiceFailed},
		"voided":            {object{"status": "void", "attempted": false}, billing.InvoiceFailed},
		"new status":        {object{"status": "frozen"}, ""},
		"none":              {nil, ""},
		"not expanded":      {"in_1", ""},
	} {
		a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t).with(object{"latest_invoice": test.invoice})))
		got, err := p.Subscriptions(ctx, "cus_1")
		if err != nil || got.Items[0].LatestInvoice != test.want {
			t.Errorf("%s: Subscriptions = %+v, %v, want %q", name, got, err, test.want)
		}
	}
}

// The whole renewal as Stripe shows it, from one paid period to the next.
func TestSubscriptions_Renewal(t *testing.T) {
	a, p := newAPI(t)
	next := periodEnd.Add(30 * 24 * time.Hour)
	old, renewed := charge(t, "price_1", periodStart, periodEnd), charge(t, "price_1", periodEnd, next)
	for i, step := range []struct {
		status, invoice string
		attempted       bool
		paid            []object
		after           time.Duration
		want            billing.AccessReason
	}{
		{"active", "draft", false, []object{settled(t, old)}, time.Minute, billing.ReasonRenewalPending},
		{"active", "open", false, []object{settled(t, old)}, time.Hour, billing.ReasonRenewalPending},
		{"active", "paid", true, []object{settled(t, renewed), settled(t, old)}, time.Hour, billing.ReasonActive},
		{"past_due", "open", true, []object{settled(t, old)}, time.Hour, billing.ReasonDelinquent},
		{"active", "uncollectible", true, []object{settled(t, old)}, time.Hour, billing.ReasonPeriodElapsed},
		{"active", "void", false, []object{settled(t, old)}, time.Hour, billing.ReasonPeriodElapsed},
	} {
		a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t).with(object{
			"status": step.status, "latest_invoice": object{"id": "in_2", "object": "invoice", "status": step.invoice, "attempted": step.attempted},
			"items": items(item(t).with(object{"current_period_start": periodEnd.Unix(), "current_period_end": next.Unix()})),
		})))
		a.on("GET /v1/invoices", 200, list(false, step.paid...))
		got, err := p.Subscriptions(ctx, "cus_1")
		if err != nil {
			t.Fatal(err)
		}
		access, err := billing.Evaluate(bindings(t), billing.Observation{
			Namespace: namespace, CustomerID: "cus_1", ObservedAt: periodEnd.Add(step.after), Subscriptions: got,
		})
		if err != nil || access.Reason != step.want {
			t.Errorf("step %s: Evaluate = %+v, %v, want %s", strconv.Itoa(i), access, err, step.want)
		}
	}
}
