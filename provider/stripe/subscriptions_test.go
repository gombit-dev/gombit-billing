package stripe_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

var (
	observedAt  = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	periodStart = observedAt.Add(-10 * 24 * time.Hour)
	periodEnd   = observedAt.Add(20 * 24 * time.Hour)
)

func item(t testing.TB) object {
	t.Helper()
	items := official(t, "subscription")["items"].(map[string]any)["data"].([]any)
	return object(items[0].(map[string]any)).with(object{
		"current_period_start": periodStart.Unix(), "current_period_end": periodEnd.Unix(), "current_trial": nil, "price.id": "price_1", "quantity": 1,
	})
}

func items(objects ...object) object {
	return object{"object": "list", "has_more": false, "data": objects}
}

// paidSubscription is a subscription that Checkout creates and the policy accepts.
func paidSubscription(t testing.TB) object {
	t.Helper()
	return official(t, "subscription").with(object{
		"id": "sub_1", "cancel_at": nil, "cancel_at_period_end": false, "pause_collection": nil, "trial_end": nil,
		"trial_start": nil, "customer.id": "cus_1", "customer.invoice_settings.default_payment_method": nil,
		"items": items(item(t)), "latest_invoice": official(t, "invoice").with(object{"status": "paid", "attempted": true}),
	})
}

func TestSubscriptions_Normalization(t *testing.T) {
	base := billing.Subscription{
		ID: "sub_1", CustomerID: "cus_1", Mode: billing.ModeTest, Status: billing.StatusActive,
		Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard, LatestInvoice: billing.InvoicePaid,
		Items: []billing.SubscriptionItem{billingtest.PaidItem("price_1", periodStart, periodEnd)},
	}
	card := object{"id": "pm_1", "object": "payment_method", "type": "card"}
	bank := object{"id": "pm_2", "object": "payment_method", "type": "sepa_debit"}
	tests := map[string]struct {
		fields object
		change func(*billing.Subscription)
		reason billing.AccessReason
	}{
		"paid by card":           {nil, func(*billing.Subscription) {}, billing.ReasonActive},
		"customer's card":        {object{"default_payment_method": nil, "customer.invoice_settings.default_payment_method": card}, func(*billing.Subscription) {}, billing.ReasonActive},
		"own method comes first": {object{"default_payment_method": bank, "customer.invoice_settings.default_payment_method": card}, func(s *billing.Subscription) { s.Payment = billing.PaymentOther }, billing.ReasonUnsupportedBilling},
		"bank debit":             {object{"default_payment_method": bank}, func(s *billing.Subscription) { s.Payment = billing.PaymentOther }, billing.ReasonUnsupportedBilling},
		"Link":                   {object{"default_payment_method.type": "link"}, func(s *billing.Subscription) { s.Payment = billing.PaymentOther }, billing.ReasonUnsupportedBilling},
		"no payment method":      {object{"default_payment_method": nil}, func(s *billing.Subscription) { s.Payment = billing.PaymentNone }, billing.ReasonActive},
		"no payment method, and ends": {object{"default_payment_method": nil, "cancel_at_period_end": true},
			func(s *billing.Subscription) { s.Payment, s.CancelAtPeriodEnd = billing.PaymentNone, true }, billing.ReasonActive},
		"no payment method at the renewal": {object{"default_payment_method": nil, "status": "past_due"},
			func(s *billing.Subscription) { s.Payment, s.Status = billing.PaymentNone, billing.StatusPastDue }, billing.ReasonDelinquent},
		"customer's legacy source": {object{"default_payment_method": nil, "customer.default_source": "src_1", "cancel_at_period_end": true},
			func(s *billing.Subscription) { s.Payment, s.CancelAtPeriodEnd = "", true }, billing.ReasonUnsupportedBilling},
		"customer not expanded": {object{"default_payment_method": nil, "customer": "cus_1", "cancel_at_period_end": true},
			func(s *billing.Subscription) { s.Payment, s.CancelAtPeriodEnd = "", true }, billing.ReasonUnsupportedBilling},
		"method not expanded": {object{"default_payment_method": "pm_1"}, func(s *billing.Subscription) { s.Payment = "" }, billing.ReasonUnsupportedBilling},
		"legacy source first": {object{"default_payment_method": nil, "default_source": object{"id": "src_1", "object": "source"},
			"customer.invoice_settings.default_payment_method": card}, func(s *billing.Subscription) { s.Payment = "" }, billing.ReasonUnsupportedBilling},
		"invoice by email":   {object{"collection_method": "send_invoice"}, func(s *billing.Subscription) { s.Collection = billing.CollectionInvoice }, billing.ReasonUnsupportedBilling},
		"unknown collection": {object{"collection_method": "new"}, func(s *billing.Subscription) { s.Collection = "" }, billing.ReasonUnsupportedBilling},
		"collection paused":  {object{"pause_collection": object{"behavior": "void"}}, func(s *billing.Subscription) { s.CollectionPaused = true }, billing.ReasonPaused},
		"trial": {object{"status": "trialing"}, func(s *billing.Subscription) { s.Status, s.InTrial = billing.StatusTrialing, true },
			billing.ReasonTrialUnsupported},
		"trial of the item": {object{"items": items(item(t).with(object{"current_trial": object{"trial_offer": "to_1"}}))},
			func(s *billing.Subscription) { s.InTrial = true }, billing.ReasonTrialUnsupported},
		"cancels at period end": {object{"cancel_at_period_end": true}, func(s *billing.Subscription) { s.CancelAtPeriodEnd = true }, billing.ReasonActive},
		"cancels at a date":     {object{"cancel_at": periodEnd.Unix()}, func(s *billing.Subscription) { s.CancelAt = periodEnd }, billing.ReasonActive},
		"past due":              {object{"status": "past_due"}, func(s *billing.Subscription) { s.Status = billing.StatusPastDue }, billing.ReasonDelinquent},
		"new status":            {object{"status": "frozen"}, func(s *billing.Subscription) { s.Status = billing.StatusUnknown }, billing.ReasonUnknownStatus},
		"live":                  {object{"livemode": true}, func(s *billing.Subscription) { s.Mode = billing.ModeLive }, billing.ReasonForeignSubscription},
		"other customer":        {object{"customer.id": "cus_2"}, func(s *billing.Subscription) { s.CustomerID = "cus_2" }, billing.ReasonForeignSubscription},
		"two items": {object{"items": items(item(t), item(t).with(object{"price.id": "price_2"}))}, func(s *billing.Subscription) {
			s.Items = append(s.Items, billingtest.PaidItem("price_2", periodStart, periodEnd))
		}, billing.ReasonUnsupportedBilling},
		"two seats":       {object{"items": items(item(t).with(object{"quantity": 2}))}, func(s *billing.Subscription) { s.Items[0].Quantity = 2 }, billing.ReasonUnsupportedBilling},
		"metered":         {object{"items": items(item(t).with(object{"quantity": nil}))}, func(s *billing.Subscription) { s.Items[0].Quantity = 0 }, billing.ReasonUnsupportedBilling},
		"no items":        {object{"items": items()}, func(s *billing.Subscription) { s.Items = nil }, billing.ReasonUnsupportedBilling},
		"no price":        {object{"items": items(item(t).with(object{"price": nil}))}, func(s *billing.Subscription) { s.Items[0].PriceID = "" }, billing.ReasonUnknownPrice},
		"no period start": {object{"items": items(item(t).with(object{"current_period_start": nil}))}, func(s *billing.Subscription) { s.Items[0].PeriodStart = time.Time{} }, billing.ReasonMalformed},
		"no period end":   {object{"items": items(item(t).with(object{"current_period_end": nil}))}, func(s *billing.Subscription) { s.Items[0].PeriodEnd = time.Time{} }, billing.ReasonMalformed},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			a, p := newAPI(t)
			a.on("GET /v1/subscriptions", 200, list(false, paidSubscription(t).with(test.fields)))
			got, err := p.Subscriptions(ctx, "cus_1")
			if err != nil {
				t.Fatal(err)
			}
			want := base
			want.Items = append([]billing.SubscriptionItem(nil), base.Items...)
			test.change(&want)
			if want.Status != billing.StatusActive || len(want.Items) != 1 {
				for i := range want.Items { // nobody asks, since it cannot grant anything
					want.Items[i].Paid = billing.PaidPeriod{}
				}
			}
			if !got.Complete || !reflect.DeepEqual(got.Items, []billing.Subscription{want}) {
				t.Errorf("Subscriptions = %+v\nwant %+v", got, want)
			}
			access, err := billing.Evaluate(bindings(t), billing.Observation{
				Namespace: namespace, CustomerID: "cus_1", ObservedAt: observedAt, Subscriptions: got,
			})
			if err != nil || access.Reason != test.reason || (access.Plan == "pro") != (test.reason == billing.ReasonActive) {
				t.Errorf("Evaluate = %+v, %v, want %s", access, err, test.reason)
			}
		})
	}
}

func bindings(t testing.TB) *billing.Bindings {
	t.Helper()
	catalog, err := billing.ParseCatalog([]byte(`{"version": 1, "default_plan": "free",
		"plans": [{"key": "free", "label": "Free"}, {"key": "pro", "label": "Pro"}],
		"offers": [{"key": "pro-monthly-usd-v1", "plan": "pro", "amount_minor": 2000, "currency": "USD",
			"interval": "month", "price_ref": "BILLING_PRICE_PRO"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := billing.NewBindings(namespace, catalog, []billing.OfferBinding{{Offer: "pro-monthly-usd-v1", PriceID: "price_1"}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSubscriptions_ReadsEveryPage(t *testing.T) {
	a, p := newAPI(t)
	a.handle("GET /v1/subscriptions", func(r request) (int, any) {
		if r.Form.Get("starting_after") == "" {
			return 200, list(true, paidSubscription(t))
		}
		return 200, list(false, paidSubscription(t).with(object{"id": "sub_2", "status": "canceled"}))
	})
	got, err := p.Subscriptions(ctx, "cus_1")
	if err != nil || !got.Complete || len(got.Items) != 2 || got.Items[1].Status != billing.StatusCanceled {
		t.Errorf("Subscriptions = %+v, %v", got, err)
	}
	form := a.requests[0].Form
	if form.Get("customer") != "cus_1" || form.Get("status") != "all" || form.Get("limit") != "100" ||
		form.Get("expand[0]") != "data.default_payment_method" ||
		form.Get("expand[1]") != "data.customer.invoice_settings.default_payment_method" ||
		form.Get("expand[2]") != "data.latest_invoice" {
		t.Errorf("parameters = %v", form)
	}
}

// A failure is never "no subscriptions": that would end a paying customer's access.
func TestSubscriptions_PartialListProvesNothing(t *testing.T) {
	a, p := newAPI(t)
	for name, second := range map[string]func(request) (int, any){
		"error":     func(request) (int, any) { return 500, failure("api_error", "") },
		"truncated": func(request) (int, any) { return 200, `{"object": "list", "da` },
		"stuck":     func(request) (int, any) { return 200, list(true) },
	} {
		a.handle("GET /v1/subscriptions", func(r request) (int, any) {
			if r.Form.Get("starting_after") == "" {
				return 200, list(true, paidSubscription(t))
			}
			return second(r)
		})
		got, err := p.Subscriptions(ctx, "cus_1")
		if wantKind(t, err, billing.ProviderUnavailable); got.Complete || got.Items != nil {
			t.Errorf("%s: a partial list was returned: %+v", name, got)
		}
	}
	a.on("GET /v1/subscriptions", 200, list(true, paidSubscription(t)))
	got, err := p.Subscriptions(ctx, "cus_1")
	if wantKind(t, err, billing.ProviderUnavailable); got.Complete {
		t.Error("an endless list was called complete")
	}
	a.on("GET /v1/subscriptions", 200, `{}`)
	if got, err := p.Subscriptions(ctx, "cus_1"); err == nil || got.Complete {
		t.Errorf("an answer that is no list = %+v, %v", got, err)
	}
	a.on("GET /v1/subscriptions", 400, failure("invalid_request_error", "resource_missing"))
	a.on("GET /v1/customers/cus_1", 404, failure("invalid_request_error", "resource_missing"))
	_, err = p.Subscriptions(ctx, "cus_1")
	wantKind(t, err, billing.ProviderNotFound)

	a.on("GET /v1/subscriptions", 200, list(false))
	if got, err := p.Subscriptions(ctx, "cus_1"); err != nil || !got.Complete || len(got.Items) != 0 {
		t.Errorf("no subscriptions = %+v, %v", got, err)
	}
}

// Deleting a customer ends its subscriptions. A key of another account gets the same error
// from the list, so only the customer itself is a proof.
func TestSubscriptions_DeletedCustomer(t *testing.T) {
	a, p := newAPI(t)
	a.on("GET /v1/subscriptions", 400, failure("invalid_request_error", "resource_missing"))
	a.on("GET /v1/customers/cus_1", 200, object{"id": "cus_1", "object": "customer", "deleted": true})
	if got, err := p.Subscriptions(ctx, "cus_1"); err != nil || !got.Complete || len(got.Items) != 0 {
		t.Errorf("Subscriptions = %+v, %v, want none", got, err)
	}
	for name, answer := range map[string]struct {
		status int
		body   any
	}{
		"exists":           {200, object{"id": "cus_1", "object": "customer"}},
		"another customer": {200, object{"id": "cus_2", "object": "customer", "deleted": true}},
		"outage":           {500, failure("api_error", "")},
		"no answer":        {0, errors.New("connection reset")},
	} {
		a.on("GET /v1/customers/cus_1", answer.status, answer.body)
		if got, err := p.Subscriptions(ctx, "cus_1"); err == nil || got.Complete {
			t.Errorf("%s: Subscriptions = %+v, %v, want an error", name, got, err)
		}
	}
}
