package stripe

import (
	"context"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// paid returns the newest service period of a subscription that a settled invoice covers.
//
// The subscription itself cannot prove it: Stripe starts a period about an hour before it
// charges, and calls a subscription active after its invoice was written off.
func (p *Provider) paid(ctx context.Context, c call, subscriptionID, priceID string) (billing.PaidPeriod, error) {
	params := &stripe.InvoiceListParams{
		Subscription: stripe.String(subscriptionID),
		Status:       stripe.String(string(stripe.InvoiceStatusPaid)),
	}
	params.Limit = stripe.Int64(invoicePage)
	ctx = context.WithValue(ctx, pagesKey{}, new(int))
	invoices := p.client.V1Invoices.List(ctx, params) // the newest first
	if invoices.Err() == nil && invoices.Data() == nil {
		return billing.PaidPeriod{}, c.unknown("unexpected_answer")
	}
	for invoice, err := range invoices.All(ctx) {
		if err != nil {
			return billing.PaidPeriod{}, c.failed(err)
		}
		if invoice.Status != stripe.InvoiceStatusPaid {
			continue
		}
		lines, err := p.lines(ctx, c, invoice)
		if err != nil {
			return billing.PaidPeriod{}, err
		}
		if period := servicePeriod(lines, subscriptionID, priceID); !period.Through.IsZero() {
			return period, nil
		}
		// An invoice of something else, such as a fee that was added by hand.
	}
	return billing.PaidPeriod{}, nil
}

// lines returns every line of an invoice, which itself contains only the first ones.
func (p *Provider) lines(ctx context.Context, c call, invoice *stripe.Invoice) ([]*stripe.InvoiceLineItem, error) {
	if invoice.Lines != nil && !invoice.Lines.HasMore {
		return invoice.Lines.Data, nil
	}
	if !billing.ValidProviderID(invoice.ID) {
		return nil, c.unknown("unexpected_answer")
	}
	params := &stripe.InvoiceListLinesParams{Invoice: stripe.String(invoice.ID)}
	params.Limit = stripe.Int64(pageSize)
	return collect(ctx, c, func(ctx context.Context) *stripe.V1List[*stripe.InvoiceLineItem] {
		return p.client.V1Invoices.ListLines(ctx, params)
	})
}

// servicePeriod finds what an invoice charges for the subscription. After a switch it has a
// credit for the old price and a charge for the new one, and only the charge counts. If there
// are several, the one for the current price does.
func servicePeriod(lines []*stripe.InvoiceLineItem, subscriptionID, priceID string) billing.PaidPeriod {
	var found billing.PaidPeriod
	for _, line := range lines {
		if line.Amount < 0 || !belongsTo(line, subscriptionID) || line.Period == nil || line.Period.End <= line.Period.Start ||
			line.Pricing == nil || line.Pricing.PriceDetails == nil || line.Pricing.PriceDetails.Price == nil {
			continue
		}
		period := billing.PaidPeriod{PriceID: line.Pricing.PriceDetails.Price.ID, Through: unix(line.Period.End)}
		better := period.Through.After(found.Through)
		if (period.PriceID == priceID) != (found.PriceID == priceID) {
			better = period.PriceID == priceID
		}
		if found.Through.IsZero() || better {
			found = period
		}
	}
	return found
}

// belongsTo reports whether the line is for the subscription's own price: its period, or the
// rest of it after a switch. Depending on the billing mode, Stripe records the latter as an
// invoice item. Other invoice items are fees that somebody has added.
func belongsTo(line *stripe.InvoiceLineItem, subscriptionID string) bool {
	if line.Parent == nil {
		return false
	}
	if item := line.Parent.SubscriptionItemDetails; item != nil {
		return item.Subscription == subscriptionID
	}
	item := line.Parent.InvoiceItemDetails
	return item != nil && item.Proration && item.Subscription == subscriptionID
}

// invoiceState reads what became of the newest invoice. Only an invoice that is going to be
// charged for the first time is pending.
func invoiceState(invoice *stripe.Invoice) billing.InvoiceState {
	if invoice == nil {
		return ""
	}
	switch invoice.Status {
	case stripe.InvoiceStatusPaid:
		return billing.InvoicePaid
	case stripe.InvoiceStatusDraft, stripe.InvoiceStatusOpen:
		if !invoice.Attempted {
			return billing.InvoicePending
		}
		return billing.InvoiceFailed
	case stripe.InvoiceStatusUncollectible, stripe.InvoiceStatusVoid:
		return billing.InvoiceFailed
	}
	return ""
}
