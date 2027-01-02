package billing

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// These functions are for the application's operators. None of them grants access: what
// they change only makes Billing ask the provider again. Do not expose them to users.

// EventState says how far the processing of an event has come.
type EventState string

// The event states.
const (
	EventPending EventState = "pending"
	EventDone    EventState = "done"
	// EventDead means that Billing gave up. See Service.RetryEvent.
	EventDead EventState = "dead"
)

// EventRecord is a received event and what became of it.
type EventRecord struct {
	Event
	State       EventState
	Attempts    int
	ErrorCode   string
	DueAt       time.Time // zero unless it is pending
	ReceivedAt  time.Time
	CompletedAt time.Time // zero while it is pending
}

// SubjectProblem is a subject that needs a look.
type SubjectProblem struct {
	Subject     SubjectRef
	Plan        PlanKey // as last stored; it may have ended since
	Status      SubscriptionStatus
	Reason      AccessReason
	Quarantined bool
	// Lapsed is set if a paid plan ended because Billing could not confirm it in time.
	Lapsed bool
	// Unconfirmed is set if the provider shows no payment for an active subscription.
	Unconfirmed bool
	Failures    int    // since the last success
	ErrorCode   string // of the last failure
	NextSync    time.Time
}

// Health counts what an operator should know about. It names no customer.
type Health struct {
	// Due counts the events, subjects and operations whose time has come, and DueSince is
	// how long the oldest has waited. It stays close to now while Service.Run is running
	// somewhere.
	Due      int
	DueSince time.Time
	// DeadEvents are those that Billing gave up, except for UnlinkedEvents, which belong
	// to customers that Billing did not create.
	DeadEvents     int
	UnlinkedEvents int
	// QuarantinedOperations wait for Service.Release.
	QuarantinedOperations int
	// QuarantinedSubjects have subscriptions that Billing does not understand.
	QuarantinedSubjects int
	// FailingSubjects could not be reconciled the last time.
	FailingSubjects int
	// LapsedSubjects lost a paid plan because Billing could not confirm it in time.
	LapsedSubjects int
	// UnconfirmedSubjects have an active subscription, and the provider shows no payment for
	// it. They are on the default plan.
	UnconfirmedSubjects int
}

// Release is the end of a quarantine.
type Release struct {
	Operation OperationID
	// Attempts is the Operation.Attempts that the decision is based on.
	Attempts int
	// StartOver is for a customer operation whose object does not exist: it may be
	// created again.
	StartOver bool
	Actor     string // for the audit trail; empty means "system"
}

// Events returns up to limit events in the given state, or in any if it is empty. The
// latest comes first.
func (s *Service) Events(ctx context.Context, state EventState, limit int) ([]EventRecord, error) {
	switch state {
	case "", EventPending, EventDone, EventDead:
		return s.store.Events(ctx, state, limit)
	}
	return nil, fmt.Errorf("%w: no event has the state %q", ErrInvalidRequest, state)
}

// RetryEvent makes a dead event pending again. Like any other, it only leads to another
// look at the customer's current state. The actor is kept in the audit trail.
//
// It returns ErrConflict if the event is not dead, or if its customer is not one of
// Billing's: retrying cannot help then.
func (s *Service) RetryEvent(ctx context.Context, eventID, actor string) error {
	return s.store.RetryEvent(ctx, eventID, actor)
}

// Operations returns up to limit operations in the given state, or in any if it is
// empty. The latest comes first.
func (s *Service) Operations(ctx context.Context, state OperationState, limit int) ([]Operation, error) {
	switch state {
	case "", OperationPending, OperationOpen, OperationQuarantined, OperationSucceeded, OperationExpired, OperationFailed:
		return s.store.Operations(ctx, state, limit)
	}
	return nil, fmt.Errorf("%w: no operation has the state %q", ErrInvalidRequest, state)
}

// Operation returns one operation, or ErrNotFound.
func (s *Service) Operation(ctx context.Context, id OperationID) (Operation, error) {
	return s.store.Operation(ctx, id)
}

// SubjectProblems returns up to limit subjects that Health counts.
func (s *Service) SubjectProblems(ctx context.Context, limit int) ([]SubjectProblem, error) {
	return s.store.SubjectProblems(ctx, limit)
}

// Health returns the current numbers.
func (s *Service) Health(ctx context.Context) (Health, error) { return s.store.Health(ctx) }

// CheckSetup compares the configuration with the provider's, as Activate does, and
// records nothing.
func (s *Service) CheckSetup(ctx context.Context) error {
	mismatch, err := s.compareSetup(ctx)
	return errors.Join(err, mismatch)
}

// Release ends the quarantine of an operation, after asking the provider what exists now.
//
// A checkout is closed, so that the subject can start another one, and the subject is
// reconciled in case it was paid after all. Release returns ErrCheckoutOpen while the
// customer could still pay for it: expire it at the provider, or wait a day.
//
// A customer is looked up once more, and created if it does not exist. Release returns
// ErrConflict while there are several: delete all but one at the provider first.
//
// It returns ErrConflict too if the operation is not quarantined.
func (s *Service) Release(ctx context.Context, id OperationID, actor string) (Operation, error) {
	operation, err := s.store.Operation(ctx, id)
	if err != nil {
		return Operation{}, err
	}
	if operation.State != OperationQuarantined {
		return operation, fmt.Errorf("%w: the operation is %s", ErrConflict, operation.State)
	}
	calls, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	release := Release{Operation: id, Attempts: operation.Attempts, Actor: actor}
	if operation.Kind == OperationCustomer {
		found, err := s.provider.FindCustomers(calls, id)
		if err != nil {
			return operation, err
		}
		if len(found) > 1 {
			return operation, fmt.Errorf("%w: the provider has %d customers of this operation", ErrConflict, len(found))
		}
		release.StartOver = len(found) == 0
	} else if err := s.checkUnpayable(calls, operation); err != nil {
		return operation, err
	}
	return s.store.ReleaseOperation(ctx, release)
}

// checkUnpayable returns ErrCheckoutOpen if the customer could still pay for anything
// that the operation created.
func (s *Service) checkUnpayable(ctx context.Context, operation Operation) error {
	var found []Checkout
	if operation.CheckoutID != "" {
		checkout, err := s.provider.Checkout(ctx, operation.CheckoutID)
		if err != nil && kindOf(err) != ProviderNotFound {
			return err
		}
		if err == nil {
			found = append(found, checkout)
		}
	}
	customerID, err := s.store.Customer(ctx, operation.Subject)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil { // without a customer there is no checkout either
		listed, err := s.provider.FindCheckouts(ctx, customerID, operation.ID)
		if err != nil {
			return err
		}
		found = append(found, listed...)
	}
	for _, checkout := range found {
		if checkout.Status != CheckoutComplete && checkout.Status != CheckoutExpired {
			return fmt.Errorf("%w at the provider", ErrCheckoutOpen)
		}
	}
	return nil
}
