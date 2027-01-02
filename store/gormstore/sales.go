package gormstore

import (
	"context"
	"fmt"

	"github.com/gombit-dev/gombit-billing/billing"
)

// salesAttempts is how often SetSales tries, if others change the same at the same time.
const salesAttempts = 50

// SetSales implements billing.Store.
func (s *Store) SetSales(ctx context.Context, suspended bool, actor string) error {
	by, err := actorOrSystem(actor)
	if err != nil {
		return err
	}
	db := s.db.WithContext(ctx)
	for range salesAttempts {
		latest, err := s.latestSales(ctx)
		if err != nil {
			return classify("SetSales", err)
		}
		change := SalesChange{
			ID: newID(), Namespace: s.namespace, Revision: latest.Revision + 1, Suspended: suspended, Actor: by, ChangedAt: micros(s.clock.Now()),
		}
		if err := insert(db, &change); err != nil {
			return classify("SetSales", err)
		}
		// Another operator can have taken the revision. Then this change comes after theirs.
		_, found, err := find[SalesChange](db, "id = ?", change.ID)
		if err != nil {
			return classify("SetSales", err)
		}
		if found {
			return nil
		}
	}
	return fmt.Errorf("%w: others keep changing it", billing.ErrUnavailable)
}

// Sales implements billing.Store.
func (s *Store) Sales(ctx context.Context) (billing.SalesState, error) {
	latest, err := s.latestSales(ctx)
	if err != nil {
		return billing.SalesState{}, classify("Sales", err)
	}
	return billing.SalesState{Suspended: latest.Suspended, Actor: string(latest.Actor), ChangedAt: latest.ChangedAt.Time()}, nil
}

// latestSales returns the change that counts, or a zero one with the revision 0.
func (s *Store) latestSales(ctx context.Context) (SalesChange, error) {
	var latest SalesChange
	err := s.db.WithContext(ctx).Where("namespace = ?", s.namespace).Order("revision DESC").Limit(1).Find(&latest).Error
	return latest, err
}
