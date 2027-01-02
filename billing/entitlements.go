package billing

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Entitlements is what a subject may do at the time it was resolved. Resolve it
// again for every request instead of keeping it. The zero value grants nothing.
//
// It does not say that the actor may act for the subject, or on a given record.
type Entitlements struct {
	Plan        PlanKey
	Status      SubscriptionStatus
	Reason      AccessReason
	Quarantined bool
	Canceling   bool
	// PaidThrough is when the paid period ends, and GraceUntil how long the plan stays after
	// that while a renewal is being charged. Both are zero on the default plan, and
	// GraceUntil also if there is no such time.
	PaidThrough time.Time
	GraceUntil  time.Time
	ValidUntil  time.Time // zero on the default plan, which does not expire
	ObservedAt  time.Time // when the provider last confirmed the state, or zero

	features []FeatureKey
	limits   map[LimitKey]int64
}

// HasFeature reports whether the plan includes a feature. Unknown ones are false.
func (e Entitlements) HasFeature(key FeatureKey) bool { return slices.Contains(e.features, key) }

// RequireFeature returns ErrEntitlementDenied if the plan does not include a feature.
func (e Entitlements) RequireFeature(key FeatureKey) error {
	if !e.HasFeature(key) {
		return fmt.Errorf("%w: feature %q", ErrEntitlementDenied, key)
	}
	return nil
}

// Limit returns a numeric limit. It returns false if the plan does not grant it,
// which means denied and not unlimited.
//
// Comparing a count with the limit is only safe inside the transaction that
// changes the count.
func (e Entitlements) Limit(key LimitKey) (int64, bool) {
	limit, ok := e.limits[key]
	return limit, ok
}

// Features returns the plan's features in catalog order.
func (e Entitlements) Features() []FeatureKey { return slices.Clone(e.features) }

// Limits returns the plan's limits.
func (e Entitlements) Limits() map[LimitKey]int64 { return maps.Clone(e.limits) }
