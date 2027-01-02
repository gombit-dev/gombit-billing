package stripe

import (
	"context"
	"slices"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// paid returns the newest service period of a subscription that a settled invoice covers.
//
// The invoice of a switch only settles the difference: it credits the rest of the old price, which
// Stripe has invoiced and not necessarily received. So it counts only if the credited time was
// paid by an earlier invoice. Otherwise whatever was paid before still does.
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
	var switches []charged // the newest first, until an invoice that credits nothing
	var proven billing.PaidPeriod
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
		found := read(lines, subscriptionID, priceID)
		if found.period.Through.IsZero() {
			continue // something else, such as a fee that was added by hand
		}
		if len(found.credits) == 0 {
			proven = found.period
			break
		}
		switches = append(switches, found)
	}
	for _, s := range slices.Backward(switches) {
		if !slices.ContainsFunc(s.credits, func(credit billing.PaidPeriod) bool {
			return credit.PriceID != proven.PriceID || credit.Through.After(proven.Through)
		}) {
			proven = s.period
		}
	}
	return proven, nil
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

// charged is what one invoice says about the subscription.
type charged struct {
	period  billing.PaidPeriod   // what it charges for
	credits []billing.PaidPeriod // what it takes back and does not charge for itself
}

// read finds what an invoice charges for the subscription. If there are several periods, the one
// for the current price counts.
func read(lines []*stripe.InvoiceLineItem, subscriptionID, priceID string) charged {
	var found billing.PaidPeriod
	var charges, credits []billing.PaidPeriod
	for _, line := range lines {
		if !belongsTo(line, subscriptionID) || line.Period == nil || line.Period.End <= line.Period.Start ||
			line.Pricing == nil || line.Pricing.PriceDetails == nil || line.Pricing.PriceDetails.Price == nil {
			continue
		}
		period := billing.PaidPeriod{PriceID: line.Pricing.PriceDetails.Price.ID, Through: unix(line.Period.End)}
		if line.Amount < 0 {
			credits = append(credits, period)
			continue
		}
		charges = append(charges, period)
		better := period.Through.After(found.Through)
		if (period.PriceID == priceID) != (found.PriceID == priceID) {
			better = period.PriceID == priceID
		}
		if found.Through.IsZero() || better {
			found = period
		}
	}
	return charged{period: found, credits: slices.DeleteFunc(credits, func(credit billing.PaidPeriod) bool {
		return slices.ContainsFunc(charges, func(charge billing.PaidPeriod) bool {
			return charge.PriceID == credit.PriceID && !credit.Through.After(charge.Through)
		})
	})}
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
