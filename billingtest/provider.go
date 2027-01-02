package billingtest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
)

// IdempotencyWindow is how long Provider remembers an operation. Stripe promises at
// least this long.
const IdempotencyWindow = 24 * time.Hour

// The provider methods, for Fail and Calls.
const (
	OpCreateCustomer = "CreateCustomer"
	OpFindCustomers  = "FindCustomers"
	OpCreateCheckout = "CreateCheckout"
	OpCheckout       = "Checkout"
	OpFindCheckouts  = "FindCheckouts"
	OpCreatePortal   = "CreatePortal"
	OpSubscriptions  = "Subscriptions"
	OpInspect        = "Inspect"
)

// Fault is one scripted failure.
type Fault struct {
	Kind billing.ProviderErrorKind
	// AfterWrite fails the call after the object was created, like a lost response.
	AfterWrite bool
	// Stored makes every retry of the operation fail the same way until its key
	// expires, as Stripe does after a 500. Nothing is created.
	Stored bool
}

// Provider is an in-memory billing.Provider. It is safe for concurrent use.
type Provider struct {
	clock billing.Clock

	mu            sync.Mutex
	nextID        int
	faults        map[string][]Fault
	calls         map[string]int
	replays       map[billing.OperationID]replay
	customers     []billing.Customer
	checkouts     []billing.Checkout
	subscriptions map[string][]billing.Subscription
	requests      []billing.CheckoutRequest
	portals       []billing.PortalRequest
	fingerprint   string
	setup         billing.ProviderSetup
}

var _ billing.Provider = (*Provider)(nil)

type replay struct {
	at      time.Time
	request any
	result  any
	err     error
}

// NewProvider returns an empty Provider that reads the time from clock.
func NewProvider(clock billing.Clock) *Provider {
	return &Provider{
		clock: clock, faults: map[string][]Fault{}, calls: map[string]int{},
		replays: map[billing.OperationID]replay{}, subscriptions: map[string][]billing.Subscription{}, fingerprint: "fake",
	}
}

// Fail queues faults for the next calls of one method, one fault per call.
func (p *Provider) Fail(call string, faults ...Fault) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults[call] = append(p.faults[call], faults...)
}

// Calls returns how often a method was called, failed calls included.
func (p *Provider) Calls(call string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[call]
}

// SetCheckout changes a checkout as the customer or the provider would. It panics
// if the checkout does not exist.
func (p *Provider) SetCheckout(id string, status billing.CheckoutStatus, subscriptionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.checkouts, func(c billing.Checkout) bool { return c.ID == id })
	if i < 0 {
		panic("billingtest: no checkout " + id)
	}
	p.checkouts[i].Status, p.checkouts[i].SubscriptionID = status, subscriptionID
}

// SetSubscriptions replaces the subscriptions of a customer.
func (p *Provider) SetSubscriptions(customerID string, subscriptions ...billing.Subscription) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subscriptions[customerID] = cloneSubscriptions(subscriptions)
}

// SetSetup sets what Inspect returns.
func (p *Provider) SetSetup(setup billing.ProviderSetup) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.setup = cloneSetup(setup)
}

// SetFingerprint changes the credentials or settings that the provider seems to use.
func (p *Provider) SetFingerprint(fingerprint string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fingerprint = fingerprint
}

// Customers returns every customer that exists.
func (p *Provider) Customers() []billing.Customer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.customers)
}

// Checkouts returns every checkout that exists, oldest first.
func (p *Provider) Checkouts() []billing.Checkout {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.checkouts)
}

// CheckoutRequests returns the requests behind Checkouts.
func (p *Provider) CheckoutRequests() []billing.CheckoutRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// PortalRequests returns the requests of every Portal that was created.
func (p *Provider) PortalRequests() []billing.PortalRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.portals)
}

// Fingerprint implements billing.Provider.
func (p *Provider) Fingerprint() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fingerprint
}

// Inspect implements billing.Provider. It leaves out the prices that were not asked for.
func (p *Provider) Inspect(ctx context.Context, priceIDs []string) (billing.ProviderSetup, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpInspect); err != nil {
		return billing.ProviderSetup{}, err
	}
	setup := cloneSetup(p.setup)
	setup.Prices = slices.DeleteFunc(setup.Prices, func(price billing.ProviderPrice) bool {
		return !slices.Contains(priceIDs, price.ID)
	})
	return setup, nil
}

// CreateCustomer implements billing.Provider.
func (p *Provider) CreateCustomer(ctx context.Context, request billing.CustomerRequest) (billing.Customer, error) {
	return create(ctx, p, OpCreateCustomer, request.Operation, request, func() (billing.Customer, error) {
		customer := billing.Customer{ID: p.id("cus"), Operation: request.Operation}
		p.customers = append(p.customers, customer)
		return customer, nil
	})
}

// FindCustomers implements billing.Provider.
func (p *Provider) FindCustomers(ctx context.Context, operation billing.OperationID) ([]billing.Customer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpFindCustomers); err != nil {
		return nil, err
	}
	var found []billing.Customer
	for _, c := range p.customers {
		if c.Operation == operation {
			found = append(found, c)
		}
	}
	return found, nil
}

// CreateCheckout implements billing.Provider.
func (p *Provider) CreateCheckout(ctx context.Context, request billing.CheckoutRequest) (billing.Checkout, error) {
	return create(ctx, p, OpCreateCheckout, request.Operation, request, func() (billing.Checkout, error) {
		if !p.hasCustomer(request.CustomerID) {
			return billing.Checkout{}, failure(OpCreateCheckout, billing.ProviderRejected)
		}
		id := p.id("cs")
		checkout := billing.Checkout{
			ID: id, Operation: request.Operation, CustomerID: request.CustomerID,
			Status: billing.CheckoutOpen, URL: "https://provider.invalid/checkout/" + id,
			ExpiresAt: p.clock.Now().Add(24 * time.Hour),
		}
		p.checkouts = append(p.checkouts, checkout)
		p.requests = append(p.requests, request)
		return checkout, nil
	})
}

// Checkout implements billing.Provider.
func (p *Provider) Checkout(ctx context.Context, id string) (billing.Checkout, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpCheckout); err != nil {
		return billing.Checkout{}, err
	}
	for _, c := range p.checkouts {
		if c.ID == id {
			return p.current(c), nil
		}
	}
	return billing.Checkout{}, failure(OpCheckout, billing.ProviderNotFound)
}

// FindCheckouts implements billing.Provider.
func (p *Provider) FindCheckouts(ctx context.Context, customerID string, operation billing.OperationID) ([]billing.Checkout, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpFindCheckouts); err != nil {
		return nil, err
	}
	var found []billing.Checkout
	for _, c := range p.checkouts {
		if c.CustomerID == customerID && c.Operation == operation {
			found = append(found, p.current(c))
		}
	}
	return found, nil
}

// CreatePortal implements billing.Provider.
func (p *Provider) CreatePortal(ctx context.Context, request billing.PortalRequest) (billing.Portal, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpCreatePortal); err != nil {
		return billing.Portal{}, err
	}
	if !p.hasCustomer(request.CustomerID) {
		return billing.Portal{}, failure(OpCreatePortal, billing.ProviderNotFound)
	}
	p.portals = append(p.portals, request)
	return billing.Portal{URL: "https://provider.invalid/portal/" + request.CustomerID}, nil
}

// Subscriptions implements billing.Provider.
func (p *Provider) Subscriptions(ctx context.Context, customerID string) (billing.SubscriptionList, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.read(ctx, OpSubscriptions); err != nil {
		return billing.SubscriptionList{}, err
	}
	if !p.hasCustomer(customerID) {
		return billing.SubscriptionList{}, failure(OpSubscriptions, billing.ProviderNotFound)
	}
	return billing.SubscriptionList{Complete: true, Items: cloneSubscriptions(p.subscriptions[customerID])}, nil
}

// create runs a write with the provider's idempotency rules.
func create[T any](
	ctx context.Context, p *Provider, call string, operation billing.OperationID, request any, write func() (T, error),
) (T, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var zero T
	fault, err := p.begin(ctx, call)
	if err != nil {
		return zero, err
	}
	if operation.Validate() != nil {
		return zero, failure(call, billing.ProviderRejected)
	}
	if fault != nil && !fault.AfterWrite && !fault.Stored {
		return zero, failure(call, fault.Kind)
	}

	now := p.clock.Now()
	known, ok := p.replays[operation]
	if !ok || now.Sub(known.at) >= IdempotencyWindow {
		known = replay{at: now, request: request}
		if fault != nil && fault.Stored {
			known.err = failure(call, fault.Kind)
		} else {
			result, err := write()
			if err != nil {
				return zero, err // refused before it ran, so the key is not used up
			}
			known.result = result
		}
		p.replays[operation] = known
	}
	if known.request != request {
		// Refused, also for another kind of object. But the first request with this key may have created something.
		return zero, failure(call, billing.ProviderAmbiguous)
	}
	if known.err != nil {
		return zero, known.err
	}
	if fault != nil {
		return zero, failure(call, fault.Kind)
	}
	return known.result.(T), nil
}

// read starts a call that writes nothing, so every fault simply fails it.
func (p *Provider) read(ctx context.Context, call string) error {
	fault, err := p.begin(ctx, call)
	if err == nil && fault != nil {
		err = failure(call, fault.Kind)
	}
	return err
}

// begin counts the call and takes its scripted fault.
func (p *Provider) begin(ctx context.Context, call string) (*Fault, error) {
	p.calls[call]++
	if ctx.Err() != nil {
		return nil, failure(call, billing.ProviderUnavailable)
	}
	queue := p.faults[call]
	if len(queue) == 0 {
		return nil, nil
	}
	p.faults[call] = queue[1:]
	return &queue[0], nil
}

func (p *Provider) id(prefix string) string {
	p.nextID++
	return fmt.Sprintf("%s_fake_%d", prefix, p.nextID)
}

func (p *Provider) hasCustomer(id string) bool {
	return slices.ContainsFunc(p.customers, func(c billing.Customer) bool { return c.ID == id })
}

// current returns the checkout as it is now: an open one expires on time.
func (p *Provider) current(c billing.Checkout) billing.Checkout {
	if c.Status == billing.CheckoutOpen && !p.clock.Now().Before(c.ExpiresAt) {
		c.Status = billing.CheckoutExpired
	}
	return c
}

func cloneSubscriptions(subscriptions []billing.Subscription) []billing.Subscription {
	clones := slices.Clone(subscriptions)
	for i := range clones {
		clones[i].Items = slices.Clone(clones[i].Items)
	}
	return clones
}

func cloneSetup(setup billing.ProviderSetup) billing.ProviderSetup {
	setup.Prices = slices.Clone(setup.Prices)
	for i := range setup.Prices {
		setup.Prices[i].Unsupported = slices.Clone(setup.Prices[i].Unsupported)
	}
	setup.Portal.SwitchPrices = slices.Clone(setup.Portal.SwitchPrices)
	setup.Portal.Unsupported = slices.Clone(setup.Portal.Unsupported)
	return setup
}

func failure(call string, kind billing.ProviderErrorKind) error {
	return &billing.ProviderError{Call: call, Kind: kind}
}

// PaidItem returns the item of a subscription whose current period, from start to end, is paid.
func PaidItem(priceID string, start, end time.Time) billing.SubscriptionItem {
	return billing.SubscriptionItem{
		PriceID: priceID, Quantity: 1, PeriodStart: start, PeriodEnd: end,
		Paid: billing.PaidPeriod{PriceID: priceID, Through: end},
	}
}
