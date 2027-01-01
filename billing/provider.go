package billing

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Provider is a payment provider as the v0.1 flows need it. It may still change
// while those flows are written.
//
// Every error is a *ProviderError. Methods that create something send the operation
// ID as the provider's idempotency key and as correlation metadata.
type Provider interface {
	CreateCustomer(context.Context, CustomerRequest) (Customer, error)
	// FindCustomers returns the customers created by an operation. The provider's
	// index can lag behind, so an empty result does not prove that none exists.
	FindCustomers(context.Context, OperationID) ([]Customer, error)

	CreateCheckout(context.Context, CheckoutRequest) (Checkout, error)
	Checkout(ctx context.Context, id string) (Checkout, error)
	// FindCheckouts returns the customer's checkouts created by an operation.
	FindCheckouts(ctx context.Context, customerID string, operation OperationID) ([]Checkout, error)

	CreatePortal(context.Context, PortalRequest) (Portal, error)

	// Subscriptions returns the current state of all the customer's subscriptions,
	// ended ones included.
	Subscriptions(ctx context.Context, customerID string) (SubscriptionList, error)

	// Fingerprint identifies the credentials and settings in use without revealing
	// them. It does not ask the provider.
	Fingerprint() string
	// Inspect reads the merchant's configuration and the given prices.
	Inspect(ctx context.Context, priceIDs []string) (ProviderSetup, error)
}

// OperationID identifies one intended write. It is stored before the write and
// used again for every retry. It must not contain personal data.
type OperationID string

var operationIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Validate reports whether the ID can be sent to a provider.
func (id OperationID) Validate() error {
	if !operationIDPattern.MatchString(string(id)) {
		return fmt.Errorf("billing: operation ID must be 1 to 64 letters, digits, hyphens or underscores")
	}
	return nil
}

// CustomerRequest creates a customer. The subject is not sent: the application's
// database links the two.
type CustomerRequest struct {
	Operation OperationID
}

// Customer is a customer at the provider.
type Customer struct {
	ID        string
	Operation OperationID
}

// CheckoutRequest starts a hosted checkout for one subscription. Every field comes
// from the server's configuration and state, never from the browser.
type CheckoutRequest struct {
	Operation  OperationID
	CustomerID string
	PriceID    string
	SuccessURL string
	CancelURL  string
}

// CheckoutStatus is the state of a hosted checkout.
type CheckoutStatus string

// The checkout states. CheckoutComplete does not grant access.
const (
	CheckoutOpen     CheckoutStatus = "open"
	CheckoutComplete CheckoutStatus = "complete"
	CheckoutExpired  CheckoutStatus = "expired"
)

// Checkout is a hosted checkout.
type Checkout struct {
	ID             string
	Operation      OperationID
	CustomerID     string
	SubscriptionID string // empty until the provider creates it
	Status         CheckoutStatus
	URL            string
	ExpiresAt      time.Time
}

// PortalRequest opens the provider's hosted management page.
type PortalRequest struct {
	CustomerID string
	ReturnURL  string
}

// Portal is a short-lived link to the hosted management page.
type Portal struct {
	URL string
}

// ProviderErrorKind says what a failed call means for the next step.
type ProviderErrorKind string

// The kinds of provider error.
const (
	// ProviderUnavailable means nothing was written. Retry with the same operation.
	ProviderUnavailable ProviderErrorKind = "unavailable"
	// ProviderRateLimited means nothing was written. Retry later with the same operation.
	ProviderRateLimited ProviderErrorKind = "rate_limited"
	// ProviderAmbiguous means a write may have happened. Retry with the same
	// operation or look the object up; never start a new operation. The provider may
	// repeat the same error for as long as it remembers the operation. It also refuses
	// an operation that comes back with other parameters, and the first request may
	// have succeeded.
	ProviderAmbiguous ProviderErrorKind = "ambiguous"
	// ProviderRejected means the request was refused. Retrying it does not help.
	ProviderRejected ProviderErrorKind = "rejected"
	// ProviderNotFound means the object does not exist in this account and mode.
	ProviderNotFound ProviderErrorKind = "not_found"
	// ProviderMisconfigured means the credentials or the account are wrong. Nothing
	// was written.
	ProviderMisconfigured ProviderErrorKind = "misconfigured"
)

// ProviderError is a failed provider call. It holds no provider message, request
// or response, since those can contain secrets and personal data.
type ProviderError struct {
	Kind ProviderErrorKind
	Call string // the Provider method
	Code string // the provider's own error code, if it has one
}

// Error describes the failure without provider content.
func (e *ProviderError) Error() string {
	message := fmt.Sprintf("billing: provider call %s: %s", e.Call, e.Kind)
	if e.Code != "" {
		message += " (" + e.Code + ")"
	}
	return message
}

// errRateLimited is matched by every ProviderError of that kind, also in a joined error.
var errRateLimited = errors.New("billing: rate limited")

// Is makes errors that may pass with time match ErrUnavailable.
func (e *ProviderError) Is(target error) bool {
	return target == errRateLimited && e.Kind == ProviderRateLimited || target == ErrUnavailable &&
		(e.Kind == ProviderUnavailable || e.Kind == ProviderRateLimited || e.Kind == ProviderAmbiguous)
}
