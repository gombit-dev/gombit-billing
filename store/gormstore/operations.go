package gormstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
)

func (s *Store) operation(ref billing.SubjectRef, row Operation) billing.Operation {
	return billing.Operation{
		Intent: billing.Intent{
			Subject: ref, Kind: billing.OperationKind(row.Kind), RequestKey: string(row.RequestKey),
			Offer: billing.OfferKey(row.OfferKey), PriceID: string(row.PriceID),
		},
		ID: billing.OperationID(row.ID), State: billing.OperationState(row.State),
		CustomerID: string(row.CustomerID), CheckoutID: string(row.CheckoutID), Attempts: row.Attempts,
		FirstAttemptAt: row.FirstAttemptAt.Time(), DueAt: row.DueAt.Time(), ErrorCode: string(row.ErrorCode),
		CreatedAt: row.CreatedAt.Time(),
	}
}

func checkIntent(intent billing.Intent) error {
	if err := intent.Subject.Validate(); err != nil {
		return err
	}
	if !validName(intent.RequestKey, 128) {
		return invalid("the request key must be 1 to 128 letters, digits or . _ : -")
	}
	switch intent.Kind {
	case billing.OperationCheckout:
		if !validCode(string(intent.Offer), billing.MaxKeyLength) || intent.Offer == "" || !billing.ValidProviderID(intent.PriceID) {
			return invalid("a checkout needs an offer and its price")
		}
	case billing.OperationCustomer:
		if intent.Offer != "" || intent.PriceID != "" {
			return invalid("creating a customer takes no offer")
		}
	default:
		return invalid("unknown operation kind")
	}
	return nil
}

// errTaken means that the slot or the request key went to another operation.
var errTaken = errors.New("gormstore: taken")

// BeginOperation implements billing.Store.
func (s *Store) BeginOperation(ctx context.Context, intent billing.Intent) (billing.Operation, error) {
	if err := checkIntent(intent); err != nil {
		return billing.Operation{}, err
	}
	operation, err := s.beginOperation(s.db.WithContext(ctx), intent)
	return operation, classify("BeginOperation", err)
}

func (s *Store) beginOperation(db *gorm.DB, intent billing.Intent) (billing.Operation, error) {
	subject, err := s.ensureSubject(db, intent.Subject)
	if err != nil {
		return billing.Operation{}, err
	}
	// Another request can finish between two statements. Look again a few times.
	for range 3 {
		row, found, err := find[Operation](db, "namespace = ? AND subject_id = ? AND kind = ? AND request_key = ?",
			s.namespace, subject.ID, ASCII(intent.Kind), intent.RequestKey)
		if err != nil {
			return billing.Operation{}, err
		}
		if found {
			if row.OfferKey != ASCII(intent.Offer) {
				return billing.Operation{}, fmt.Errorf("%w: the request key was used for another offer", billing.ErrConflict)
			}
			return s.operation(intent.Subject, row), nil
		}

		now := s.clock.Now()
		row = Operation{
			ID: newID(), Namespace: s.namespace, SubjectID: subject.ID, Kind: ASCII(intent.Kind),
			RequestKey: ASCII(intent.RequestKey), OfferKey: ASCII(intent.Offer), PriceID: ASCII(intent.PriceID),
			State: ASCII(billing.OperationPending), DueAt: micros(now.Add(billing.OperationGrace)),
			CreatedAt: micros(now), UpdatedAt: micros(now),
		}
		err = db.Transaction(func(tx *gorm.DB) error { return recordOperation(tx, row) })
		if err == nil {
			return s.operation(intent.Subject, row), nil
		}
		if !errors.Is(err, errTaken) {
			return billing.Operation{}, err
		}

		subject, _, err = find[Subject](db, "id = ?", subject.ID)
		if err != nil {
			return billing.Operation{}, err
		}
		if open := subject.CheckoutOperation; intent.Kind == billing.OperationCheckout && open != "" {
			row, found, err := find[Operation](db, "id = ?", open)
			if err != nil {
				return billing.Operation{}, err
			}
			// The same key means that this very request won in another process.
			if found && row.RequestKey != ASCII(intent.RequestKey) {
				return s.operation(intent.Subject, row), billing.ErrCheckoutOpen
			}
		}
	}
	return billing.Operation{}, billing.ErrUnavailable
}

// recordOperation takes the subject's checkout slot, if needed, and adds the row.
func recordOperation(tx *gorm.DB, row Operation) error {
	if row.Kind == ASCII(billing.OperationCheckout) {
		result := tx.Model(&Subject{}).Where("id = ? AND checkout_operation = ''", row.SubjectID).
			Updates(map[string]any{"checkout_operation": row.ID, "updated_at": row.CreatedAt})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errTaken
		}
	}
	if err := insert(tx, &row); err != nil {
		return err
	}
	_, found, err := find[Operation](tx, "id = ?", row.ID)
	if err == nil && !found {
		err = errTaken
	}
	return err
}

// loadOperation returns an operation and its subject.
func (s *Store) loadOperation(db *gorm.DB, id billing.OperationID) (Operation, billing.SubjectRef, error) {
	row, found, err := find[Operation](db, "id = ? AND namespace = ?", string(id), s.namespace)
	if err != nil {
		return Operation{}, billing.SubjectRef{}, err
	}
	if !found {
		return Operation{}, billing.SubjectRef{}, billing.ErrNotFound
	}
	subject, _, err := find[Subject](db, "id = ?", row.SubjectID)
	return row, billing.SubjectRef{Kind: string(subject.Kind), ID: string(subject.ExternalID)}, err
}

// Operation implements billing.Store.
func (s *Store) Operation(ctx context.Context, id billing.OperationID) (billing.Operation, error) {
	row, ref, err := s.loadOperation(s.db.WithContext(ctx), id)
	if err != nil {
		return billing.Operation{}, classify("Operation", err)
	}
	return s.operation(ref, row), nil
}

func closed(state ASCII) bool {
	return billing.OperationState(state).Final() || state == ASCII(billing.OperationQuarantined)
}

// ClaimOperation implements billing.Store.
func (s *Store) ClaimOperation(ctx context.Context, id billing.OperationID, owner string, ttl time.Duration) (billing.OperationLease, error) {
	if err := checkLease(owner, ttl); err != nil {
		return billing.OperationLease{}, err
	}
	db := s.db.WithContext(ctx)
	row, ref, err := s.loadOperation(db, id)
	if err != nil {
		return billing.OperationLease{}, classify("ClaimOperation", err)
	}
	if closed(row.State) {
		return billing.OperationLease{}, fmt.Errorf("%w: the operation is %s", billing.ErrConflict, row.State)
	}
	// Recorded before the provider is called: its memory of the key starts now.
	row.Attempts++
	first := row.FirstAttemptAt == 0
	if first {
		row.FirstAttemptAt = micros(s.clock.Now())
	}
	lease, err := s.claim(db, &Operation{}, row.ID, row.LeaseColumns, owner, ttl, map[string]any{
		"attempts": row.Attempts, "first_attempt_at": row.FirstAttemptAt, "updated_at": micros(s.clock.Now()),
	})
	if err != nil {
		return billing.OperationLease{}, classify("ClaimOperation", err)
	}
	return billing.OperationLease{Lease: lease, Operation: s.operation(ref, row), First: first}, nil
}

// checkUpdate applies update to row if the operation may go there.
func checkUpdate(row *Operation, update billing.OperationUpdate, now Micros) error {
	if !validCode(update.ErrorCode, 64) {
		return invalid("the error code must be a short code")
	}
	if !validOptionalID(update.CustomerID) || !validOptionalID(update.CheckoutID) {
		return invalid("malformed provider ID")
	}
	for _, id := range []struct {
		stored *ASCII
		given  string
	}{{&row.CustomerID, update.CustomerID}, {&row.CheckoutID, update.CheckoutID}} {
		if id.given == "" {
			continue
		}
		if *id.stored != "" && *id.stored != ASCII(id.given) {
			return fmt.Errorf("%w: the operation already created another object", billing.ErrConflict)
		}
		*id.stored = ASCII(id.given)
	}

	if update.Unsent && update.State != billing.OperationPending {
		return invalid("only a pending operation can be unsent")
	}
	isCheckout := row.Kind == ASCII(billing.OperationCheckout)
	if update.SyncSubject && (!isCheckout || !update.State.Final()) {
		return invalid("only a checkout that is over can ask for a reconciliation")
	}
	from := billing.OperationState(row.State)
	switch update.State {
	case billing.OperationPending, billing.OperationFailed:
		if from != billing.OperationPending {
			return fmt.Errorf("%w: an %s operation cannot become %s", billing.ErrConflict, from, update.State)
		}
	case billing.OperationOpen, billing.OperationExpired:
		if !isCheckout || row.CheckoutID == "" {
			return invalid("only a checkout with an ID can be " + string(update.State))
		}
	case billing.OperationSucceeded:
		if isCheckout && row.CheckoutID == "" || !isCheckout && row.CustomerID == "" {
			return invalid("an operation cannot succeed without the object's ID")
		}
	case billing.OperationQuarantined:
	default:
		return invalid("unknown operation state")
	}
	row.State, row.ErrorCode, row.UpdatedAt = ASCII(update.State), ASCII(update.ErrorCode), now
	switch {
	case closed(row.State):
		row.DueAt = 0
	case update.DueAt.IsZero():
		row.DueAt = now
	default:
		row.DueAt = micros(update.DueAt)
	}
	return nil
}

// SaveOperation implements billing.Store.
func (s *Store) SaveOperation(ctx context.Context, lease billing.OperationLease, update billing.OperationUpdate) (billing.Operation, error) {
	db := s.db.WithContext(ctx)
	row, ref, err := s.loadOperation(db, lease.Operation.ID)
	if err != nil {
		return billing.Operation{}, classify("SaveOperation", err)
	}
	if row.LeaseEpoch != lease.Epoch || row.LeaseUntil == 0 {
		return billing.Operation{}, billing.ErrLeaseLost
	}
	if err := checkUpdate(&row, update, micros(s.clock.Now())); err != nil {
		return billing.Operation{}, err
	}
	if update.Unsent && lease.First {
		row.FirstAttemptAt = 0
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if row.Kind == ASCII(billing.OperationCheckout) && update.State.Final() {
			// The subject comes first, as in every other transaction.
			set := map[string]any{"checkout_operation": "", "updated_at": row.UpdatedAt}
			if update.SyncSubject {
				set["next_sync_at"] = row.UpdatedAt
			}
			if err := tx.Model(&Subject{}).Where("id = ? AND checkout_operation = ?", row.SubjectID, row.ID).
				Updates(set).Error; err != nil {
				return err
			}
		}
		if err := s.finish(tx, &Operation{}, row.ID, lease.Lease, map[string]any{
			"state": row.State, "customer_id": row.CustomerID, "checkout_id": row.CheckoutID,
			"first_attempt_at": row.FirstAttemptAt, "due_at": row.DueAt, "error_code": row.ErrorCode, "updated_at": row.UpdatedAt,
		}); err != nil {
			return err
		}
		if row.Kind == ASCII(billing.OperationCustomer) && update.State == billing.OperationSucceeded {
			if err := s.linkCustomer(tx, row); err != nil {
				return err
			}
		}
		return s.stillValid(lease.Lease)
	})
	if err != nil {
		return billing.Operation{}, classify("SaveOperation", err)
	}
	return s.operation(ref, row), nil
}

// linkCustomer fails if the subject or the customer already has another partner.
func (s *Store) linkCustomer(tx *gorm.DB, operation Operation) error {
	if err := insert(tx, &Customer{
		SubjectID: operation.SubjectID, Namespace: s.namespace, CustomerID: operation.CustomerID, CreatedAt: operation.UpdatedAt,
	}); err != nil {
		return err
	}
	linked, _, err := find[Customer](tx, "subject_id = ?", operation.SubjectID)
	if err == nil && linked.CustomerID != operation.CustomerID {
		err = fmt.Errorf("%w: the subject or the customer is linked already", billing.ErrConflict)
	}
	return err
}

// DueOperations implements billing.Store.
func (s *Store) DueOperations(ctx context.Context, limit int) ([]billing.OperationID, error) {
	if limit < 1 {
		return nil, invalid("the limit must be at least 1")
	}
	now := micros(s.clock.Now())
	var ids []billing.OperationID
	err := s.db.WithContext(ctx).Model(&Operation{}).
		Where("namespace = ? AND due_at > 0 AND due_at <= ? AND lease_until <= ?", s.namespace, now, now).
		Order("due_at, id").Limit(limit).Pluck("id", &ids).Error
	if err != nil {
		return nil, classify("DueOperations", err)
	}
	return ids, nil
}
