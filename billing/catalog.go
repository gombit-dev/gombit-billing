package billing

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// CatalogVersion is the only catalog format version.
	CatalogVersion = 1
	// MaxAmountMinor is the highest amount that card networks accept: 12 digits.
	MaxAmountMinor = 999_999_999_999
	// MaxLimit is the highest limit. Every JSON reader can represent it exactly.
	MaxLimit = 1<<53 - 1
	// MaxLabelLength is the longest label, in characters.
	MaxLabelLength = 100
	// PriceRefPrefix starts every Offer.PriceRef, so that a catalog cannot name a
	// variable that holds a secret.
	PriceRefPrefix = "BILLING_PRICE_"

	maxPriceRefLength = 128
)

var priceRefPattern = regexp.MustCompile(`^` + PriceRefPrefix + `[A-Z0-9]+(_[A-Z0-9]+)*$`)

// Interval is how often an offer is charged.
type Interval string

// The supported intervals.
const (
	IntervalMonth Interval = "month"
	IntervalYear  Interval = "year"
)

// Plan says what its subscribers may do.
type Plan struct {
	Key      PlanKey            `json:"key"`
	Label    string             `json:"label"`
	Features []FeatureKey       `json:"features,omitempty"`
	Limits   map[LimitKey]int64 `json:"limits,omitempty"`
	// Archived plans cannot be bought. Existing subscribers keep them.
	Archived bool `json:"archived,omitempty"`
}

func (p Plan) clone() Plan {
	p.Features = append([]FeatureKey(nil), p.Features...)
	if len(p.Limits) == 0 {
		p.Limits = nil
	}
	p.Limits = maps.Clone(p.Limits)
	return p
}

// Offer is one price of a plan. Its terms never change: a new price is a new offer
// with a new key, and the old one is archived.
type Offer struct {
	Key  OfferKey `json:"key"`
	Plan PlanKey  `json:"plan"`
	// AmountMinor is in the currency's ISO 4217 minor unit: cents for USD, yen for JPY.
	AmountMinor int64    `json:"amount_minor"`
	Currency    Currency `json:"currency"`
	Interval    Interval `json:"interval"`
	// PriceRef names the setting that holds the provider's price ID in each
	// environment. It is not the ID itself.
	PriceRef string `json:"price_ref"`
	// Archived offers cannot be bought. They still resolve for existing subscribers.
	Archived bool `json:"archived,omitempty"`
}

// CatalogSpec is the unvalidated content of a catalog.
type CatalogSpec struct {
	Version int `json:"version"`
	// DefaultPlan is the free plan, the only one without offers.
	DefaultPlan PlanKey `json:"default_plan"`
	Plans       []Plan  `json:"plans"`
	Offers      []Offer `json:"offers,omitempty"`
}

// Catalog is a validated set of plans and offers. It is immutable and safe for
// concurrent use.
type Catalog struct {
	defaultPlan PlanKey
	plans       []Plan
	offers      []Offer
	planIndex   map[PlanKey]int
	offerIndex  map[OfferKey]int
}

// NewCatalog validates spec. It reports every problem in one *ValidationError.
func NewCatalog(spec CatalogSpec) (*Catalog, error) {
	var found problems
	c := &Catalog{
		defaultPlan: spec.DefaultPlan,
		planIndex:   make(map[PlanKey]int, len(spec.Plans)),
		offerIndex:  make(map[OfferKey]int, len(spec.Offers)),
	}
	if spec.Version != CatalogVersion {
		found.add(CodeUnsupportedVersion, "version", fmt.Sprintf("must be %d", CatalogVersion))
	}
	for i, plan := range spec.Plans {
		plan = plan.clone()
		validatePlan(&found, fmt.Sprintf("plans[%d]", i), plan)
		if _, ok := c.planIndex[plan.Key]; ok {
			found.add(CodeDuplicate, fmt.Sprintf("plans[%d].key", i), fmt.Sprintf("plan %q is already defined", plan.Key))
		} else {
			c.planIndex[plan.Key] = i
		}
		c.plans = append(c.plans, plan)
	}
	if plan, ok := c.Plan(spec.DefaultPlan); !ok {
		found.add(CodeUnknownReference, "default_plan", fmt.Sprintf("plan %q is not defined", spec.DefaultPlan))
	} else if plan.Archived {
		found.add(CodeArchivedReference, "default_plan", "the default plan cannot be archived")
	}

	sold := map[PlanKey]bool{}
	refs := map[string]bool{}
	for i, offer := range spec.Offers {
		path := fmt.Sprintf("offers[%d]", i)
		validateOffer(&found, path, offer)
		if _, ok := c.offerIndex[offer.Key]; ok {
			found.add(CodeDuplicate, path+".key", fmt.Sprintf("offer %q is already defined", offer.Key))
		} else {
			c.offerIndex[offer.Key] = i
		}
		if refs[offer.PriceRef] {
			found.add(CodeDuplicate, path+".price_ref", "another offer uses this reference")
		}
		refs[offer.PriceRef] = true
		sold[offer.Plan] = true

		plan, ok := c.Plan(offer.Plan)
		switch {
		case !ok:
			found.add(CodeUnknownReference, path+".plan", fmt.Sprintf("plan %q is not defined", offer.Plan))
		case offer.Plan == spec.DefaultPlan:
			found.add(CodePaidDefaultPlan, path+".plan", "the default plan is free and cannot have offers")
		case plan.Archived && !offer.Archived:
			found.add(CodeArchivedReference, path+".plan", fmt.Sprintf("plan %q is archived, so the offer must be too", offer.Plan))
		}
		c.offers = append(c.offers, offer)
	}
	for i, plan := range c.plans {
		if plan.Key != spec.DefaultPlan && !sold[plan.Key] {
			found.add(CodeMultipleFreePlans, fmt.Sprintf("plans[%d]", i), "only the default plan can have no offers")
		}
	}
	if err := found.err(ErrInvalidCatalog); err != nil {
		return nil, err
	}
	return c, nil
}

func validatePlan(found *problems, path string, plan Plan) {
	if !validKey(plan.Key) {
		found.add(CodeInvalidKey, path+".key", keyRule)
	}
	if !validLabel(plan.Label) {
		found.add(CodeInvalidLabel, path+".label",
			fmt.Sprintf("must be 1 to %d printable characters without surrounding spaces", MaxLabelLength))
	}
	seen := map[FeatureKey]bool{}
	for i, feature := range plan.Features {
		at := path + ".features[" + strconv.Itoa(i) + "]"
		if !validKey(feature) {
			found.add(CodeInvalidKey, at, keyRule)
		}
		if seen[feature] {
			found.add(CodeDuplicate, at, fmt.Sprintf("feature %q is listed twice", feature))
		}
		seen[feature] = true
	}
	for _, key := range slices.Sorted(maps.Keys(plan.Limits)) {
		at := path + ".limits." + string(key)
		if !validKey(key) {
			found.add(CodeInvalidKey, at, keyRule)
		}
		if limit := plan.Limits[key]; limit < 0 || limit > MaxLimit {
			found.add(CodeInvalidLimit, at, fmt.Sprintf("must be between 0 and %d", int64(MaxLimit)))
		}
	}
}

func validateOffer(found *problems, path string, offer Offer) {
	if !validKey(offer.Key) {
		found.add(CodeInvalidKey, path+".key", keyRule)
	}
	if offer.AmountMinor < 1 || offer.AmountMinor > MaxAmountMinor {
		found.add(CodeInvalidAmount, path+".amount_minor", fmt.Sprintf("must be between 1 and %d", int64(MaxAmountMinor)))
	}
	if _, ok := offer.Currency.MinorUnits(); !ok {
		found.add(CodeInvalidCurrency, path+".currency", "must be an uppercase ISO 4217 currency code")
	}
	if offer.Interval != IntervalMonth && offer.Interval != IntervalYear {
		found.add(CodeInvalidInterval, path+".interval", fmt.Sprintf("must be %q or %q", IntervalMonth, IntervalYear))
	}
	if len(offer.PriceRef) > maxPriceRefLength || !priceRefPattern.MatchString(offer.PriceRef) {
		found.add(CodeInvalidPriceRef, path+".price_ref", "must be a setting name that starts with "+PriceRefPrefix)
	}
}

func validLabel(label string) bool {
	return label != "" && utf8.ValidString(label) && utf8.RuneCountInString(label) <= MaxLabelLength &&
		strings.TrimSpace(label) == label &&
		!strings.ContainsFunc(label, func(r rune) bool { return r == utf8.RuneError || !unicode.IsPrint(r) })
}

// DefaultPlan returns the free plan.
func (c *Catalog) DefaultPlan() Plan {
	plan, _ := c.Plan(c.defaultPlan)
	return plan
}

// Plans returns every plan, archived ones included, in catalog order.
func (c *Catalog) Plans() []Plan {
	plans := make([]Plan, len(c.plans))
	for i, plan := range c.plans {
		plans[i] = plan.clone()
	}
	return plans
}

// Plan returns the plan with the given key.
func (c *Catalog) Plan(key PlanKey) (Plan, bool) {
	i, ok := c.planIndex[key]
	if !ok {
		return Plan{}, false
	}
	return c.plans[i].clone(), true
}

// Offers returns every offer, archived ones included, in catalog order.
func (c *Catalog) Offers() []Offer { return slices.Clone(c.offers) }

// Offer returns the offer with the given key, even if it is archived.
func (c *Catalog) Offer(key OfferKey) (Offer, bool) {
	i, ok := c.offerIndex[key]
	if !ok {
		return Offer{}, false
	}
	return c.offers[i], true
}

// PurchasableOffer returns an offer that a new subscriber may buy. It returns
// ErrUnknownOffer or ErrOfferArchived otherwise.
func (c *Catalog) PurchasableOffer(key OfferKey) (Offer, error) {
	offer, ok := c.Offer(key)
	if !ok {
		return Offer{}, ErrUnknownOffer
	}
	if offer.Archived {
		return Offer{}, ErrOfferArchived
	}
	return offer, nil
}

// Entitlements returns what access allows at now. A zero Access is a subject
// without a subscription, and gets the default plan.
//
// It checks the expiry itself, so paid access ends on time even if no event
// arrives. Access that contradicts itself or the catalog gets the default plan too.
func (c *Catalog) Entitlements(access Access, now time.Time) Entitlements {
	if c == nil {
		return Entitlements{}
	}
	if access.Reason == "" {
		access.Reason = ReasonNoSubscription
	}
	if access.Status == "" {
		access.Status = StatusNone
	}
	key := c.defaultPlan
	validUntil := time.Time{}
	if access.Reason == ReasonActive || access.Reason == ReasonRenewalPending {
		offer, known := c.Offer(access.Offer)
		until := latest(access.PaidThrough, access.GraceUntil)
		validUntil = earliest(access.ValidUntil, until, access.ObservedAt.Add(MaxAccessAge))
		switch {
		case access.Quarantined || access.Status != StatusActive || access.GraceUntil.After(access.PaidThrough.Add(RenewalGrace)):
			access.Reason, access.Quarantined = ReasonMalformed, true
		case !known || offer.Plan != access.Plan:
			access.Reason, access.Quarantined = ReasonUnknownPlan, true
		case !now.Before(until):
			access.Reason = ReasonPeriodElapsed
		case !now.Before(validUntil):
			access.Reason = ReasonStale
		case !now.Before(access.PaidThrough):
			key, access.Reason = access.Plan, ReasonRenewalPending
		default:
			key, access.Reason = access.Plan, ReasonActive
		}
	}
	if access.Reason != ReasonActive && access.Reason != ReasonRenewalPending {
		validUntil, access.PaidThrough, access.GraceUntil = time.Time{}, time.Time{}, time.Time{}
	}
	plan, _ := c.Plan(key)
	return Entitlements{
		Plan: key, Status: access.Status, Reason: access.Reason,
		Quarantined: access.Quarantined, Canceling: access.Canceling,
		PaidThrough: access.PaidThrough, GraceUntil: access.GraceUntil,
		ValidUntil: validUntil, ObservedAt: access.ObservedAt,
		features: plan.Features, limits: plan.Limits,
	}
}
