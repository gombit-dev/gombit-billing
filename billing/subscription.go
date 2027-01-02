package billing

import "time"

// SubscriptionStatus is the provider's payment state. It does not say whether the
// subject has access: see AccessReason.
type SubscriptionStatus string

// The known statuses. An adapter maps any other value to StatusUnknown.
const (
	StatusNone              SubscriptionStatus = "none"
	StatusActive            SubscriptionStatus = "active"
	StatusTrialing          SubscriptionStatus = "trialing"
	StatusIncomplete        SubscriptionStatus = "incomplete"
	StatusIncompleteExpired SubscriptionStatus = "incomplete_expired"
	StatusPastDue           SubscriptionStatus = "past_due"
	StatusUnpaid            SubscriptionStatus = "unpaid"
	StatusPaused            SubscriptionStatus = "paused"
	StatusCanceled          SubscriptionStatus = "canceled"
	StatusUnknown           SubscriptionStatus = "unknown"
)

// Ended reports whether the subscription is over for good.
func (s SubscriptionStatus) Ended() bool {
	return s == StatusCanceled || s == StatusIncompleteExpired
}

// Known returns s if a provider can report it, and StatusUnknown otherwise.
func (s SubscriptionStatus) Known() SubscriptionStatus {
	switch s {
	case StatusActive, StatusTrialing, StatusIncomplete, StatusIncompleteExpired,
		StatusPastDue, StatusUnpaid, StatusPaused, StatusCanceled:
		return s
	}
	return StatusUnknown
}

// CollectionMethod is how the provider collects payment. The zero value is unknown.
type CollectionMethod string

// The collection methods. Only CollectionAutomatic is eligible for access.
const (
	CollectionAutomatic CollectionMethod = "automatic"
	CollectionInvoice   CollectionMethod = "invoice"
)

// PaymentMethod is what the provider charges. The zero value is unknown.
type PaymentMethod string

// The payment methods. PaymentOther and unknown ones are not eligible for access: they
// can make a subscription active before the money arrives.
const (
	PaymentCard  PaymentMethod = "card"
	PaymentOther PaymentMethod = "other"
	// PaymentNone means that the provider has nothing to charge, because the customer
	// removed the card. What is already paid stays. Report it only if that is certain, and
	// if a renewal that cannot be charged makes the subscription StatusPastDue.
	PaymentNone PaymentMethod = "none"
)

// InvoiceState says what became of an invoice. The zero value is unknown.
type InvoiceState string

// The invoice states.
const (
	InvoicePaid InvoiceState = "paid"
	// InvoicePending means that the provider has not tried to charge it yet.
	InvoicePending InvoiceState = "pending"
	// InvoiceFailed means that a charge failed, or that the invoice was voided or written off.
	InvoiceFailed InvoiceState = "failed"
)

// Subscription is the provider's current state of one subscription, in neutral
// terms. Leave a field at its zero value if the provider does not prove it: every
// zero value denies access.
type Subscription struct {
	ID         string
	CustomerID string
	Mode       Mode
	Status     SubscriptionStatus
	Collection CollectionMethod
	// CollectionPaused is set while the provider skips charging. The status may
	// still be active.
	CollectionPaused bool
	Payment          PaymentMethod
	// LatestInvoice is what became of the newest invoice. It never proves a payment: that is
	// SubscriptionItem.Paid.
	LatestInvoice InvoiceState
	// InTrial is set during any trial, including one of a single item.
	InTrial bool
	// CancelAtPeriodEnd is set if the subscription will not renew.
	CancelAtPeriodEnd bool
	// CancelAt is the scheduled end, or zero.
	CancelAt time.Time
	Items    []SubscriptionItem
}

// SubscriptionItem is one line of a subscription.
type SubscriptionItem struct {
	PriceID  string
	Quantity int64
	// PeriodStart and PeriodEnd are the current billing period. A provider starts a period
	// before it charges for it, so they do not say that anything was paid.
	PeriodStart time.Time
	PeriodEnd   time.Time
	// Paid is the newest service period of this subscription that the customer has paid for.
	Paid PaidPeriod
}

// PaidPeriod is proof of a payment, read from an invoice that the provider has settled. The
// zero value means that there is none.
type PaidPeriod struct {
	PriceID string    // what was paid for, which can differ from the item's price now
	Through time.Time // the end of the service period on the invoice
}

// SubscriptionList is every subscription of one customer, ended ones included.
type SubscriptionList struct {
	// Complete is set once every page has been read. An incomplete list proves
	// nothing, least of all that there is no subscription.
	Complete bool
	Items    []Subscription
}
