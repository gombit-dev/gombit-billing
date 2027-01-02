package gombit

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gombit-dev/gombit/contract"

	"github.com/gombit-dev/gombit-billing/billing"
)

// ErrForbidden is what an application's SubjectFunc returns if the user may not do it.
var ErrForbidden = errors.New("billing: forbidden")

// Values of error.code that tell the client what to do next. The others are Gombit's own.
const (
	CodePlanRequired      = "plan_required"      // offer an upgrade
	CodeCheckoutOpen      = "checkout_open"      // a checkout for another offer is open
	CodeCheckoutClosed    = "checkout_closed"    // start again with a new request_key
	CodeAlreadySubscribed = "already_subscribed" // open the Portal
	CodeReviewNeeded      = "billing_review"     // an operator has to look at it
)

// Error turns an error of Billing into an answer in Gombit's format, for the application's
// own handlers: a missing feature becomes a 403, and an unknown state a 503. It returns
// answers as they are. Anything it does not know is a 500, without the error's text.
func Error(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if answer := huma.StatusError(nil); errors.As(err, &answer) {
		return err
	}
	conflict := func(code, message string) *contract.ErrorEnvelope {
		envelope := contract.Conflict(message)
		envelope.Body.Code = code
		return envelope
	}
	const offerMessage = "this offer is not for sale"
	unavailable := contract.DependencyUnavailable("billing is not available right now; try again later")
	var failure *billing.ProviderError
	var answer *contract.ErrorEnvelope
	switch {
	case errors.Is(err, ErrForbidden):
		answer = contract.Authorization("you may not do this")
	case errors.Is(err, billing.ErrEntitlementDenied):
		answer = contract.Authorization("the current plan does not include this")
		answer.Body.Code = CodePlanRequired
	// Before the others: a lost race can also match a more specific error.
	case errors.Is(err, billing.ErrUnavailable), errors.Is(err, billing.ErrNotActivated), errors.Is(err, billing.ErrSalesSuspended),
		errors.Is(err, billing.ErrUnconfigured), errors.As(err, &failure):
		answer = unavailable
	case errors.Is(err, billing.ErrUnknownOffer), errors.Is(err, billing.ErrOfferArchived):
		answer = contract.Validation(offerMessage, map[string][]string{"offer": {offerMessage}})
	case errors.Is(err, billing.ErrCheckoutOpen):
		answer = conflict(CodeCheckoutOpen, "a checkout for another offer is still open; finish that one, or wait until it expires")
	case errors.Is(err, billing.ErrCheckoutClosed):
		answer = conflict(CodeCheckoutClosed, "this checkout is over; start a new one")
	case errors.Is(err, billing.ErrAlreadySubscribed):
		answer = conflict(CodeAlreadySubscribed, "there is a subscription already; manage it instead")
	case errors.Is(err, billing.ErrQuarantined):
		answer = conflict(CodeReviewNeeded, "this account's billing needs a review; contact support")
	case errors.Is(err, billing.ErrConflict):
		answer = contract.Conflict("the request_key was used for another offer")
	case errors.Is(err, billing.ErrNotFound):
		answer = contract.NotFound("there is no subscription to manage")
	default:
		answer = contract.Internal("billing request failed")
	}
	return contract.WithContext(ctx, answer)
}
