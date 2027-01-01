package billing

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// MaxAccessAge is the longest that paid access lasts without being confirmed again.
const MaxAccessAge = 24 * time.Hour

// AccessReason says why a subject has the access it has.
type AccessReason string

// The reasons. ReasonActive is the only one that grants a paid plan.
const (
	ReasonActive                AccessReason = "active"
	ReasonNoSubscription        AccessReason = "no_subscription"
	ReasonEnded                 AccessReason = "ended"
	ReasonPaymentIncomplete     AccessReason = "payment_incomplete"
	ReasonDelinquent            AccessReason = "delinquent"
	ReasonPaused                AccessReason = "paused"
	ReasonTrialUnsupported      AccessReason = "trial_unsupported"
	ReasonPeriodElapsed         AccessReason = "period_elapsed"         // the paid period is over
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
	// PaidThrough is when the confirmed period or the subscription ends, whichever
	// is first. It is zero unless the access is paid.
	PaidThrough time.Time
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

// Policy decides access from provider state.
type Policy struct {
	// MaxAge is how long an observation stays valid. Zero means MaxAccessAge, which
	// is also the maximum.
	MaxAge time.Duration
}

// Evaluate decides the access that observation supports.
//
// An error means there is no decision: keep the access already stored, which ends
// by itself. Every state that is understood but not eligible is a decision for the
// default plan, with its reason.
func (p Policy) Evaluate(bindings *Bindings, observation Observation) (Access, error) {
	maxAge := p.MaxAge
	if maxAge == 0 {
		maxAge = MaxAccessAge
	}
	switch {
	case maxAge < 0 || maxAge > MaxAccessAge:
		return Access{}, fmt.Errorf("%w: MaxAge must be between 0 and %v", ErrInvalidPolicy, MaxAccessAge)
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
		return decide(access, bindings, current[0], maxAge), nil
	default:
		access.Status, access.Reason, access.Quarantined = current[0].Status, ReasonMultipleSubscriptions, true
		return access, nil
	}
}

// decide fills in access for a subject's only current subscription.
func decide(access Access, bindings *Bindings, s Subscription, maxAge time.Duration) Access {
	access.SubscriptionID, access.Status = s.ID, s.Status
	access.Canceling = s.CancelAtPeriodEnd || !s.CancelAt.IsZero()
	var item SubscriptionItem
	if len(s.Items) == 1 {
		item = s.Items[0]
	}
	offer, known := bindings.OfferForPrice(item.PriceID)
	access.Offer = offer.Key

	paidThrough := item.PeriodEnd.UTC()
	if !s.CancelAt.IsZero() {
		paidThrough = earliest(paidThrough, s.CancelAt.UTC())
	}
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

	case s.Collection != CollectionAutomatic || s.Payment != PaymentCard || len(s.Items) != 1 || item.Quantity != 1:
		quarantine(ReasonUnsupportedBilling)
	case !known:
		quarantine(ReasonUnknownPrice)
	case item.PeriodEnd.IsZero():
		quarantine(ReasonMalformed)
	case s.CollectionPaused:
		access.Reason = ReasonPaused
	case s.InTrial:
		access.Reason = ReasonTrialUnsupported
	case !paidThrough.After(access.ObservedAt):
		access.Reason = ReasonPeriodElapsed
	default:
		access.Plan, access.Reason = offer.Plan, ReasonActive
		access.PaidThrough = paidThrough
		access.ValidUntil = earliest(paidThrough, access.ObservedAt.Add(maxAge))
	}
	return access
}

func earliest(first time.Time, others ...time.Time) time.Time {
	for _, t := range others {
		if t.Before(first) {
			first = t
		}
	}
	return first
}
