package billing

import "fmt"

// OfferBinding connects an offer to the provider's price in one environment.
type OfferBinding struct {
	Offer   OfferKey
	PriceID string
}

// Bindings is a validated set of offer bindings for one namespace. It is immutable
// and safe for concurrent use.
type Bindings struct {
	namespace Namespace
	catalog   *Catalog
	prices    map[OfferKey]string
	offers    map[string]OfferKey
}

// NewBindings checks that every offer on sale has exactly one price, and that no
// price serves two offers. Include the bindings of archived offers that were ever
// sold: without them their subscribers lose access.
//
// It does not ask the provider whether a price exists or matches its offer.
func NewBindings(namespace Namespace, catalog *Catalog, bindings []OfferBinding) (*Bindings, error) {
	if err := namespace.Validate(); err != nil {
		return nil, err
	}
	if catalog == nil {
		return nil, fmt.Errorf("%w: no catalog", ErrInvalidBindings)
	}
	b := &Bindings{
		namespace: namespace, catalog: catalog,
		prices: make(map[OfferKey]string, len(bindings)), offers: make(map[string]OfferKey, len(bindings)),
	}
	var found problems
	for i, binding := range bindings {
		path := fmt.Sprintf("bindings[%d]", i)
		if _, ok := catalog.Offer(binding.Offer); !ok {
			found.add(CodeUnknownReference, path+".offer", fmt.Sprintf("offer %q is not in the catalog", binding.Offer))
		}
		if _, ok := b.prices[binding.Offer]; ok {
			found.add(CodeDuplicate, path+".offer", fmt.Sprintf("offer %q is already bound", binding.Offer))
		}
		if !ValidProviderID(binding.PriceID) {
			found.add(CodeInvalidProviderID, path+".price_id", "is missing or not a provider ID")
		}
		if _, ok := b.offers[binding.PriceID]; ok {
			found.add(CodeDuplicate, path+".price_id", "is already bound to another offer")
		}
		b.prices[binding.Offer] = binding.PriceID
		b.offers[binding.PriceID] = binding.Offer
	}
	for _, offer := range catalog.offers {
		if _, ok := b.prices[offer.Key]; !ok && !offer.Archived {
			found.add(CodeMissingBinding, string(offer.Key), "has no price; set "+offer.PriceRef)
		}
	}
	if err := found.err(ErrInvalidBindings); err != nil {
		return nil, err
	}
	return b, nil
}

// Namespace returns the environment the bindings belong to.
func (b *Bindings) Namespace() Namespace { return b.namespace }

// Catalog returns the catalog the bindings refer to.
func (b *Bindings) Catalog() *Catalog { return b.catalog }

// PriceID returns the provider's price for an offer.
func (b *Bindings) PriceID(key OfferKey) (string, bool) {
	id, ok := b.prices[key]
	return id, ok
}

// OfferForPrice returns the offer that a provider price belongs to.
func (b *Bindings) OfferForPrice(priceID string) (Offer, bool) {
	key, ok := b.offers[priceID]
	if !ok {
		return Offer{}, false
	}
	return b.catalog.Offer(key)
}
