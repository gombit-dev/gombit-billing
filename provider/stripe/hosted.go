package stripe

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// CreateCustomer implements billing.Provider.
func (p *Provider) CreateCustomer(ctx context.Context, request billing.CustomerRequest) (billing.Customer, error) {
	c := call{name: "CreateCustomer", creates: true}
	if request.Operation.Validate() != nil {
		return billing.Customer{}, c.invalid("invalid_operation")
	}
	if err := c.ready(ctx); err != nil {
		return billing.Customer{}, err
	}
	params := &stripe.CustomerCreateParams{}
	params.AddMetadata(operationKey, string(request.Operation))
	params.SetIdempotencyKey(string(request.Operation))
	created, err := p.client.V1Customers.Create(ctx, params)
	if err != nil {
		return billing.Customer{}, c.failed(err)
	}
	if err := p.sameMode(c, created.Livemode); err != nil {
		return billing.Customer{}, err
	}
	customer := billing.Customer{ID: created.ID, Operation: billing.OperationID(created.Metadata[operationKey])}
	if !billing.ValidProviderID(customer.ID) || customer.Operation != request.Operation {
		return billing.Customer{}, c.unknown("unexpected_answer")
	}
	return customer, nil
}

// FindCustomers implements billing.Provider. Stripe's search lags behind, normally by
// less than a minute, and is not available to businesses in India.
func (p *Provider) FindCustomers(ctx context.Context, operation billing.OperationID) ([]billing.Customer, error) {
	c := call{name: "FindCustomers"}
	if operation.Validate() != nil { // also keeps the query below safe
		return nil, c.invalid("invalid_operation")
	}
	params := &stripe.CustomerSearchParams{}
	params.Query = "metadata['" + operationKey + "']:'" + string(operation) + "'"
	params.Limit = stripe.Int64(pageSize)
	customers, err := collect(ctx, c, func(ctx context.Context) *stripe.V1SearchList[*stripe.Customer] {
		return p.client.V1Customers.Search(ctx, params)
	})
	if err != nil {
		return nil, err
	}
	var found []billing.Customer
	for _, customer := range customers {
		if customer.Deleted || customer.Metadata[operationKey] != string(operation) {
			continue
		}
		if err := p.sameMode(c, customer.Livemode); err != nil {
			return nil, err
		}
		found = append(found, billing.Customer{ID: customer.ID, Operation: operation})
	}
	return found, nil
}

// CreateCheckout implements billing.Provider. Retries must repeat the same URLs:
// Stripe compares the parameters, and refuses a key that is used for others.
func (p *Provider) CreateCheckout(ctx context.Context, request billing.CheckoutRequest) (billing.Checkout, error) {
	c := call{name: "CreateCheckout", creates: true}
	switch {
	case request.Operation.Validate() != nil:
		return billing.Checkout{}, c.invalid("invalid_operation")
	case !billing.ValidProviderID(request.CustomerID) || !billing.ValidProviderID(request.PriceID):
		return billing.Checkout{}, c.invalid("invalid_id")
	case billing.ValidateReturnURL(request.SuccessURL, p.mode) != nil || billing.ValidateReturnURL(request.CancelURL, p.mode) != nil:
		return billing.Checkout{}, c.invalid("invalid_return_url")
	}
	if err := c.ready(ctx); err != nil {
		return billing.Checkout{}, err
	}
	operation := map[string]string{operationKey: string(request.Operation)}
	params := &stripe.CheckoutSessionCreateParams{
		Mode:     stripe.String(stripe.CheckoutSessionModeSubscription),
		Customer: stripe.String(request.CustomerID),
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{
			{Price: stripe.String(request.PriceID), Quantity: stripe.Int64(1)},
		},
		SuccessURL: stripe.String(request.SuccessURL), CancelURL: stripe.String(request.CancelURL),

		// Cards only, and always one: other methods can confirm a payment days later.
		// Link shows up next to cards unless it is turned off by itself.
		AllowedPaymentMethodTypes: stripe.StringSlice([]string{"card"}),
		PaymentMethodCollection:   stripe.String("always"),
		WalletOptions: &stripe.CheckoutSessionCreateWalletOptionsParams{
			Link: &stripe.CheckoutSessionCreateWalletOptionsLinkParams{Display: stripe.String("never")},
		},
		// These follow the account's settings if they are left out. The customer pays
		// the price of the offer, in its currency.
		AdaptivePricing:     &stripe.CheckoutSessionCreateAdaptivePricingParams{Enabled: stripe.Bool(false)},
		AllowPromotionCodes: stripe.Bool(false),

		Metadata:         operation,
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: operation},
	}
	params.SetIdempotencyKey(string(request.Operation))
	session, err := p.client.V1CheckoutSessions.Create(ctx, params)
	if err != nil {
		return billing.Checkout{}, c.failed(err)
	}
	checkout, err := p.checkout(c, session)
	if err != nil {
		return billing.Checkout{}, err
	}
	if checkout.Operation != request.Operation || checkout.CustomerID != request.CustomerID {
		return billing.Checkout{}, c.unknown("unexpected_answer")
	}
	return checkout, nil
}

// Checkout implements billing.Provider.
func (p *Provider) Checkout(ctx context.Context, id string) (billing.Checkout, error) {
	c := call{name: "Checkout"}
	if !billing.ValidProviderID(id) {
		return billing.Checkout{}, c.invalid("invalid_id")
	}
	session, err := p.client.V1CheckoutSessions.Retrieve(ctx, id, nil)
	if err != nil {
		return billing.Checkout{}, c.failed(err)
	}
	if session.ID != id {
		return billing.Checkout{}, c.unknown("unexpected_answer")
	}
	return p.checkout(c, session)
}

// FindCheckouts implements billing.Provider. It reads a list, which does not lag.
func (p *Provider) FindCheckouts(ctx context.Context, customerID string, operation billing.OperationID) ([]billing.Checkout, error) {
	c := call{name: "FindCheckouts"}
	if !billing.ValidProviderID(customerID) || operation.Validate() != nil {
		return nil, c.invalid("invalid_id")
	}
	params := &stripe.CheckoutSessionListParams{Customer: stripe.String(customerID)}
	params.Limit = stripe.Int64(pageSize)
	sessions, err := collect(ctx, c, func(ctx context.Context) *stripe.V1List[*stripe.CheckoutSession] {
		return p.client.V1CheckoutSessions.List(ctx, params)
	})
	if err != nil {
		return nil, err
	}
	var found []billing.Checkout
	for _, session := range sessions {
		if session.Metadata[operationKey] != string(operation) {
			continue
		}
		checkout, err := p.checkout(c, session)
		if err != nil {
			return nil, err
		}
		found = append(found, checkout)
	}
	return found, nil
}

func (p *Provider) checkout(c call, session *stripe.CheckoutSession) (billing.Checkout, error) {
	if err := p.sameMode(c, session.Livemode); err != nil {
		return billing.Checkout{}, err
	}
	checkout := billing.Checkout{
		ID: session.ID, Operation: billing.OperationID(session.Metadata[operationKey]),
		Status: billing.CheckoutStatus(session.Status), ExpiresAt: unix(session.ExpiresAt),
	}
	if session.Customer != nil {
		checkout.CustomerID = session.Customer.ID
	}
	if session.Subscription != nil {
		checkout.SubscriptionID = session.Subscription.ID
	}
	usable := billing.ValidProviderID(session.ID) && session.Mode == stripe.CheckoutSessionModeSubscription
	switch checkout.Status {
	case billing.CheckoutOpen:
		checkout.URL = session.URL
		usable = usable && strings.HasPrefix(session.URL, "https://")
	case billing.CheckoutComplete, billing.CheckoutExpired:
	default:
		usable = false
	}
	if !usable {
		return billing.Checkout{}, c.unknown("unexpected_answer")
	}
	return checkout, nil
}

// CreatePortal implements billing.Provider. Its links expire by themselves, so
// creating one twice is harmless.
func (p *Provider) CreatePortal(ctx context.Context, request billing.PortalRequest) (billing.Portal, error) {
	c := call{name: "CreatePortal"}
	if !billing.ValidProviderID(request.CustomerID) {
		return billing.Portal{}, c.invalid("invalid_id")
	}
	if billing.ValidateReturnURL(request.ReturnURL, p.mode) != nil {
		return billing.Portal{}, c.invalid("invalid_return_url")
	}
	session, err := p.client.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer: stripe.String(request.CustomerID), Configuration: stripe.String(p.portalID),
		ReturnURL: stripe.String(request.ReturnURL),
	})
	var answer *stripe.Error
	if errors.As(err, &answer) && answer.Param == "configuration" {
		return billing.Portal{}, c.fail(billing.ProviderMisconfigured, string(answer.Code))
	}
	if err != nil {
		return billing.Portal{}, c.failed(err)
	}
	if err := p.sameMode(c, session.Livemode); err != nil {
		return billing.Portal{}, err
	}
	if session.Customer != request.CustomerID || !strings.HasPrefix(session.URL, "https://") {
		return billing.Portal{}, c.unknown("unexpected_answer")
	}
	return billing.Portal{URL: session.URL}, nil
}

// unix converts Stripe's seconds, where 0 means that there is no time.
func unix(seconds int64) time.Time {
	if seconds == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}
