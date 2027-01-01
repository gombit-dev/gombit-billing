package gormstore

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
)

// SaveOffers implements billing.Store. Every offer is saved on its own, so that
// several processes can start at once. Repeating the call is harmless.
func (s *Store) SaveOffers(ctx context.Context, bindings *billing.Bindings) error {
	if bindings == nil {
		return fmt.Errorf("%w: no bindings", billing.ErrInvalidBindings)
	}
	if bindings.Namespace() != s.bound {
		return billing.ErrNamespaceMismatch
	}
	db := s.db.WithContext(ctx)
	for _, offer := range bindings.Catalog().Offers() {
		priceID, ok := bindings.PriceID(offer.Key)
		if !ok {
			continue // archived and never sold in this environment
		}
		if err := s.saveOffer(db, offer, priceID); err != nil {
			return classify("SaveOffers", err)
		}
	}
	return nil
}

func (s *Store) saveOffer(db *gorm.DB, offer billing.Offer, priceID string) error {
	row := Offer{
		ID: newID(), Namespace: s.namespace, OfferKey: ASCII(offer.Key), PriceID: ASCII(priceID), PlanKey: ASCII(offer.Plan),
		AmountMinor: offer.AmountMinor, Currency: ASCII(offer.Currency), Interval: ASCII(offer.Interval),
		Archived: offer.Archived, CreatedAt: micros(s.clock.Now()),
	}
	if err := insert(db, &row); err != nil {
		return err
	}
	stored, found, err := find[Offer](db, "namespace = ? AND offer_key = ?", s.namespace, row.OfferKey)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: the price of offer %q belongs to another offer", billing.ErrConflict, offer.Key)
	}
	row.ID, row.CreatedAt, row.Archived = stored.ID, stored.CreatedAt, stored.Archived
	if row != stored {
		return fmt.Errorf("%w: offer %q was sold with other terms; add an offer with a new key", billing.ErrConflict, offer.Key)
	}
	if stored.Archived == offer.Archived {
		return nil
	}
	return db.Model(&Offer{}).Where("id = ?", stored.ID).Update("archived", offer.Archived).Error
}

// OfferBindings implements billing.Store.
func (s *Store) OfferBindings(ctx context.Context) ([]billing.OfferBinding, error) {
	var offers []Offer
	if err := s.db.WithContext(ctx).Where("namespace = ?", s.namespace).Order("offer_key").Find(&offers).Error; err != nil {
		return nil, classify("OfferBindings", err)
	}
	bindings := make([]billing.OfferBinding, len(offers))
	for i, offer := range offers {
		bindings[i] = billing.OfferBinding{Offer: billing.OfferKey(offer.OfferKey), PriceID: string(offer.PriceID)}
	}
	return bindings, nil
}
