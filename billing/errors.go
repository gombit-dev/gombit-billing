package billing

import (
	"errors"
	"strings"
)

// Errors that callers can test for with errors.Is.
var (
	// ErrInvalidCatalog reports a catalog that cannot be used. The error is a *ValidationError.
	ErrInvalidCatalog = errors.New("billing: invalid catalog")
	// ErrInvalidBindings reports unusable offer bindings. The error is a *ValidationError.
	ErrInvalidBindings = errors.New("billing: invalid offer bindings")
	// ErrInvalidNamespace reports an incomplete or malformed Namespace.
	ErrInvalidNamespace = errors.New("billing: invalid namespace")
	// ErrInvalidSubject reports a malformed SubjectRef.
	ErrInvalidSubject = errors.New("billing: invalid subject")
	// ErrInvalidObservation reports an Observation without its customer or time.
	ErrInvalidObservation = errors.New("billing: invalid observation")
	// ErrUnconfigured reports settings that are missing or cannot work.
	ErrUnconfigured = errors.New("billing: not configured")
	// ErrSetupMismatch reports that the provider's configuration differs from the
	// catalog. The error is a *ValidationError.
	ErrSetupMismatch = errors.New("billing: the provider's setup does not match")
	// ErrNotActivated reports that the current configuration was not verified, so
	// nothing can be sold with it. See Service.Activate.
	ErrNotActivated = errors.New("billing: not activated")
	// ErrSalesSuspended reports that an operator has stopped all new sales of this
	// namespace. See Service.SuspendSales.
	ErrSalesSuspended = errors.New("billing: sales are suspended")
	// ErrNamespaceMismatch reports state that belongs to another merchant account,
	// mode or application.
	ErrNamespaceMismatch = errors.New("billing: namespace mismatch")
	// ErrUnknownOffer reports an offer key that the catalog does not have.
	ErrUnknownOffer = errors.New("billing: unknown offer")
	// ErrOfferArchived reports an offer that is kept for existing subscribers only.
	ErrOfferArchived = errors.New("billing: offer is archived")
	// ErrEntitlementDenied reports a feature that the subject's plan does not include.
	ErrEntitlementDenied = errors.New("billing: entitlement denied")
	// ErrInvalidRequest reports an argument that the Store cannot accept.
	ErrInvalidRequest = errors.New("billing: invalid request")
	// ErrConflict reports a write that contradicts what is already stored.
	ErrConflict = errors.New("billing: conflict")
	// ErrCheckoutOpen reports that the subject already has an unfinished checkout.
	ErrCheckoutOpen = errors.New("billing: another checkout is open")
	// ErrCheckoutClosed reports that the checkout of this request was paid, expired or
	// failed. A new checkout needs a new request key.
	ErrCheckoutClosed = errors.New("billing: the checkout is over")
	// ErrAlreadySubscribed reports that the subject has a subscription, which may be
	// unpaid or paused. The customer manages it in the Portal.
	ErrAlreadySubscribed = errors.New("billing: already subscribed")
	// ErrQuarantined reports a state that Billing does not resolve by itself. An
	// operator has to look at it.
	ErrQuarantined = errors.New("billing: quarantined")
	// ErrNotFound reports a row that does not exist in this namespace.
	ErrNotFound = errors.New("billing: not found")
	// ErrLeaseHeld reports that another worker holds the lease. Try again later.
	ErrLeaseHeld = errors.New("billing: lease is held")
	// ErrLeaseLost reports that the lease ended before the write. Nothing was
	// written. Discard the result and claim again.
	ErrLeaseLost = errors.New("billing: lease is lost")
	// ErrUnavailable reports that the answer is not known right now. It is not a
	// denial, and it must not be treated as the free plan.
	ErrUnavailable = errors.New("billing: unavailable")
)

// ProblemCode is a stable identifier of a configuration problem.
type ProblemCode string

// Codes of the problems that validation reports.
const (
	CodeInvalidJSON        ProblemCode = "invalid_json"
	CodeUnsupportedVersion ProblemCode = "unsupported_version"
	CodeInvalidKey         ProblemCode = "invalid_key"
	CodeInvalidLabel       ProblemCode = "invalid_label"
	CodeInvalidLimit       ProblemCode = "invalid_limit"
	CodeInvalidAmount      ProblemCode = "invalid_amount"
	CodeInvalidCurrency    ProblemCode = "invalid_currency"
	CodeInvalidInterval    ProblemCode = "invalid_interval"
	CodeInvalidPriceRef    ProblemCode = "invalid_price_ref"
	CodeInvalidProviderID  ProblemCode = "invalid_provider_id"
	CodeDuplicate          ProblemCode = "duplicate"
	CodeUnknownReference   ProblemCode = "unknown_reference"
	CodeArchivedReference  ProblemCode = "archived_reference"
	CodeMultipleFreePlans  ProblemCode = "multiple_free_plans"
	CodePaidDefaultPlan    ProblemCode = "paid_default_plan"
	CodeMissingBinding     ProblemCode = "missing_binding"
	CodeAccountMismatch    ProblemCode = "account_mismatch"
	CodeModeMismatch       ProblemCode = "mode_mismatch"
	CodePriceNotFound      ProblemCode = "price_not_found"
	CodePriceInactive      ProblemCode = "price_inactive"
	CodePriceMismatch      ProblemCode = "price_mismatch"
	CodeUnsupportedPrice   ProblemCode = "unsupported_price"
	CodePortalInactive     ProblemCode = "portal_inactive"
	CodeUnsupportedPortal  ProblemCode = "unsupported_portal"
)

// Problem is one reason why a configuration was rejected. Message never repeats
// a provider ID, since a secret may have been pasted in its place.
type Problem struct {
	Code    ProblemCode
	Path    string // for example "offers[1].plan"
	Message string
}

// ValidationError lists every problem found in a configuration.
type ValidationError struct {
	Problems []Problem
	kind     error
}

// Error lists the problems on one line.
func (e *ValidationError) Error() string {
	var b strings.Builder
	b.WriteString(e.kind.Error())
	for i, p := range e.Problems {
		b.WriteString([]string{": ", "; "}[min(i, 1)])
		if p.Path != "" {
			b.WriteString(p.Path + ": ")
		}
		b.WriteString(p.Message)
	}
	return b.String()
}

// Unwrap returns the sentinel error for the kind of configuration.
func (e *ValidationError) Unwrap() error { return e.kind }

type problems []Problem

func (p *problems) add(code ProblemCode, path, message string) {
	*p = append(*p, Problem{Code: code, Path: path, Message: message})
}

// err returns nil if there are no problems.
func (p problems) err(kind error) error {
	if len(p) == 0 {
		return nil
	}
	return &ValidationError{Problems: p, kind: kind}
}
