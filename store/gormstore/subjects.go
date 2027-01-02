package gormstore

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/gombit-dev/gombit-billing/billing"
)

const byReference = "namespace = ? AND kind = ? AND external_id = ?"

func (s *Store) findSubject(db *gorm.DB, ref billing.SubjectRef) (Subject, bool, error) {
	return find[Subject](db, byReference, s.namespace, ref.Kind, ref.ID)
}

// ensureSubject returns the subject's row and adds it if this is its first use.
func (s *Store) ensureSubject(db *gorm.DB, ref billing.SubjectRef) (Subject, error) {
	subject, found, err := s.findSubject(db, ref)
	if err != nil || found {
		return subject, err
	}
	now := micros(s.clock.Now())
	if err := insert(db, &Subject{
		ID: newID(), Namespace: s.namespace, Kind: ASCII(ref.Kind), ExternalID: ASCII(ref.ID), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return Subject{}, err
	}
	subject, found, err = s.findSubject(db, ref)
	if err == nil && !found {
		err = billing.ErrUnavailable
	}
	return subject, err
}

// Access implements billing.Store.
func (s *Store) Access(ctx context.Context, ref billing.SubjectRef) (billing.Access, error) {
	return s.access(s.db.WithContext(ctx), ref)
}

// AccessTx is Access inside the application's own transaction, for a decision that has to
// be made together with a write. Access would wait for a second connection there, which
// never comes if the pool has only one.
//
// It reads the committed state. Lock the row that the application counts with first.
func (s *Store) AccessTx(tx *gorm.DB, ref billing.SubjectRef) (billing.Access, error) {
	if tx == nil {
		return billing.Access{}, invalid("a transaction is required")
	}
	return s.access(tx.Session(&gorm.Session{NewDB: true}), ref)
}

func (s *Store) access(db *gorm.DB, ref billing.SubjectRef) (billing.Access, error) {
	if err := ref.Validate(); err != nil {
		return billing.Access{}, err
	}
	row, _, err := find[Access](db, "subject_id = (?)",
		s.db.Model(&Subject{}).Select("id").Where(byReference, s.namespace, ref.Kind, ref.ID))
	if err != nil {
		return billing.Access{}, classify("Access", err)
	}
	return billing.Access{
		Plan: billing.PlanKey(row.PlanKey), Offer: billing.OfferKey(row.OfferKey), SubscriptionID: string(row.SubscriptionID),
		Status: billing.SubscriptionStatus(row.Status), Reason: billing.AccessReason(row.Reason),
		Quarantined: row.Quarantined, Canceling: row.Canceling,
		PaidThrough: row.PaidThrough.Time(), GraceUntil: row.GraceUntil.Time(), ValidUntil: row.ValidUntil.Time(), ObservedAt: row.ObservedAt.Time(),
	}, nil
}

// ClaimSubject implements billing.Store.
func (s *Store) ClaimSubject(ctx context.Context, ref billing.SubjectRef, owner string, ttl time.Duration) (billing.SubjectLease, error) {
	if err := ref.Validate(); err != nil {
		return billing.SubjectLease{}, err
	}
	if err := checkLease(owner, ttl); err != nil {
		return billing.SubjectLease{}, err
	}
	db := s.db.WithContext(ctx)
	subject, err := s.ensureSubject(db, ref)
	if err != nil {
		return billing.SubjectLease{}, classify("ClaimSubject", err)
	}
	lease, err := s.claim(db, &Subject{}, subject.ID, subject.LeaseColumns, owner, ttl, nil)
	if err != nil {
		return billing.SubjectLease{}, classify("ClaimSubject", err)
	}
	return billing.SubjectLease{
		Lease: lease, Subject: ref, RowID: string(subject.ID), NextSync: subject.NextSyncAt.Time(), Failures: subject.SyncFailures,
	}, nil
}

// ReleaseSubject implements billing.Store.
func (s *Store) ReleaseSubject(ctx context.Context, lease billing.SubjectLease, result billing.SubjectResult) error {
	if !validCode(result.ErrorCode, 64) || result.ErrorCode != "" && result.RetryAt.IsZero() {
		return invalid("a failure needs a time to try again and a short code")
	}
	set := map[string]any{}
	if !result.RetryAt.IsZero() {
		set = map[string]any{
			"next_sync_at": nextSync(lease, result.RetryAt), "sync_failures": lease.Failures + 1,
			"sync_error": ASCII(result.ErrorCode), "updated_at": micros(s.clock.Now()),
		}
	}
	return classify("ReleaseSubject", s.finish(s.db.WithContext(ctx), &Subject{}, ASCII(lease.RowID), lease.Lease, set))
}

// nextSync is at, unless a finished checkout has asked for a reconciliation since the
// subject was claimed. What the worker saw may be older than that.
func nextSync(lease billing.SubjectLease, at time.Time) clause.Expr {
	return gorm.Expr("CASE WHEN next_sync_at = ? THEN ? ELSE next_sync_at END", micros(lease.NextSync), micros(at))
}

// OpenCheckout implements billing.Store.
func (s *Store) OpenCheckout(ctx context.Context, ref billing.SubjectRef) (billing.OperationID, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	subject, _, err := s.findSubject(s.db.WithContext(ctx), ref)
	if err == nil && subject.CheckoutOperation == "" {
		err = billing.ErrNotFound
	}
	return billing.OperationID(subject.CheckoutOperation), classify("OpenCheckout", err)
}

// DueSubjects implements billing.Store.
func (s *Store) DueSubjects(ctx context.Context, limit int) ([]billing.SubjectRef, error) {
	if limit < 1 {
		return nil, invalid("the limit must be at least 1")
	}
	now := micros(s.clock.Now())
	var due []Subject
	err := s.db.WithContext(ctx).
		Where("namespace = ? AND next_sync_at > 0 AND next_sync_at <= ? AND lease_until <= ?", s.namespace, now, now).
		Order("next_sync_at, id").Limit(limit).Find(&due).Error
	if err != nil {
		return nil, classify("DueSubjects", err)
	}
	refs := make([]billing.SubjectRef, len(due))
	for i, subject := range due {
		refs[i] = billing.SubjectRef{Kind: string(subject.Kind), ID: string(subject.ExternalID)}
	}
	return refs, nil
}

// ScheduleAll implements billing.Store.
func (s *Store) ScheduleAll(ctx context.Context) (int, error) {
	now := micros(s.clock.Now())
	db := s.db.WithContext(ctx)
	result := db.Model(&Subject{}).
		Where("namespace = ? AND (next_sync_at = 0 OR next_sync_at > ?)", s.namespace, now).
		Where("id IN (?)", db.Model(&Customer{}).Select("subject_id").Where("namespace = ?", s.namespace)).
		Updates(map[string]any{"next_sync_at": now, "updated_at": now})
	return int(result.RowsAffected), classify("ScheduleAll", result.Error)
}

// Customer implements billing.Store.
func (s *Store) Customer(ctx context.Context, ref billing.SubjectRef) (string, error) {
	if err := ref.Validate(); err != nil {
		return "", err
	}
	row, found, err := find[Customer](s.db.WithContext(ctx), "subject_id = (?)",
		s.db.Model(&Subject{}).Select("id").Where(byReference, s.namespace, ref.Kind, ref.ID))
	if err == nil && !found {
		err = billing.ErrNotFound
	}
	return string(row.CustomerID), classify("Customer", err)
}

// CustomerSubject implements billing.Store.
func (s *Store) CustomerSubject(ctx context.Context, customerID string) (billing.SubjectRef, error) {
	row, found, err := find[Subject](s.db.WithContext(ctx), "id = (?)",
		s.db.Model(&Customer{}).Select("subject_id").Where("namespace = ? AND customer_id = ?", s.namespace, customerID))
	if err == nil && !found {
		err = billing.ErrNotFound
	}
	if err != nil {
		return billing.SubjectRef{}, classify("CustomerSubject", err)
	}
	return billing.SubjectRef{Kind: string(row.Kind), ID: string(row.ExternalID)}, nil
}

// Apply implements billing.Store.
func (s *Store) Apply(ctx context.Context, lease billing.SubjectLease, projection billing.Projection) error {
	if micros(projection.Access.ObservedAt) < micros(lease.ClaimedAt) || projection.Access.ObservedAt.IsZero() {
		return fmt.Errorf("%w: observed before the subject was claimed", billing.ErrInvalidObservation)
	}
	actor, err := actorOrSystem(projection.Actor)
	if err != nil {
		return err
	}
	for _, subscription := range projection.Subscriptions {
		if !billing.ValidProviderID(subscription.ID) {
			return invalid("a subscription has no valid ID")
		}
	}
	subjectID := ASCII(lease.RowID)
	return classify("Apply", s.tx(ctx, func(tx *gorm.DB) error {
		now := micros(s.clock.Now())
		if err := s.finish(tx, &Subject{}, subjectID, lease.Lease, map[string]any{
			"next_sync_at": nextSync(lease, projection.NextSync), "sync_failures": 0, "sync_error": ASCII(""), "updated_at": now,
		}); err != nil {
			return err
		}
		correlation := ""
		if event := projection.Event; event != nil {
			correlation = event.Event.ID
			if err := s.finish(tx, &InboxEvent{}, ASCII(event.RowID), event.Lease, done(now)); err != nil {
				return err
			}
		}
		for _, subscription := range projection.Subscriptions {
			if err := s.saveSubscription(tx, subjectID, subscription, micros(projection.Access.ObservedAt), now); err != nil {
				return err
			}
		}
		if err := s.saveAccess(tx, subjectID, projection.Access, actor, correlation, now); err != nil {
			return err
		}
		if projection.Event != nil {
			if err := s.stillValid(projection.Event.Lease); err != nil {
				return err
			}
		}
		return s.stillValid(lease.Lease)
	}))
}

func (s *Store) saveSubscription(tx *gorm.DB, subjectID ASCII, subscription billing.Subscription, observedAt, now Micros) error {
	row := Subscription{
		ID: newID(), Namespace: s.namespace, SubscriptionID: ASCII(subscription.ID), SubjectID: subjectID,
		Status: ASCII(subscription.Status.Known()), CancelAtPeriodEnd: subscription.CancelAtPeriodEnd,
		CancelAt: micros(subscription.CancelAt), ObservedAt: observedAt, CreatedAt: now, UpdatedAt: now,
	}
	if len(subscription.Items) == 1 && billing.ValidProviderID(subscription.Items[0].PriceID) {
		row.PriceID, row.PeriodEnd = ASCII(subscription.Items[0].PriceID), micros(subscription.Items[0].PeriodEnd)
	}
	known, found, err := find[Subscription](tx, "namespace = ? AND subscription_id = ?", s.namespace, row.SubscriptionID)
	if err != nil {
		return err
	}
	if !found {
		if err := insert(tx, &row); err != nil {
			return err
		}
		// Not there means that another subject took the ID in the meantime.
		if _, found, err = find[Subscription](tx, "id = ?", row.ID); err == nil && !found {
			err = billing.ErrConflict
		}
		return err
	}
	if known.SubjectID != subjectID {
		return fmt.Errorf("%w: the subscription belongs to another subject", billing.ErrConflict)
	}
	row.ID, row.CreatedAt = known.ID, known.CreatedAt
	return tx.Save(&row).Error
}

func (s *Store) saveAccess(tx *gorm.DB, subjectID ASCII, access billing.Access, actor ASCII, correlation string, now Micros) error {
	row := Access{
		SubjectID: subjectID, Namespace: s.namespace,
		PlanKey: ASCII(access.Plan), OfferKey: ASCII(access.Offer), SubscriptionID: ASCII(access.SubscriptionID),
		Status: ASCII(access.Status), Reason: ASCII(access.Reason), Quarantined: access.Quarantined, Canceling: access.Canceling,
		PaidThrough: micros(access.PaidThrough), GraceUntil: micros(access.GraceUntil),
		ValidUntil: micros(access.ValidUntil), ObservedAt: micros(access.ObservedAt),
		Generation: 1, UpdatedAt: now,
	}
	// The subject's row is locked by now, so nobody else writes this one.
	known, found, err := find[Access](tx, "subject_id = ?", subjectID)
	if err != nil {
		return err
	}
	before := ASCII("")
	if found {
		before, row.Generation = known.state(), known.Generation+1
		err = tx.Save(&row).Error
	} else {
		err = tx.Create(&row).Error
	}
	if err != nil || before == row.state() {
		return err
	}
	return tx.Create(&AuditEntry{
		ID: newID(), Namespace: s.namespace, SubjectID: subjectID, Actor: actor,
		Before: before, After: row.state(), CorrelationID: ASCII(correlation), OccurredAt: now,
	}).Error
}

// state is what the audit trail calls a transition when it changes.
func (a Access) state() ASCII {
	return a.PlanKey + "/" + a.OfferKey + "/" + a.Status + "/" + a.Reason
}
