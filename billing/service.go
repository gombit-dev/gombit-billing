package billing

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
)

// Config is what a Service needs.
type Config struct {
	Bindings *Bindings
	Provider Provider
	Store    Store
	Clock    Clock // SystemClock if nil
	// PortalReturnURL is where the provider's management page links back to.
	PortalReturnURL string
	// CheckoutSuccessURL and CheckoutCancelURL are where the payment page sends the
	// customer. Coming back proves nothing: show the state that Billing has stored.
	CheckoutSuccessURL string
	CheckoutCancelURL  string
}

// Service connects the catalog, the provider and the store. It is safe for
// concurrent use. The caller decides who may act for a subject.
type Service struct {
	bindings           *Bindings
	provider           Provider
	store              Store
	clock              Clock
	portalReturnURL    string
	checkoutSuccessURL string
	checkoutCancelURL  string
	fingerprint        string
	owner              string // of the leases this process takes
}

// New returns a Service. It checks the configuration without asking the provider,
// so an outage there does not keep the application from starting.
func New(config Config) (*Service, error) {
	if config.Bindings == nil || config.Provider == nil || config.Store == nil {
		return nil, fmt.Errorf("%w: bindings, a provider and a store are required", ErrUnconfigured)
	}
	for _, raw := range []string{config.PortalReturnURL, config.CheckoutSuccessURL, config.CheckoutCancelURL} {
		if err := ValidateReturnURL(raw, config.Bindings.namespace.Mode); err != nil {
			return nil, err
		}
	}
	if stored, bound := config.Store.Namespace(), config.Bindings.namespace; stored != bound {
		return nil, fmt.Errorf("%w: the store has the state of %s, and the bindings are for %s", ErrNamespaceMismatch, stored, bound)
	}
	if config.Clock == nil {
		config.Clock = SystemClock{}
	}
	return &Service{
		bindings: config.Bindings, provider: config.Provider, store: config.Store, clock: config.Clock,
		portalReturnURL: config.PortalReturnURL, checkoutSuccessURL: config.CheckoutSuccessURL, checkoutCancelURL: config.CheckoutCancelURL,
		fingerprint: config.Bindings.fingerprint(config.Provider.Fingerprint()), owner: strings.ToLower(rand.Text()),
	}, nil
}

// Activate compares the configuration with the provider's and allows paid actions if
// they match. It changes nothing at the provider. Run it as an operator, before
// selling and after every change of an offer, a price, a key or the Portal.
//
// A difference is a *ValidationError for ErrSetupMismatch, and ends an earlier
// activation of the same configuration. An outage does not. Existing subscribers
// keep their access either way. ErrNotActivated means that a later check counts.
func (s *Service) Activate(ctx context.Context, actor string) error {
	if err := ValidateActor(actor); err != nil {
		return err
	}
	checkedAt := s.clock.Now()
	mismatch, err := s.compareSetup(ctx)
	if err != nil {
		return err
	}
	if mismatch == nil {
		// First, so that an activated offer is always a recorded one.
		if err := s.store.SaveOffers(ctx, s.bindings); err != nil {
			return err
		}
	}
	if err := s.store.RecordActivation(ctx, ActivationCheck{
		Fingerprint: s.fingerprint, Verified: mismatch == nil, CheckedAt: checkedAt, Actor: actor,
	}); err != nil {
		return err
	}
	if mismatch != nil {
		return mismatch
	}
	// Somebody can have deactivated it meanwhile, or this clock is behind another one.
	return s.CheckActivation(ctx)
}

// Deactivate ends the activation of this configuration: it stops sales and the Portal until
// Activate succeeds again. Another version of the application, with another configuration,
// has an activation of its own. To stop the sales of all of them, use SuspendSales.
//
// Subscribers keep their access, and background work continues: whoever has paid on a page
// that was open already gets the plan. It asks neither the provider nor whether the
// configuration was active.
func (s *Service) Deactivate(ctx context.Context, actor string) error {
	return s.store.Deactivate(ctx, s.fingerprint, actor)
}

// SuspendSales stops all new sales of the namespace until ResumeSales, for every process and
// every configuration, including those that are deployed or activated later. Once it returns,
// nothing new is created at the provider, except by a call that was on its way already.
//
// Subscribers keep their access and the Portal, and background work continues. A payment page
// that is open already can still be paid, and leads to the plan: expire it at the provider if
// that must not happen.
func (s *Service) SuspendSales(ctx context.Context, actor string) error {
	return s.setSales(ctx, true, actor)
}

// ResumeSales ends SuspendSales. Selling still needs an activated configuration.
func (s *Service) ResumeSales(ctx context.Context, actor string) error {
	return s.setSales(ctx, false, actor)
}

func (s *Service) setSales(ctx context.Context, suspended bool, actor string) error {
	if err := ValidateActor(actor); err != nil {
		return err
	}
	return s.store.SetSales(ctx, suspended, actor)
}

// Sales says whether new sales are suspended.
func (s *Service) Sales(ctx context.Context) (SalesState, error) { return s.store.Sales(ctx) }

// compareSetup returns the differences between the configuration and the provider's, or
// an error if it could not find out.
func (s *Service) compareSetup(ctx context.Context) (mismatch, err error) {
	sold, err := s.store.OfferBindings(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, offer := range s.bindings.catalog.offers {
		if id, ok := s.bindings.prices[offer.Key]; ok {
			ids = append(ids, id)
		}
	}
	setup, err := s.provider.Inspect(ctx, ids)
	if err != nil {
		return nil, err
	}
	if mismatch := s.bindings.verifySold(sold); mismatch != nil {
		return mismatch, nil
	}
	return s.bindings.Verify(setup), nil
}

// verifySold checks that every offer recorded before is still there with the same price.
// Otherwise its subscribers would lose their access.
func (b *Bindings) verifySold(sold []OfferBinding) error {
	var found problems
	for _, binding := range sold {
		if id, ok := b.prices[binding.Offer]; !ok {
			found.add(CodeMissingBinding, string(binding.Offer), "was on sale before; keep it in the catalog as archived, with its price")
		} else if id != binding.PriceID {
			found.add(CodePriceMismatch, string(binding.Offer), "was on sale with another price; restore its price, and add an offer with a new key for the new one")
		}
	}
	return found.err(ErrSetupMismatch)
}

// CheckActivation returns nil if the current configuration was verified, and
// ErrNotActivated if it was not or has changed since. It does not ask the provider.
func (s *Service) CheckActivation(ctx context.Context) error {
	activated, err := s.store.Activated(ctx, s.fingerprint)
	if err != nil {
		return err
	}
	if !activated {
		return ErrNotActivated
	}
	return nil
}

// Portal returns a link to the provider's page where the subject's customer manages
// the subscription. The link works like a password for a short time: send it only to
// someone who may manage the subject's billing, and do not store or log it.
//
// It returns ErrNotFound if the subject has never been a customer.
func (s *Service) Portal(ctx context.Context, subject SubjectRef) (Portal, error) {
	if err := subject.Validate(); err != nil {
		return Portal{}, err
	}
	// Customers can switch plans there, so it needs verified settings as well.
	if err := s.CheckActivation(ctx); err != nil {
		return Portal{}, err
	}
	customerID, err := s.store.Customer(ctx, subject)
	if err != nil {
		return Portal{}, err
	}
	return s.provider.CreatePortal(ctx, PortalRequest{CustomerID: customerID, ReturnURL: s.portalReturnURL})
}
