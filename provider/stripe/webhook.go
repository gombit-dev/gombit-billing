package stripe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"

	"github.com/gombit-dev/gombit-billing/billing"
)

// DefaultMaxBody is the largest webhook body that is read unless WebhookConfig says
// otherwise.
const DefaultMaxBody = 1 << 20

// APIVersion is the version that the webhook endpoint has to be created with.
const APIVersion = stripe.APIVersion

// WebhookConfig describes the webhook endpoint that was created in the Stripe account.
type WebhookConfig struct {
	// Namespace names the account and mode in which the endpoint was created.
	Namespace billing.Namespace
	// Secret is the endpoint's signing secret ("whsec_…"). It is not the secret key.
	Secret Secret
	// PreviousSecret is accepted as well. Set it while the secret is being rolled, which
	// takes up to seven days, and remove it afterwards.
	PreviousSecret Secret
	// MaxBody is the largest body in bytes, DefaultMaxBody if zero.
	MaxBody int64
	// Report gets every delivery that was not accepted, if it is set. It is called for
	// requests that anyone can send, so do not raise an alarm for each one.
	Report func(error)
}

// Webhook verifies the events that Stripe delivers. It is safe for concurrent use.
type Webhook struct {
	namespace billing.Namespace
	secrets   []string
	maxBody   int64
	report    func(error)
}

// Why a delivery was refused. None of them stores anything.
var (
	ErrTooLarge         = errors.New("the body is too large")
	ErrSignature        = errors.New("the signature is missing or not valid")
	ErrTooOld           = errors.New("the signature is too old")
	ErrMalformed        = errors.New("the event is malformed")
	ErrAPIVersion       = errors.New("the event has another API version: create the endpoint with version " + APIVersion)
	ErrWrongEnvironment = errors.New("the event belongs to another mode or account")
)

// NewWebhook returns a Webhook. It sends nothing.
func NewWebhook(config WebhookConfig) (*Webhook, error) {
	if err := checkNamespace(config.Namespace); err != nil {
		return nil, err
	}
	if config.MaxBody < 0 {
		return nil, fmt.Errorf("%w: the body limit is negative", billing.ErrUnconfigured)
	}
	w := &Webhook{namespace: config.Namespace, maxBody: config.MaxBody, report: config.Report}
	if w.maxBody == 0 {
		w.maxBody = DefaultMaxBody
	}
	if w.report == nil {
		w.report = func(error) {}
	}
	for i, secret := range []Secret{config.Secret, config.PreviousSecret} {
		if i > 0 && secret == "" {
			continue
		}
		if !webhookSecretPattern.MatchString(string(secret)) {
			return nil, fmt.Errorf("%w: a Stripe signing secret starts with whsec_", billing.ErrUnconfigured)
		}
		w.secrets = append(w.secrets, string(secret))
	}
	return w, nil
}

// Handler receives the deliveries for service. It answers 2xx only when the event is
// stored, or when Billing has no use for it. It never asks Stripe anything.
//
// It needs the body exactly as it was sent, and no user authentication: the signature
// proves the sender.
func (w *Webhook) Handler(service *billing.Service) (http.Handler, error) {
	if service == nil || service.Namespace() != w.namespace {
		return nil, fmt.Errorf("%w: the webhook and the service have different namespaces", billing.ErrUnconfigured)
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			rw.Header().Set("Allow", http.MethodPost)
			http.Error(rw, "use POST", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, w.maxBody))
		if err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				w.refuse(rw, http.StatusRequestEntityTooLarge, ErrTooLarge)
				return
			}
			w.refuse(rw, http.StatusBadRequest, errors.New("the body could not be read"))
			return
		}
		event, relevant, err := w.Event(body, r.Header.Get("Stripe-Signature"))
		if err != nil {
			w.refuse(rw, http.StatusBadRequest, err)
			return
		}
		if relevant {
			if _, err := service.Receive(r.Context(), event); err != nil {
				w.report(fmt.Errorf("stripe webhook: event %s was not stored: %w", event.ID, err))
				http.Error(rw, "not stored, deliver it again", http.StatusServiceUnavailable)
				return
			}
		}
		rw.WriteHeader(http.StatusOK)
	}), nil
}

// refuse says why, since Stripe shows the answer to the account's owner.
func (w *Webhook) refuse(rw http.ResponseWriter, status int, reason error) {
	w.report(fmt.Errorf("stripe webhook: refused: %w", reason))
	http.Error(rw, reason.Error(), status)
}

// Event verifies a delivery and returns what it refers to. It returns false for a
// genuine event that Billing has no use for. The event's content proves nothing about
// the current state, so none of it is returned.
func (w *Webhook) Event(body []byte, signature string) (billing.Event, bool, error) {
	event, err := w.verify(body, signature)
	if err != nil {
		return billing.Event{}, false, err
	}
	if modeOf(event.Livemode) != w.namespace.Mode {
		return billing.Event{}, false, ErrWrongEnvironment
	}
	// Both are set for events of connected accounts, which Billing does not support.
	for _, account := range []string{event.Account, event.Context} {
		if account != "" && account != w.namespace.Account {
			return billing.Event{}, false, ErrWrongEnvironment
		}
	}
	read, ok := readers[event.Type]
	if !ok {
		return billing.Event{}, false, nil
	}
	if event.Data == nil || !billing.ValidProviderID(event.ID) {
		return billing.Event{}, false, ErrMalformed
	}
	result := billing.Event{ID: event.ID, Type: string(event.Type)}
	relevant, err := read(event.Data.Raw, &result)
	if err != nil || relevant && !validReferences(result) {
		return billing.Event{}, false, ErrMalformed
	}
	if !relevant {
		return billing.Event{}, false, nil
	}
	return result, true, nil
}

// verify drops the SDK's errors, which can describe the signing secret and the body.
func (w *Webhook) verify(body []byte, signature string) (stripe.Event, error) {
	for _, secret := range w.secrets {
		event, err := webhook.ConstructEvent(body, signature, secret)
		switch {
		case err == nil:
			return event, nil
		case errors.Is(err, webhook.ErrTooOld):
			return stripe.Event{}, ErrTooOld
		case errors.Is(err, webhook.ErrNoValidSignature), errors.Is(err, webhook.ErrNotSigned), errors.Is(err, webhook.ErrInvalidHeader):
			continue
		}
		// The signature is right. What is left is the version, if it is an event at all. Do not
		// use what the SDK returns with an error: that depends on the version of Go.
		var parsed stripe.Event
		if json.Unmarshal(body, &parsed) != nil || parsed.Object != "event" {
			return stripe.Event{}, ErrMalformed
		}
		return stripe.Event{}, ErrAPIVersion
	}
	return stripe.Event{}, ErrSignature
}

// validReferences requires a customer: without one there is nothing to look at.
func validReferences(event billing.Event) bool {
	return billing.ValidProviderID(event.CustomerID) &&
		(event.SubscriptionID == "" || billing.ValidProviderID(event.SubscriptionID)) &&
		(event.CheckoutID == "" || billing.ValidProviderID(event.CheckoutID))
}

// readers holds every event that can mean a change of access. Each one reads only the
// IDs, and reports whether the object can belong to a subscription.
var readers = map[stripe.EventType]func(json.RawMessage, *billing.Event) (bool, error){
	stripe.EventTypeCheckoutSessionCompleted:             readCheckout,
	stripe.EventTypeCheckoutSessionExpired:               readCheckout,
	stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded: readCheckout,
	stripe.EventTypeCheckoutSessionAsyncPaymentFailed:    readCheckout,
	stripe.EventTypeCustomerSubscriptionCreated:          readSubscription,
	stripe.EventTypeCustomerSubscriptionUpdated:          readSubscription,
	stripe.EventTypeCustomerSubscriptionDeleted:          readSubscription,
	stripe.EventTypeCustomerSubscriptionPaused:           readSubscription,
	stripe.EventTypeCustomerSubscriptionResumed:          readSubscription,
	stripe.EventTypeInvoicePaid:                          readInvoice,
	stripe.EventTypeInvoicePaymentFailed:                 readInvoice,
}

// EventTypes returns the events that the endpoint has to be subscribed to, sorted.
func EventTypes() []string {
	types := make([]string, 0, len(readers))
	for name := range readers {
		types = append(types, string(name))
	}
	slices.Sort(types)
	return types
}

func readCheckout(raw json.RawMessage, event *billing.Event) (bool, error) {
	var session stripe.CheckoutSession
	if err := unmarshal(raw, &session, &session.Object, "checkout.session"); err != nil {
		return false, err
	}
	if session.Mode != stripe.CheckoutSessionModeSubscription {
		return false, nil // the account may sell other things, also without a customer
	}
	event.CheckoutID = session.ID
	event.CustomerID = customerID(session.Customer)
	if session.Subscription != nil {
		event.SubscriptionID = session.Subscription.ID
	}
	// Billing's own sessions always have a customer, those of others may not.
	return event.CustomerID != "", requireID(session.ID)
}

func readSubscription(raw json.RawMessage, event *billing.Event) (bool, error) {
	var subscription stripe.Subscription
	if err := unmarshal(raw, &subscription, &subscription.Object, "subscription"); err != nil {
		return false, err
	}
	event.SubscriptionID = subscription.ID
	event.CustomerID = customerID(subscription.Customer)
	if event.CustomerID == "" && subscription.CustomerAccount != "" {
		return false, nil // Billing only creates customers, which are something else
	}
	return true, requireID(subscription.ID)
}

func readInvoice(raw json.RawMessage, event *billing.Event) (bool, error) {
	var invoice stripe.Invoice
	if err := unmarshal(raw, &invoice, &invoice.Object, "invoice"); err != nil {
		return false, err
	}
	event.CustomerID = customerID(invoice.Customer)
	if invoice.Parent == nil || invoice.Parent.SubscriptionDetails == nil || invoice.Parent.SubscriptionDetails.Subscription == nil {
		return false, nil // not for a subscription
	}
	if event.CustomerID == "" && invoice.CustomerAccount != "" {
		return false, nil
	}
	event.SubscriptionID = invoice.Parent.SubscriptionDetails.Subscription.ID
	return true, requireID(event.SubscriptionID)
}

// unmarshal also checks that the object is what the event's type promises.
func unmarshal(raw json.RawMessage, target any, object *string, want string) error {
	if err := json.Unmarshal(raw, target); err != nil {
		return err
	}
	if *object != want {
		return ErrMalformed
	}
	return nil
}

func requireID(id string) error {
	if id == "" {
		return ErrMalformed
	}
	return nil
}

func customerID(customer *stripe.Customer) string {
	if customer == nil {
		return ""
	}
	return customer.ID
}
