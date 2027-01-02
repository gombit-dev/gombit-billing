package stripe

import (
	"context"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// Subscriptions implements billing.Provider.
func (p *Provider) Subscriptions(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
	c := call{name: "Subscriptions"}
	if !billing.ValidProviderID(customerID) {
		return billing.SubscriptionList{}, c.invalid("invalid_id")
	}
	params := &stripe.SubscriptionListParams{
		Customer: stripe.String(customerID),
		Status:   stripe.String("all"), // otherwise canceled ones are left out
	}
	params.Limit = stripe.Int64(pageSize)
	params.AddExpand("data.default_payment_method")
	params.AddExpand("data.customer.invoice_settings.default_payment_method")
	params.AddExpand("data.latest_invoice")
	subscriptions, err := collect(ctx, c, func(ctx context.Context) *stripe.V1List[*stripe.Subscription] {
		return p.client.V1Subscriptions.List(ctx, params)
	})
	if notFound(err) && p.deleted(ctx, customerID) {
		return billing.SubscriptionList{Complete: true}, nil
	}
	if err != nil {
		return billing.SubscriptionList{}, err
	}
	list := billing.SubscriptionList{Complete: true}
	for _, s := range subscriptions {
		subscription := normalize(s)
		// No other one can grant a plan. Read after the subscription, so that a renewal in
		// between is at most seen too late.
		if subscription.Status == billing.StatusActive && len(subscription.Items) == 1 && billing.ValidProviderID(s.ID) {
			item := &subscription.Items[0]
			if item.Paid, err = p.paid(ctx, c, s.ID, item.PriceID); err != nil {
				return billing.SubscriptionList{}, err
			}
		}
		list.Items = append(list.Items, subscription)
	}
	return list, nil
}

// deleted reports whether the customer is known to have been deleted, which has ended its
// subscriptions. In another account it would not be found at all.
func (p *Provider) deleted(ctx context.Context, customerID string) bool {
	customer, err := p.client.V1Customers.Retrieve(ctx, customerID, nil)
	return err == nil && customer.ID == customerID && customer.Deleted
}

// normalize leaves every field that Stripe does not prove at its zero value, which
// denies access.
func normalize(s *stripe.Subscription) billing.Subscription {
	subscription := billing.Subscription{
		ID: s.ID, Mode: modeOf(s.Livemode), Status: billing.SubscriptionStatus(s.Status).Known(),
		// Pausing collection does not change the status.
		CollectionPaused: s.PauseCollection != nil,
		Payment:          paymentMethod(s),
		LatestInvoice:    invoiceState(s.LatestInvoice),
		InTrial:          s.Status == stripe.SubscriptionStatusTrialing,
		// The Portal uses one or the other, depending on the billing mode.
		CancelAtPeriodEnd: s.CancelAtPeriodEnd, CancelAt: unix(s.CancelAt),
	}
	if s.Customer != nil {
		subscription.CustomerID = s.Customer.ID
	}
	switch s.CollectionMethod {
	case stripe.SubscriptionCollectionMethodChargeAutomatically:
		subscription.Collection = billing.CollectionAutomatic
	case stripe.SubscriptionCollectionMethodSendInvoice:
		subscription.Collection = billing.CollectionInvoice
	}
	if s.Items == nil {
		return subscription
	}
	for _, i := range s.Items.Data {
		item := billing.SubscriptionItem{Quantity: i.Quantity, PeriodStart: unix(i.CurrentPeriodStart), PeriodEnd: unix(i.CurrentPeriodEnd)}
		if i.Price != nil {
			item.PriceID = i.Price.ID
		}
		subscription.Items = append(subscription.Items, item)
		// A trial offer on an item leaves the subscription active.
		subscription.InTrial = subscription.InTrial || i.CurrentTrial != nil
	}
	return subscription
}

// paymentMethod returns what Stripe charges for the next invoice. The first of these
// that is set decides: the subscription's method, its legacy source, and the
// customer's method. Legacy sources are never created here and count as unknown, and so
// does a method that the answer does not describe.
func paymentMethod(s *stripe.Subscription) billing.PaymentMethod {
	method := s.DefaultPaymentMethod
	if method == nil && s.DefaultSource == nil && s.Customer != nil && s.Customer.InvoiceSettings != nil {
		method = s.Customer.InvoiceSettings.DefaultPaymentMethod
	}
	switch {
	case method == nil && s.DefaultSource == nil && s.Customer != nil && s.Customer.InvoiceSettings != nil && s.Customer.DefaultSource == nil:
		return billing.PaymentNone
	case method == nil || method.Type == "":
		return ""
	case method.Type == stripe.PaymentMethodTypeCard:
		return billing.PaymentCard
	}
	return billing.PaymentOther
}
