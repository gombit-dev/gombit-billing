package gombit_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gombit-dev/gombit/contract"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

func TestError(t *testing.T) {
	for name, test := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"forbidden":        {gombit.ErrForbidden, 403, "authorization"},
		"missing feature":  {billing.ErrEntitlementDenied, 403, gombit.CodePlanRequired},
		"unknown offer":    {billing.ErrUnknownOffer, 422, "validation_error"},
		"archived offer":   {billing.ErrOfferArchived, 422, "validation_error"},
		"open checkout":    {billing.ErrCheckoutOpen, 409, gombit.CodeCheckoutOpen},
		"closed checkout":  {billing.ErrCheckoutClosed, 409, gombit.CodeCheckoutClosed},
		"subscribed":       {billing.ErrAlreadySubscribed, 409, gombit.CodeAlreadySubscribed},
		"quarantined":      {billing.ErrQuarantined, 409, gombit.CodeReviewNeeded},
		"other request":    {billing.ErrConflict, 409, "conflict"},
		"no customer":      {billing.ErrNotFound, 404, "not_found"},
		"unknown state":    {billing.ErrUnavailable, 503, "dependency_unavailable"},
		"suspended":        {billing.ErrSalesSuspended, 503, "dependency_unavailable"},
		"not activated":    {billing.ErrNotActivated, 503, "dependency_unavailable"},
		"off":              {billing.ErrUnconfigured, 503, "dependency_unavailable"},
		"provider":         {&billing.ProviderError{Kind: billing.ProviderUnavailable}, 503, "dependency_unavailable"},
		"provider 404":     {errors.Join(billing.ErrUnavailable, billing.ErrNotFound), 503, "dependency_unavailable"},
		"anything else":    {errors.New("x"), 500, "internal"},
		"mismatched state": {billing.ErrNamespaceMismatch, 500, "internal"},
	} {
		t.Run(name, func(t *testing.T) {
			got := gombit.Error(context.Background(), fmt.Errorf("secret detail: %w", test.err))
			var envelope *contract.ErrorEnvelope
			if !errors.As(got, &envelope) || envelope.GetStatus() != test.status || envelope.Body.Code != test.code {
				t.Fatalf("Error = %+v, want %d %s", got, test.status, test.code)
			}
			if strings.Contains(envelope.Body.Message, "secret detail") {
				t.Errorf("message = %q", envelope.Body.Message)
			}
		})
	}
	if gombit.Error(context.Background(), nil) != nil {
		t.Error("an answer for no error")
	}
	own := huma.NewError(418, "the application's own")
	if got := gombit.Error(context.Background(), own); !errors.Is(got, own) {
		t.Errorf("Error = %v, want the application's own answer", got)
	}
}
