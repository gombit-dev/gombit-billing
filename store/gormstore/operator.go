package gormstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
)

// CheckSchema returns an error if a table or a column of Models does not exist, which
// means that the application lacks a migration, or has not applied it.
func (s *Store) CheckSchema(ctx context.Context) error {
	for _, model := range Models() {
		statement := &gorm.Statement{DB: s.db}
		if err := statement.Parse(model); err != nil {
			return err
		}
		rows, err := s.db.WithContext(ctx).Model(model).Select(statement.Schema.DBNames).Limit(1).Rows()
		if err == nil {
			err = errors.Join(rows.Err(), rows.Close())
		}
		if err != nil {
			return fmt.Errorf("%w: the table %s cannot be read as expected", classify("CheckSchema", err), statement.Schema.Table)
		}
	}
	return nil
}

// Events implements billing.Store.
func (s *Store) Events(ctx context.Context, state billing.EventState, limit int) ([]billing.EventRecord, error) {
	if limit < 1 {
		return nil, invalid("the limit must be at least 1")
	}
	query := s.db.WithContext(ctx).Where("namespace = ?", s.namespace)
	if state != "" {
		query = query.Where("state = ?", string(state))
	}
	var found []InboxEvent
	if err := query.Order("received_at DESC, id").Limit(limit).Find(&found).Error; err != nil {
		return nil, classify("Events", err)
	}
	records := make([]billing.EventRecord, len(found))
	for i, row := range found {
		records[i] = billing.EventRecord{
			Event: row.event(), State: billing.EventState(row.State), Attempts: row.Attempts, ErrorCode: string(row.ErrorCode),
			DueAt: row.DueAt.Time(), ReceivedAt: row.ReceivedAt.Time(), CompletedAt: row.CompletedAt.Time(),
		}
	}
	return records, nil
}

// Operations implements billing.Store.
func (s *Store) Operations(ctx context.Context, state billing.OperationState, limit int) ([]billing.Operation, error) {
	if limit < 1 {
		return nil, invalid("the limit must be at least 1")
	}
	query := s.db.WithContext(ctx).Preload("Subject").Where("namespace = ?", s.namespace)
	if state != "" {
		query = query.Where("state = ?", string(state))
	}
	var found []Operation
	if err := query.Order("created_at DESC, id").Limit(limit).Find(&found).Error; err != nil {
		return nil, classify("Operations", err)
	}
	operations := make([]billing.Operation, len(found))
	for i, row := range found {
		operations[i] = s.operation(billing.SubjectRef{Kind: string(row.Subject.Kind), ID: string(row.Subject.ExternalID)}, row)
	}
	return operations, nil
}

// lapseNotice is how long a renewal may take before it counts as a problem. Access ends on
// time anyway.
const lapseNotice = 5 * time.Minute

const (
	isFailing     = "billing_subjects.sync_failures > 0"
	isQuarantined = "billing_access.quarantined = ?"
	hasLapsed     = "(billing_access.reason IN ? AND billing_access.valid_until <= ?)"
	isUnconfirmed = "billing_access.reason = ?"
)

// granting are the reasons for a paid plan.
var granting = []string{string(billing.ReasonActive), string(billing.ReasonRenewalPending)}

func (s *Store) subjectsWithAccess(ctx context.Context) *gorm.DB {
	return s.db.WithContext(ctx).Model(&Subject{}).
		Joins("LEFT JOIN billing_access ON billing_access.subject_id = billing_subjects.id").
		Where("billing_subjects.namespace = ?", s.namespace)
}

// SubjectProblems implements billing.Store.
func (s *Store) SubjectProblems(ctx context.Context, limit int) ([]billing.SubjectProblem, error) {
	if limit < 1 {
		return nil, invalid("the limit must be at least 1")
	}
	lapsedBefore := micros(s.clock.Now().Add(-lapseNotice))
	var subjects []Subject
	if err := s.subjectsWithAccess(ctx).
		Where(isFailing+" OR "+isQuarantined+" OR "+hasLapsed+" OR "+isUnconfirmed,
			true, granting, lapsedBefore, string(billing.ReasonPaymentUnconfirmed)).
		Order("billing_subjects.updated_at DESC, billing_subjects.id").Limit(limit).Find(&subjects).Error; err != nil {
		return nil, classify("SubjectProblems", err)
	}
	ids := make([]ASCII, len(subjects))
	for i, subject := range subjects {
		ids[i] = subject.ID
	}
	var stored []Access
	if err := s.db.WithContext(ctx).Where("subject_id IN ?", ids).Find(&stored).Error; err != nil {
		return nil, classify("SubjectProblems", err)
	}
	access := map[ASCII]Access{}
	for _, row := range stored {
		access[row.SubjectID] = row
	}
	problems := make([]billing.SubjectProblem, len(subjects))
	for i, subject := range subjects {
		row := access[subject.ID]
		problems[i] = billing.SubjectProblem{
			Subject: billing.SubjectRef{Kind: string(subject.Kind), ID: string(subject.ExternalID)},
			Plan:    billing.PlanKey(row.PlanKey), Status: billing.SubscriptionStatus(row.Status),
			Reason: billing.AccessReason(row.Reason), Quarantined: row.Quarantined,
			Lapsed:      slices.Contains(granting, string(row.Reason)) && row.ValidUntil <= lapsedBefore,
			Unconfirmed: row.Reason == ASCII(billing.ReasonPaymentUnconfirmed),
			Failures:    subject.SyncFailures, ErrorCode: string(subject.SyncError), NextSync: subject.NextSyncAt.Time(),
		}
	}
	return problems, nil
}

// Health implements billing.Store.
func (s *Store) Health(ctx context.Context) (billing.Health, error) {
	db, now := s.db.WithContext(ctx), micros(s.clock.Now())
	lapsedBefore := micros(s.clock.Now().Add(-lapseNotice))
	var health billing.Health
	for _, work := range []struct {
		model  any
		column string
	}{{&InboxEvent{}, "due_at"}, {&Subject{}, "next_sync_at"}, {&Operation{}, "due_at"}} {
		var due struct {
			Count  int
			Oldest *Micros
		}
		if err := db.Model(work.model).Select("COUNT(*) AS count, MIN("+work.column+") AS oldest").
			Where("namespace = ? AND "+work.column+" > 0 AND "+work.column+" <= ?", s.namespace, now).Scan(&due).Error; err != nil {
			return billing.Health{}, classify("Health", err)
		}
		health.Due += due.Count
		if due.Oldest != nil && (health.DueSince.IsZero() || due.Oldest.Time().Before(health.DueSince)) {
			health.DueSince = due.Oldest.Time()
		}
	}

	dead := db.Model(&InboxEvent{}).Where("namespace = ? AND state = ?", s.namespace, eventDead)
	for _, number := range []struct {
		target *int
		query  *gorm.DB
	}{
		{&health.DeadEvents, dead.Session(&gorm.Session{}).Where("error_code <> ?", billing.ErrorCodeUnknownCustomer)},
		{&health.UnlinkedEvents, dead.Session(&gorm.Session{}).Where("error_code = ?", billing.ErrorCodeUnknownCustomer)},
		{&health.QuarantinedOperations, db.Model(&Operation{}).
			Where("namespace = ? AND state = ?", s.namespace, string(billing.OperationQuarantined))},
		{&health.FailingSubjects, s.subjectsWithAccess(ctx).Where(isFailing)},
		{&health.QuarantinedSubjects, s.subjectsWithAccess(ctx).Where(isQuarantined, true)},
		{&health.LapsedSubjects, s.subjectsWithAccess(ctx).Where(hasLapsed, granting, lapsedBefore)},
		{&health.UnconfirmedSubjects, s.subjectsWithAccess(ctx).Where(isUnconfirmed, string(billing.ReasonPaymentUnconfirmed))},
	} {
		var count int64
		if err := number.query.Count(&count).Error; err != nil {
			return billing.Health{}, classify("Health", err)
		}
		*number.target = int(count)
	}
	return health, nil
}

// RetryEvent implements billing.Store.
func (s *Store) RetryEvent(ctx context.Context, eventID, actor string) error {
	by, err := actorOrSystem(actor)
	if err != nil {
		return err
	}
	return classify("RetryEvent", s.tx(ctx, func(tx *gorm.DB) error {
		now := micros(s.clock.Now())
		// The update comes first: it takes the lock that the checks rely on.
		result := tx.Model(&InboxEvent{}).
			Where("namespace = ? AND event_id = ? AND state = ?", s.namespace, eventID, eventDead).
			Updates(map[string]any{"state": eventPending, "attempts": 0, "due_at": now, "completed_at": Micros(0)})
		if result.Error != nil {
			return result.Error
		}
		event, found, err := find[InboxEvent](tx, "namespace = ? AND event_id = ?", s.namespace, eventID)
		switch {
		case err != nil:
			return err
		case !found:
			return billing.ErrNotFound
		case result.RowsAffected != 1:
			return fmt.Errorf("%w: the event is %s", billing.ErrConflict, event.State)
		}
		customer, found, err := find[Customer](tx, "namespace = ? AND customer_id = ?", s.namespace, event.CustomerID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: its customer does not belong to a subject", billing.ErrConflict)
		}
		return tx.Create(&AuditEntry{
			ID: newID(), Namespace: s.namespace, SubjectID: customer.SubjectID, Actor: by,
			Before: "event/dead/" + event.ErrorCode, After: "event/pending", CorrelationID: event.EventID, OccurredAt: now,
		}).Error
	}))
}

// codeReleased marks a checkout that an operator has closed.
const codeReleased ASCII = "released"

// ReleaseOperation implements billing.Store.
func (s *Store) ReleaseOperation(ctx context.Context, release billing.Release) (billing.Operation, error) {
	actor, err := actorOrSystem(release.Actor)
	if err != nil {
		return billing.Operation{}, err
	}
	db := s.db.WithContext(ctx)
	row, ref, err := s.loadOperation(db, release.Operation)
	if err != nil {
		return billing.Operation{}, classify("ReleaseOperation", err)
	}
	now := micros(s.clock.Now())
	before := row.Kind + "/" + row.State + "/" + row.ErrorCode
	isCheckout := row.Kind == ASCII(billing.OperationCheckout)
	row.UpdatedAt = now
	if isCheckout {
		row.State, row.ErrorCode = ASCII(billing.OperationFailed), codeReleased
	} else {
		row.State, row.ErrorCode, row.DueAt = ASCII(billing.OperationPending), "", now
		if release.StartOver {
			row.FirstAttemptAt = 0
		}
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if isCheckout {
			// The subject comes first, as in every other transaction.
			if err := tx.Model(&Subject{}).Where("id = ? AND checkout_operation = ?", row.SubjectID, row.ID).
				Updates(map[string]any{"checkout_operation": "", "next_sync_at": now, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		// Claims count attempts, so the number tells this quarantine from a later one.
		result := tx.Model(&Operation{}).
			Where("id = ? AND state = ? AND attempts = ?", row.ID, string(billing.OperationQuarantined), release.Attempts).
			Updates(map[string]any{
				"state": row.State, "error_code": row.ErrorCode, "due_at": row.DueAt, "first_attempt_at": row.FirstAttemptAt, "updated_at": now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("%w: the operation is not in this quarantine any more", billing.ErrConflict)
		}
		return tx.Create(&AuditEntry{
			ID: newID(), Namespace: s.namespace, SubjectID: row.SubjectID, Actor: actor,
			Before: before, After: row.Kind + "/" + row.State + "/" + row.ErrorCode, CorrelationID: row.ID, OccurredAt: now,
		}).Error
	})
	if err != nil {
		return billing.Operation{}, classify("ReleaseOperation", err)
	}
	return s.operation(ref, row), nil
}
