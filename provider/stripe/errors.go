package stripe

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// call is one Provider method, for classifying its failures.
type call struct {
	name string
	// creates is set if running the request twice would create two objects.
	creates bool
}

var codePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func (c call) fail(kind billing.ProviderErrorKind, code string) error {
	if !codePattern.MatchString(code) {
		code = ""
	}
	return &billing.ProviderError{Kind: kind, Call: c.name, Code: code}
}

// unknown is a request without a usable answer.
func (c call) unknown(code string) error {
	if c.creates {
		return c.fail(billing.ProviderAmbiguous, code)
	}
	return c.fail(billing.ProviderUnavailable, code)
}

func (c call) invalid(what string) error { return c.fail(billing.ProviderRejected, what) }

// ready keeps a request that is not going to be sent from looking ambiguous.
func (c call) ready(ctx context.Context) error {
	if ctx.Err() != nil {
		return c.fail(billing.ProviderUnavailable, "context_ended")
	}
	return nil
}

// failed classifies an error of the SDK. It keeps only the error code: messages can
// repeat what was sent.
func (c call) failed(err error) error {
	var unsent *notSentError
	if errors.As(err, &unsent) {
		return c.fail(billing.ProviderUnavailable, "not_sent")
	}
	var answer *stripe.Error
	if !errors.As(err, &answer) {
		return c.unknown("") // no answer, or not one from Stripe's API
	}
	code := string(answer.Code)
	if code == "" {
		code = string(answer.Type)
	}
	status := answer.HTTPStatusCode
	switch {
	case status == http.StatusTooManyRequests:
		return c.fail(billing.ProviderRateLimited, code)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return c.fail(billing.ProviderMisconfigured, code)
	case status >= 500 || status == http.StatusConflict || status == http.StatusFailedDependency:
		return c.unknown(code)
	case c.creates && answer.Type == stripe.ErrorTypeIdempotency:
		// The key was used with other parameters, so an earlier request ran.
		return c.unknown(code)
	case !c.creates && (status == http.StatusNotFound || answer.Code == stripe.ErrorCodeResourceMissing):
		return c.fail(billing.ProviderNotFound, code)
	}
	return c.fail(billing.ProviderRejected, code)
}

// sameMode refuses an object of the other mode, which the key should never see.
func (p *Provider) sameMode(c call, livemode bool) error {
	if modeOf(livemode) != p.mode {
		if c.creates {
			return c.unknown("livemode_mismatch") // it was created, wherever that is
		}
		return c.fail(billing.ProviderMisconfigured, "livemode_mismatch")
	}
	return nil
}
