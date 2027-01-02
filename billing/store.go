package billing

import (
	"context"
	"time"
)

// Store keeps billing state for one namespace. It may still change while the first
// flows are built on it.
//
// An error that matches ErrUnavailable means the store could not answer. It is
// never a reason to grant access, and never the same as having no subscription.
type Store interface {
	// Namespace returns the namespace whose state this is. New refuses a store of
	// another one.
	Namespace() Namespace

	// Access returns the stored decision, or a zero Access if there is none.
	Access(context.Context, SubjectRef) (Access, error)

	// ClaimSubject gives one worker the right to fetch and apply the subject's
	// state. It returns ErrLeaseHeld while another worker has it. Claim before
	// asking the provider.
	ClaimSubject(ctx context.Context, subject SubjectRef, owner string, ttl time.Duration) (SubjectLease, error)
	// ReleaseSubject ends a lease without a projection. It returns ErrLeaseLost if the
	// lease already ended.
	ReleaseSubject(context.Context, SubjectLease, SubjectResult) error
	// Apply stores a decision and everything that belongs to it in one
	// transaction, and ends the lease. It returns ErrLeaseLost, without writing
	// anything, if the lease of the subject or of the event has ended.
	//
	// Apply and ReleaseSubject keep the time of the next reconciliation if a
	// checkout has changed it since the claim.
	Apply(context.Context, SubjectLease, Projection) error
	// DueSubjects returns up to limit subjects whose Projection.NextSync has passed.
	DueSubjects(ctx context.Context, limit int) ([]SubjectRef, error)
	// ScheduleAll makes every subject with a customer due, and returns how many were not
	// due already.
	ScheduleAll(context.Context) (int, error)
	// OpenCheckout returns the subject's unfinished checkout, or ErrNotFound.
	OpenCheckout(context.Context, SubjectRef) (OperationID, error)

	// Customer returns the provider customer linked to a subject, or ErrNotFound.
	Customer(context.Context, SubjectRef) (string, error)
	// CustomerSubject returns the subject linked to a provider customer, or ErrNotFound.
	CustomerSubject(ctx context.Context, customerID string) (SubjectRef, error)

	// BeginOperation records what is about to be created at the provider. Repeating
	// a request key returns the operation already recorded. It returns ErrConflict if
	// the key was used for another offer, and ErrCheckoutOpen together with the open
	// operation if the subject has another unfinished checkout.
	BeginOperation(context.Context, Intent) (Operation, error)
	// Operation returns an operation, or ErrNotFound.
	Operation(context.Context, OperationID) (Operation, error)
	// ClaimOperation gives one worker the right to call the provider for an
	// operation. It returns ErrConflict if the operation is finished or quarantined.
	ClaimOperation(ctx context.Context, id OperationID, owner string, ttl time.Duration) (OperationLease, error)
	// SaveOperation stores the outcome of the call and ends the lease. A finished
	// checkout makes room for the next one. A customer that succeeded is linked to
	// its subject in the same transaction.
	SaveOperation(context.Context, OperationLease, OperationUpdate) (Operation, error)
	// DueOperations returns up to limit unfinished operations whose DueAt has passed.
	DueOperations(ctx context.Context, limit int) ([]OperationID, error)

	// ReceiveEvent records a verified event. It returns false if the event was
	// already recorded. Acknowledge the event only if there is no error.
	ReceiveEvent(context.Context, Event) (bool, error)
	// ClaimEvent claims an event that is due. It returns ErrNotFound if it gets none.
	ClaimEvent(ctx context.Context, owner string, ttl time.Duration) (EventLease, error)
	// FinishEvent ends the processing of an event that changes no access. An event
	// that does is finished by Apply.
	FinishEvent(context.Context, EventLease, EventResult) error

	// SaveOffers records the price of every bound offer. A recorded offer never
	// changes its terms or its price: that is an ErrConflict.
	SaveOffers(context.Context, *Bindings) error
	// OfferBindings returns every price ever recorded.
	OfferBindings(context.Context) ([]OfferBinding, error)

	// Events, Operations and SubjectProblems return up to limit rows for operators, the
	// latest first. An empty state means any.
	Events(ctx context.Context, state EventState, limit int) ([]EventRecord, error)
	Operations(ctx context.Context, state OperationState, limit int) ([]Operation, error)
	SubjectProblems(ctx context.Context, limit int) ([]SubjectProblem, error)
	Health(context.Context) (Health, error)
	// RetryEvent makes a dead event pending, with all its attempts. It returns
	// ErrConflict if the event is not dead or its customer is not linked.
	RetryEvent(ctx context.Context, eventID, actor string) error
	// ReleaseOperation ends a quarantine. A checkout fails and makes its subject due. A
	// customer becomes pending and due. It returns ErrConflict if the operation is not
	// quarantined, or was worked on since the decision.
	ReleaseOperation(context.Context, Release) (Operation, error)

	// RecordActivation adds the result of a check. Earlier results are kept.
	RecordActivation(context.Context, ActivationCheck) error
	// Deactivate adds a failed check that counts from now on, even if an earlier one has a
	// later time from another machine's clock.
	Deactivate(ctx context.Context, fingerprint, actor string) error
	// Activated reports whether the latest check of a fingerprint verified it.
	Activated(ctx context.Context, fingerprint string) (bool, error)

	// SetSales suspends or resumes all new sales of the namespace. The change counts for
	// every process once SetSales returns, whatever their clocks and configurations are.
	// Earlier changes are kept.
	SetSales(ctx context.Context, suspended bool, actor string) error
	// Sales returns the latest change, or a zero SalesState if there is none.
	Sales(context.Context) (SalesState, error)
}

// SalesState says whether an operator has suspended new sales.
type SalesState struct {
	Suspended bool
	Actor     string
	ChangedAt time.Time // by the clock of the process that changed it
}

const (
	// MinLease and MaxLease bound how long a claim lasts.
	MinLease = time.Second
	MaxLease = 10 * time.Minute
	// OperationGrace is how long a new operation is left to the request that
	// created it before DueOperations returns it.
	OperationGrace = time.Minute
)

// Lease is a claim that ends at Until. Epoch grows with every claim of the same
// row, so a write can tell its own claim from a later one.
type Lease struct {
	Owner     string
	Epoch     int64
	ClaimedAt time.Time
	Until     time.Time
}

// SubjectLease is a claim on a subject.
type SubjectLease struct {
	Lease
	Subject  SubjectRef
	RowID    string    // the store's own ID
	NextSync time.Time // as stored when it was claimed
	Failures int       // how many attempts have failed since the last Apply
}

// SubjectResult ends a claim without a projection. The zero value only ends it.
type SubjectResult struct {
	RetryAt   time.Time // the attempt failed: reconcile again at this time
	ErrorCode string    // a short code, never a provider message
}

// Projection is what a worker learned about a subject while it held the lease.
type Projection struct {
	// Access must have been observed after the lease was claimed.
	Access Access
	// Subscriptions are kept for operators. Leave out those without an ID and those
	// of another customer.
	Subscriptions []Subscription
	// Event is finished together with the projection, if there is one.
	Event *EventLease
	// NextSync is when the subject has to be reconciled again. Zero means never.
	NextSync time.Time
	// Actor is who caused the change, for the audit trail. Empty means "system".
	Actor string
}

// OperationKind says what an operation creates.
type OperationKind string

// The kinds of operation.
const (
	OperationCustomer OperationKind = "customer"
	OperationCheckout OperationKind = "checkout"
)

// OperationState is how far an operation has come.
type OperationState string

// The operation states. Only the last three are final.
const (
	// OperationPending means the provider object may or may not exist.
	OperationPending OperationState = "pending"
	// OperationOpen means the checkout exists and the customer can still pay.
	OperationOpen OperationState = "open"
	// OperationQuarantined means an operator has to decide. A quarantined checkout
	// keeps blocking new ones.
	OperationQuarantined OperationState = "quarantined"
	OperationSucceeded   OperationState = "succeeded"
	OperationExpired     OperationState = "expired"
	OperationFailed      OperationState = "failed"
)

// Final reports whether the operation is over.
func (s OperationState) Final() bool {
	return s == OperationSucceeded || s == OperationExpired || s == OperationFailed
}

// Intent is a write that is about to be sent to the provider.
type Intent struct {
	Subject SubjectRef
	Kind    OperationKind
	// RequestKey identifies the caller's action, so that repeating it is harmless.
	RequestKey string
	Offer      OfferKey // for a checkout
	PriceID    string   // for a checkout: the offer's price at this moment
}

// Operation is a recorded Intent.
type Operation struct {
	Intent
	ID         OperationID
	State      OperationState
	CustomerID string // once known
	CheckoutID string // once known
	Attempts   int
	// FirstAttemptAt is when the provider may have seen the operation for the first
	// time. Its memory of the idempotency key starts there. It is zero as long as
	// every attempt ended with OperationUpdate.Unsent.
	FirstAttemptAt time.Time
	DueAt          time.Time
	ErrorCode      string
	CreatedAt      time.Time
}

// OperationLease is a claim on an operation.
type OperationLease struct {
	Lease
	Operation Operation
	// First is set if no earlier attempt can have reached the provider.
	First bool
}

// OperationUpdate is the outcome of working on an operation.
type OperationUpdate struct {
	State      OperationState
	CustomerID string // keeps the stored value if empty
	CheckoutID string // keeps the stored value if empty
	// Unsent is set if this attempt has created nothing for certain. It is for
	// pending operations only.
	Unsent bool
	// SyncSubject makes the subject due for reconciliation in the same transaction. It
	// is for checkouts that are over.
	SyncSubject bool
	// DueAt is when to look again. Zero means as soon as possible, so that no
	// unfinished operation is ever forgotten. Final and quarantined ones are not due.
	DueAt     time.Time
	ErrorCode string // a short code, never a provider message
}

// Event is a reference to a verified provider event. It says that something
// changed, not what the state is now.
type Event struct {
	ID             string
	Type           string
	CustomerID     string // empty if the event does not name one
	SubscriptionID string // empty if the event does not name one
	CheckoutID     string // empty if the event does not name one
}

// EventLease is a claim on an event.
type EventLease struct {
	Lease
	Event    Event
	RowID    string // the store's own ID
	Attempts int    // how often it was claimed, this time included
}

// EventResult ends a claim without a projection. The zero value means done.
type EventResult struct {
	RetryAt   time.Time // try again at this time
	Dead      bool      // give up until an operator replays the event
	ErrorCode string    // a short code, never a provider message
}
