package gormstore

import (
	"context"

	"github.com/gombit-dev/gombit-billing/billing"
)

// RecordActivation implements billing.Store.
func (s *Store) RecordActivation(ctx context.Context, check billing.ActivationCheck) error {
	if !validName(check.Fingerprint, 64) || check.CheckedAt.IsZero() {
		return invalid("an activation needs a fingerprint and a time")
	}
	actor, err := actorOrSystem(check.Actor)
	if err != nil {
		return err
	}
	return classify("RecordActivation", s.db.WithContext(ctx).Create(&Activation{
		ID: newID(), Namespace: s.namespace, Fingerprint: ASCII(check.Fingerprint), Verified: check.Verified,
		Actor: actor, CheckedAt: micros(check.CheckedAt),
	}).Error)
}

// Deactivate implements billing.Store.
func (s *Store) Deactivate(ctx context.Context, fingerprint, actor string) error {
	latest, err := s.latestCheck(ctx, fingerprint)
	if err != nil {
		return classify("Deactivate", err)
	}
	check := billing.ActivationCheck{Fingerprint: fingerprint, CheckedAt: s.clock.Now(), Actor: actor}
	if len(latest) == 1 && latest[0].CheckedAt.Time().After(check.CheckedAt) {
		check.CheckedAt = latest[0].CheckedAt.Time() // by a clock that is ahead of this one
	}
	return s.RecordActivation(ctx, check)
}

// Activated implements billing.Store.
func (s *Store) Activated(ctx context.Context, fingerprint string) (bool, error) {
	latest, err := s.latestCheck(ctx, fingerprint)
	if err != nil {
		return false, classify("Activated", err)
	}
	return len(latest) == 1 && latest[0].Verified, nil
}

// latestCheck returns the check that counts, if there is one.
func (s *Store) latestCheck(ctx context.Context, fingerprint string) ([]Activation, error) {
	var latest []Activation
	err := s.db.WithContext(ctx).Where("namespace = ? AND fingerprint = ?", s.namespace, fingerprint).
		Order("checked_at DESC, verified"). // a failure comes before a success of the same time
		Limit(1).Find(&latest).Error
	return latest, err
}
