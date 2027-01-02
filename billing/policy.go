package billing

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// MaxAccessAge is the longest that paid access lasts without being confirmed again.
const MaxAccessAge = 24 * time.Hour

// RenewalGrace is how long a subscriber keeps the plan after the paid period while the
// provider charges for the next one, which takes Stripe about an hour. It is the only
// access without proof of a payment. docs/adr/008-proof-of-payment.md has the conditions.
const RenewalGrace = 3 * time.Hour

// AccessReason says why a subject has the access it has.
type AccessReason string

// The reasons. ReasonActive and ReasonRenewalPending are the only ones that grant a paid plan.
const (
	ReasonActive                AccessReason = "active"          // the current period is paid
	ReasonRenewalPending        AccessReason = "renewal_pending" // the last one was; see RenewalGrace
	ReasonNoSubscription        AccessReason = "no_subscription"
	ReasonEnded                 AccessReason = "ended"
	ReasonPaymentIncomplete     AccessReason = "payment_incomplete"
	ReasonDelinquent            AccessReason = "delinquent"
	ReasonPaused                AccessReason = "paused"
	ReasonTrialUnsupported      AccessReason = "trial_unsupported"
	ReasonPeriodElapsed         AccessReason = "period_elapsed"         // the paid period is over
	ReasonPaymentUnconfirmed    AccessReason = "payment_unconfirmed"    // active, but without proof of a payment
	ReasonStale                 AccessReason = "stale"                  // not confirmed recently enough
	ReasonUnknownStatus         AccessReason = "unknown_status"         // quarantined
	ReasonUnknownPrice          AccessReason = "unknown_price"          // quarantined
	ReasonUnknownPlan           AccessReason = "unknown_plan"           // not in the catalog any more; quarantined
	ReasonUnsupportedBilling    AccessReason = "unsupported_billing"    // quarantined
	ReasonMultipleSubscriptions AccessReason = "multiple_subscriptions" // quarantined
	ReasonForeignSubscription   AccessReason = "foreign_subscription"   // quarantined
	ReasonMalformed             AccessReason = "malformed"              // quarantined
)

// Access is the decision for one subject. Store it, and turn it into Entitlements
// with Catalog.Entitlements on every read.
type Access struct {
	Plan           PlanKey
	Offer          OfferKey // empty if not known
	SubscriptionID string   // empty if no single subscription decided
	Status         SubscriptionStatus
	Reason         AccessReason
	// Quarantined is set if an operator has to look at the subscription. Do not
	// start another checkout until then.
	Quarantined bool
	// Canceling is set if the subscription is scheduled to end.
	Canceling bool
	// PaidThrough is when the period that the customer has paid for ends, or the
	// subscription if that is earlier. It is zero unless the plan is a paid one.
	PaidThrough time.Time
	// GraceUntil is how long the plan stays after PaidThrough while the renewal is being
	// charged. That is not a payment. It is zero if there is no such time.
	GraceUntil time.Time
	// ValidUntil is when paid access stops if nothing confirms it again. Access is
	// valid strictly before it.
	ValidUntil time.Time
	ObservedAt time.Time
}

// Observation is what the provider said about one customer.
type Observation struct {
	Namespace  Namespace
	CustomerID string // the customer linked to the subject
	// ObservedAt is the time just before the provider was asked. Using the time of
	// the answer would extend access by as long as the call took.
	ObservedAt    time.Time
	Subscriptions SubscriptionList
}

// Evaluate decides the access that observation supports.
//
// An error means there is no decision: keep the access already stored, which ends
// by itself. Every state that is understood but not eligible is a decision for the
// default plan, with its reason.
func Evaluate(bindings *Bindings, observation Observation) (Access, error) {
	switch {
	case bindings == nil:
		return Access{}, fmt.Errorf("%w: no bindings", ErrInvalidBindings)
	case observation.Namespace != bindings.namespace:
		return Access{}, ErrNamespaceMismatch
	case observation.CustomerID == "" || observation.ObservedAt.IsZero():
		return Access{}, ErrInvalidObservation
	case !observation.Subscriptions.Complete:
		return Access{}, fmt.Errorf("%w: incomplete subscription list", ErrUnavailable)
	}

	observedAt := observation.ObservedAt.UTC()
	access := Access{
		Plan: bindings.catalog.defaultPlan, Status: StatusNone, Reason: ReasonNoSubscription, ObservedAt: observedAt,
	}
	// Sorted, so that the result does not depend on the provider's order.
	subscriptions := slices.Clone(observation.Subscriptions.Items)
	slices.SortStableFunc(subscriptions, func(a, b Subscription) int { return strings.Compare(a.ID, b.ID) })

	var current []Subscription
	for i, s := range subscriptions {
		status := s.Status.Known()
		reason := AccessReason("")
		switch {
		case s.ID == "" || i > 0 && s.ID == subscriptions[i-1].ID:
			reason = ReasonMalformed
		case s.CustomerID != observation.CustomerID || s.Mode != bindings.namespace.Mode:
			reason = ReasonForeignSubscription
		case status == StatusUnknown:
			reason = ReasonUnknownStatus
		}
		if reason != "" {
			access.SubscriptionID, access.Status = s.ID, status
			access.Reason, access.Quarantined = reason, true
			return access, nil
		}
		if !status.Ended() {
			current = append(current, s)
		} else if access.Status != StatusCanceled {
			access.Status, access.Reason = status, ReasonEnded
		}
	}

	switch len(current) {
	case 0:
		return access, nil
	case 1:
		return decide(access, bindings, current[0]), nil
	default:
		access.Status, access.Reason, access.Quarantined = current[0].Status, ReasonMultipleSubscriptions, true
		return access, nil
	}
}

// decide fills in access for a subject's only current subscription.
func decide(access Access, bindings *Bindings, s Subscription) Access {
	access.SubscriptionID, access.Status = s.ID, s.Status
	access.Canceling = s.CancelAtPeriodEnd || !s.CancelAt.IsZero()
	var item SubscriptionItem
	if len(s.Items) == 1 {
		item = s.Items[0]
	}
	offer, known := bindings.OfferForPrice(item.PriceID)
	access.Offer = offer.Key

	// Whoever removes the card keeps what is paid.
	payable := s.Payment == PaymentCard || s.Payment == PaymentNone
	quarantine := func(reason AccessReason) { access.Reason, access.Quarantined = reason, true }
	switch {
	case s.Status == StatusIncomplete:
		access.Reason = ReasonPaymentIncomplete
	case s.Status == StatusPastDue || s.Status == StatusUnpaid:
		access.Reason = ReasonDelinquent
	case s.Status == StatusPaused:
		access.Reason = ReasonPaused
	case s.Status == StatusTrialing:
		access.Reason = ReasonTrialUnsupported
	case s.Status != StatusActive:
		quarantine(ReasonUnknownStatus)

	case s.Collection != CollectionAutomatic || !payable || len(s.Items) != 1 || item.Quantity != 1:
		quarantine(ReasonUnsupportedBilling)
	case !known:
		quarantine(ReasonUnknownPrice)
	case item.PeriodStart.IsZero() || item.PeriodEnd.IsZero():
		quarantine(ReasonMalformed)
	case s.CollectionPaused:
		access.Reason = ReasonPaused
	case s.InTrial:
		access.Reason = ReasonTrialUnsupported
	case item.Paid.Through.IsZero():
		access.Reason = ReasonPaymentUnconfirmed
	default:
		// The plan is the one that was paid for. It differs from the item's until a switch
		// is paid.
		if offer, known = bindings.OfferForPrice(item.Paid.PriceID); !known {
			quarantine(ReasonUnknownPrice)
			return access
		}
		access.Offer = offer.Key
		return grant(access, offer.Plan, s, item)
	}
	return access
}

// grant decides how long the payment of item lasts. Nothing but item.Paid moves PaidThrough.
func grant(access Access, plan PlanKey, s Subscription, item SubscriptionItem) Access {
	paidThrough := item.Paid.Through.UTC()
	// The period of another price says nothing about this payment: a switch from a year to a month
	// that is not paid leaves the year.
	if s.CancelAtPeriodEnd || item.Paid.PriceID == item.PriceID {
		paidThrough = earliest(paidThrough, item.PeriodEnd.UTC())
	}
	grace := graceUntil(s, item, paidThrough)
	if !s.CancelAt.IsZero() {
		paidThrough = earliest(paidThrough, s.CancelAt.UTC())
	}
	switch {
	case paidThrough.After(access.ObservedAt):
		access.Reason = ReasonActive
	case grace.After(access.ObservedAt):
		access.Reason = ReasonRenewalPending
	case item.Paid.Through.Before(item.PeriodStart), item.Paid.Through.Equal(item.PeriodStart) && s.LatestInvoice == InvoicePaid:
		// Several periods are not paid, or the provider says that this one is and nothing proves it.
		access.Reason = ReasonPaymentUnconfirmed
		return access
	default:
		access.Reason = ReasonPeriodElapsed
		return access
	}
	access.Plan, access.PaidThrough, access.GraceUntil = plan, paidThrough, grace
	access.ValidUntil = earliest(latest(paidThrough, grace), access.ObservedAt.Add(MaxAccessAge))
	return access
}

// graceUntil returns the end of the grace after the paid period, or zero if there is none. It
// is only for a renewal: of the same price, right after a paid period, that is going to be
// charged or is being charged.
func graceUntil(s Subscription, item SubscriptionItem, paidThrough time.Time) time.Time {
	ends := s.CancelAtPeriodEnd || !s.CancelAt.IsZero() && !s.CancelAt.After(item.PeriodEnd)
	renews := paidThrough.Equal(item.PeriodEnd) && !ends
	renewed := paidThrough.Equal(item.PeriodStart)
	charging := s.LatestInvoice == InvoicePending || s.LatestInvoice == InvoicePaid
	if !renews && !renewed || !charging || s.Payment != PaymentCard || item.Paid.PriceID != item.PriceID {
		return time.Time{}
	}
	until := paidThrough.Add(RenewalGrace)
	if !s.CancelAt.IsZero() {
		until = earliest(until, s.CancelAt.UTC())
	}
	return until
}

func earliest(first time.Time, others ...time.Time) time.Time {
	for _, t := range others {
		if t.Before(first) {
			first = t
		}
	}
	return first
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
