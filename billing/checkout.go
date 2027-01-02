package billing

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"time"
)

const (
	// operationLease is how long one worker has for an operation. A crashed one
	// keeps others waiting for that long.
	operationLease = 2 * time.Minute
	// callTimeout ends a worker's calls early enough to store the result.
	callTimeout = 100 * time.Second
	saveTimeout = 10 * time.Second
	// keyWindow is how long after the first attempt an operation ID may be sent
	// again. Providers promise to remember it for 24 hours. After that the same
	// request would create a second object.
	keyWindow = 23 * time.Hour
	// abandonAfter ends a checkout that never reached the provider. Its customer is
	// long gone.
	abandonAfter = 24 * time.Hour

	minBackoff = time.Minute
	maxBackoff = time.Hour

	// customerRequestKey is the same for every subject, so each has one customer.
	customerRequestKey = "customer"
)

// Why an operation, an event or a reconciliation ended or stopped, for operators. Failed provider calls are
// recorded with their kind and the provider's code instead.
const (
	codeAbandoned         = "abandoned"
	codeAlreadySubscribed = "already_subscribed"
	codeBlocked           = "subscription_quarantined"
	codeOfferUnavailable  = "offer_unavailable"
	codeUnknownOutcome    = "unknown_outcome"
	codeMultipleCustomers = "multiple_customers"
	codeMultipleCheckouts = "multiple_checkouts"
	codeCheckoutMissing   = "checkout_missing"
	codeConflict          = "conflict"
	codeUnknownCustomer   = "customer_quarantined"
	codeUnboundPrice      = "price_not_bound"
	codeBusy              = "subject_busy"
	codeInvalid           = "invalid_result"
	codeNotActivated      = "not_activated"
	codeSalesSuspended    = "sales_suspended"
	codeStore             = "store_unavailable"
)

// ErrorCodeUnknownCustomer is the code of an event whose customer is not one of Billing's.
// That is normal if the provider's account has other customers.
const ErrorCodeUnknownCustomer = "unknown_customer"

// Purchase is a request to subscribe.
type Purchase struct {
	// Subject is who pays. The caller has checked that the user may manage its billing.
	Subject SubjectRef
	Offer   OfferKey
	// RequestKey identifies the user's action, so that repeating it is harmless: a
	// random value made when the page with the button is shown, for example.
	RequestKey string
}

// CheckoutSession is a hosted checkout that the customer can still complete.
type CheckoutSession struct {
	Operation OperationID
	Offer     OfferKey
	// URL is the provider's payment page. Send it only to the user who asked, and do
	// not store or log it.
	URL       string
	ExpiresAt time.Time
}

// Checkout starts a subscription and returns the page where the customer pays. It
// returns a session only together with a usable URL. Paying there does not grant
// access by itself, and neither does coming back from it.
//
// Repeating a request, or asking for the same offer again, returns the checkout that
// is already open. The errors say what to do next:
//
//   - ErrUnavailable: try again with the same request key. Nothing is created twice.
//   - ErrCheckoutOpen: a checkout for another offer is open, and is returned.
//   - ErrCheckoutClosed: this request's checkout is over. Use a new request key.
//   - ErrAlreadySubscribed: send the customer to the Portal.
//   - ErrQuarantined: an operator has to look at the subject first.
//   - ErrSalesSuspended, ErrNotActivated: nothing is sold at the moment.
func (s *Service) Checkout(ctx context.Context, purchase Purchase) (CheckoutSession, error) {
	if err := purchase.Subject.Validate(); err != nil {
		return CheckoutSession{}, err
	}
	if _, err := s.bindings.catalog.PurchasableOffer(purchase.Offer); err != nil {
		return CheckoutSession{}, err
	}
	if err := s.maySell(ctx); err != nil {
		return CheckoutSession{}, err
	}
	access, err := s.store.Access(ctx, purchase.Subject)
	if err != nil {
		return CheckoutSession{}, err
	}
	if access.Quarantined {
		return CheckoutSession{}, ErrQuarantined
	}

	// The open checkout can turn out to be over, which makes room for this one.
	for range 3 {
		operation, err := s.store.BeginOperation(ctx, Intent{
			Subject: purchase.Subject, Kind: OperationCheckout, RequestKey: purchase.RequestKey,
			Offer: purchase.Offer, PriceID: s.bindings.prices[purchase.Offer],
		})
		taken := errors.Is(err, ErrCheckoutOpen)
		if err != nil && !taken {
			return CheckoutSession{}, err
		}
		operation, checkout, err := s.advance(ctx, operation.ID)
		if taken && operation.State.Final() {
			continue
		}
		if err != nil {
			return CheckoutSession{}, err
		}
		session := CheckoutSession{
			Operation: operation.ID, Offer: operation.Offer, URL: checkout.URL, ExpiresAt: checkout.ExpiresAt,
		}
		if operation.Offer != purchase.Offer {
			return session, ErrCheckoutOpen
		}
		return session, nil
	}
	return CheckoutSession{}, ErrUnavailable
}

// maySell returns an error while nothing may be sold. It comes right before every call that
// creates something at the provider. Looking at what was created earlier never needs it: a
// customer who has paid gets the plan, whatever was stopped since.
func (s *Service) maySell(ctx context.Context) error {
	sales, err := s.store.Sales(ctx)
	if err != nil {
		return err
	}
	if sales.Suspended {
		return ErrSalesSuspended
	}
	return s.CheckActivation(ctx)
}

// isStopped reports whether maySell refused, which is a decision and not a failure.
func isStopped(err error) bool {
	return errors.Is(err, ErrSalesSuspended) || errors.Is(err, ErrNotActivated)
}

// RecoverOperations continues up to limit operations that a crash, an outage or a
// customer who left has interrupted, and looks at open checkouts, which can have been
// paid or have expired. Run calls it. It returns how many it worked on.
//
// While nothing may be sold, it still finds what exists at the provider. An operation
// that would have to create something waits, which is not an error.
//
// The error joins the failures, each with its operation. They are tried again later,
// except for a checkout that the provider rejected, and for ErrQuarantined, which
// needs an operator.
//
// Several processes share the work: what another one has done meanwhile is left out.
func (s *Service) RecoverOperations(ctx context.Context, limit int) (int, error) {
	worked, _, err := s.recoverOperations(ctx, limit)
	return worked, err
}

// recoverOperations also reports whether there may be more than limit.
func (s *Service) recoverOperations(ctx context.Context, limit int) (worked int, more bool, err error) {
	due, err := s.store.DueOperations(ctx, limit)
	if err != nil {
		return 0, false, err
	}
	var failures []error
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		// Claiming counts as an attempt, so look first. Another process can still finish it
		// in between, which costs a call and nothing else.
		operation, err := s.store.Operation(ctx, id)
		if err == nil && (operation.DueAt.IsZero() || operation.DueAt.After(s.clock.Now())) {
			continue
		}
		if err == nil {
			operation, _, err = s.advance(ctx, id)
		}
		if errors.Is(err, ErrLeaseHeld) {
			continue
		}
		worked++
		// A checkout that is over is a result, unless the provider refused it.
		if err == nil || isStopped(err) || operation.State.Final() && kindOf(err) == "" {
			continue
		}
		failures = append(failures, fmt.Errorf("operation %s: %w", id, err))
		if errors.Is(err, errRateLimited) {
			break
		}
	}
	return worked, worked > 0 && len(due) == limit, errors.Join(failures...)
}

// advance takes an operation as far as it gets now. It returns no error only for a
// checkout that is open and for a customer that exists.
func (s *Service) advance(ctx context.Context, id OperationID) (Operation, Checkout, error) {
	lease, err := s.store.ClaimOperation(ctx, id, s.owner, operationLease)
	if errors.Is(err, ErrConflict) { // it is over
		operation, err := s.store.Operation(ctx, id)
		if err == nil {
			err = closedError(operation)
		}
		return operation, Checkout{}, err
	}
	if err != nil {
		return Operation{}, Checkout{}, tryAgain(err)
	}

	calls, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var result outcome
	if lease.Operation.Kind == OperationCustomer {
		result = s.advanceCustomer(calls, lease)
	} else {
		result = s.advanceCheckout(calls, lease)
	}
	operation, err := s.save(ctx, lease, result.update)
	if errors.Is(err, ErrConflict) {
		// The provider's object belongs to something else already.
		operation, err = s.save(ctx, lease, quarantine(codeConflict).update)
	}
	switch {
	case result.err != nil:
		return operation, Checkout{}, result.err
	case err != nil:
		// The result is not stored, so nobody may see it. It will be found again.
		return Operation{}, Checkout{}, tryAgain(err)
	case operation.State == OperationOpen:
		return operation, result.checkout, nil
	}
	return operation, Checkout{}, closedError(operation)
}

// save stores a result even if the caller is gone by now.
func (s *Service) save(ctx context.Context, lease OperationLease, update OperationUpdate) (Operation, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	return s.store.SaveOperation(ctx, lease, update)
}

// tryAgain makes a lost race match ErrUnavailable: the caller has done nothing wrong.
func tryAgain(err error) error {
	if errors.Is(err, ErrLeaseHeld) || errors.Is(err, ErrLeaseLost) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

// closedError says why an operation that is over has no checkout to show.
func closedError(operation Operation) error {
	switch {
	case operation.State == OperationQuarantined || operation.ErrorCode == codeBlocked:
		return ErrQuarantined
	case operation.Kind == OperationCustomer && operation.State == OperationSucceeded:
		return nil
	case operation.ErrorCode == codeAlreadySubscribed:
		return ErrAlreadySubscribed
	}
	return ErrCheckoutClosed
}

// outcome is what one worker learned about an operation.
type outcome struct {
	update   OperationUpdate
	checkout Checkout
	err      error
}

func quarantine(code string) outcome {
	return outcome{update: OperationUpdate{State: OperationQuarantined, ErrorCode: code}}
}

func failed(code string) outcome {
	return outcome{update: OperationUpdate{State: OperationFailed, ErrorCode: code}}
}

// outOfDate asks for a reconciliation, since the stored access may be older than what
// the provider just said.
func outOfDate(result outcome) outcome {
	result.update.SyncSubject = true
	return result
}

// later leaves the operation as it is and tries again after a while. Set unsent if
// it is pending and this attempt has created nothing for certain.
func (s *Service) later(lease OperationLease, err error, unsent bool) outcome {
	operation := lease.Operation
	return outcome{err: err, update: OperationUpdate{
		State: operation.State, ErrorCode: codeOf(err), DueAt: s.clock.Now().Add(backoff(string(operation.ID), operation.Attempts)),
		Unsent: unsent,
	}}
}

// refused ends a checkout that the provider will never accept.
func (s *Service) refused(lease OperationLease, err error) outcome {
	kind := kindOf(err)
	if kind == ProviderRejected || kind == ProviderNotFound {
		result := failed(codeOf(err))
		result.err = err
		return result
	}
	return s.later(lease, err, kind != ProviderAmbiguous)
}

// mayRepeat reports whether the provider still knows the operation's key.
func (s *Service) mayRepeat(lease OperationLease) bool {
	return lease.First || s.clock.Now().Before(lease.Operation.FirstAttemptAt.Add(keyWindow))
}

// advanceCustomer creates the customer, or finds the one that was created before.
func (s *Service) advanceCustomer(ctx context.Context, lease OperationLease) outcome {
	id := lease.Operation.ID
	succeeded := func(customer Customer) outcome {
		return outcome{update: OperationUpdate{State: OperationSucceeded, CustomerID: customer.ID}}
	}
	var unknown error
	if s.mayRepeat(lease) {
		// The same key returns the same customer, without the delay of a search.
		var customer Customer
		err := s.maySell(ctx)
		if err == nil {
			customer, err = s.provider.CreateCustomer(ctx, CustomerRequest{Operation: id})
		}
		if err == nil {
			return succeeded(customer)
		}
		if lease.First || kindOf(err) != ProviderAmbiguous && !isStopped(err) {
			// Never failed for good, since a subject has only this one operation.
			return s.later(lease, err, kindOf(err) != ProviderAmbiguous)
		}
		unknown = err
	}
	found, err := s.provider.FindCustomers(ctx, id)
	switch {
	case err != nil:
		return s.later(lease, err, false)
	case len(found) == 1:
		return succeeded(found[0])
	case len(found) > 1:
		return quarantine(codeMultipleCustomers)
	case unknown != nil:
		return s.later(lease, unknown, false)
	}
	return quarantine(codeUnknownOutcome)
}

// customer returns the subject's customer, and creates it if there is none.
func (s *Service) customer(ctx context.Context, subject SubjectRef) (string, error) {
	id, err := s.store.Customer(ctx, subject)
	if !errors.Is(err, ErrNotFound) {
		return id, err
	}
	operation, err := s.store.BeginOperation(ctx, Intent{
		Subject: subject, Kind: OperationCustomer, RequestKey: customerRequestKey,
	})
	if err != nil {
		return "", err
	}
	operation, _, err = s.advance(ctx, operation.ID)
	return operation.CustomerID, err
}

// advanceCheckout looks for what earlier attempts have created before it creates
// anything.
func (s *Service) advanceCheckout(ctx context.Context, lease OperationLease) outcome {
	operation := lease.Operation
	if operation.CheckoutID != "" {
		checkout, err := s.provider.Checkout(ctx, operation.CheckoutID)
		if kindOf(err) == ProviderNotFound {
			return quarantine(codeCheckoutMissing)
		}
		if err != nil {
			return s.later(lease, err, false)
		}
		return s.settle(operation, checkout)
	}
	if lease.First && !s.clock.Now().Before(operation.CreatedAt.Add(abandonAfter)) {
		return failed(codeAbandoned)
	}
	customerID, err := s.customer(ctx, operation.Subject)
	if err != nil {
		return s.later(lease, err, true)
	}
	if !lease.First {
		found, err := s.provider.FindCheckouts(ctx, customerID, operation.ID)
		switch {
		case err != nil:
			return s.later(lease, err, false)
		case len(found) == 1:
			return s.settle(operation, found[0])
		case len(found) > 1:
			return quarantine(codeMultipleCheckouts)
		case !s.mayRepeat(lease):
			return quarantine(codeUnknownOutcome)
		}
	}

	// From here on no customer can pay for an earlier attempt: its page would have
	// been found, and its address was never given to anyone.
	observedAt := s.clock.Now()
	subscriptions, err := s.provider.Subscriptions(ctx, customerID)
	if err != nil {
		return s.refused(lease, err)
	}
	// Before the verdict too, which a configuration that nobody verified must not give.
	if err := s.maySell(ctx); err != nil {
		return s.later(lease, err, true)
	}
	if offer, ok := s.bindings.catalog.Offer(operation.Offer); !ok || offer.Archived || s.bindings.prices[offer.Key] != operation.PriceID {
		return failed(codeOfferUnavailable)
	}
	access, err := Evaluate(s.bindings, Observation{
		Namespace: s.bindings.namespace, CustomerID: customerID, ObservedAt: observedAt, Subscriptions: subscriptions,
	})
	switch {
	case err != nil:
		return s.later(lease, err, true)
	case access.Quarantined:
		return outOfDate(failed(codeBlocked))
	case access.Reason != ReasonNoSubscription && access.Reason != ReasonEnded:
		return outOfDate(failed(codeAlreadySubscribed))
	}

	checkout, err := s.provider.CreateCheckout(ctx, CheckoutRequest{
		Operation: operation.ID, CustomerID: customerID, PriceID: operation.PriceID,
		SuccessURL: s.checkoutSuccessURL, CancelURL: s.checkoutCancelURL,
	})
	if err != nil {
		return s.refused(lease, err)
	}
	return s.settle(operation, checkout)
}

// settle turns the provider's state of a checkout into the operation's.
func (s *Service) settle(operation Operation, checkout Checkout) outcome {
	update := OperationUpdate{CheckoutID: checkout.ID, CustomerID: checkout.CustomerID}
	switch checkout.Status {
	case CheckoutComplete:
		// Reading the subscription is another step, which a crash must not lose.
		update.State, update.SyncSubject = OperationSucceeded, true
	case CheckoutExpired:
		update.State = OperationExpired
	default:
		// The webhook can get lost, so look from time to time whether it was paid.
		now := s.clock.Now()
		update.State, update.DueAt = OperationOpen, now.Add(backoff(string(operation.ID), operation.Attempts))
		if soon := now.Add(minBackoff); checkout.ExpiresAt.After(soon) {
			update.DueAt = earliest(update.DueAt, checkout.ExpiresAt)
		} else {
			update.DueAt = soon
		}
	}
	return outcome{update: update, checkout: checkout}
}

// backoff doubles with every attempt, counted from 1. Up to a quarter is added, so
// that what failed together does not all come back together.
func backoff(id string, attempt int) time.Duration {
	wait := maxBackoff
	if shift := attempt - 1; shift < 6 {
		wait = min(minBackoff<<shift, maxBackoff)
	}
	return wait + upTo(wait/4, id, attempt)
}

// upTo returns a part of limit that is always the same for the same values.
func upTo(limit time.Duration, values ...any) time.Duration {
	hash := fnv.New32a()
	_, _ = fmt.Fprintln(hash, values...)
	return limit * time.Duration(hash.Sum32()%1000) / 1000
}

func kindOf(err error) ProviderErrorKind {
	var failure *ProviderError
	if errors.As(err, &failure) {
		return failure.Kind
	}
	return ""
}

var errorCodePattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// codeOf returns a short code that is safe to store.
func codeOf(err error) string {
	var failure *ProviderError
	if !errors.As(err, &failure) {
		switch {
		case errors.Is(err, ErrQuarantined):
			return codeUnknownCustomer
		case errors.Is(err, ErrConflict):
			return codeConflict
		case errors.Is(err, ErrSetupMismatch):
			return codeUnboundPrice
		case errors.Is(err, ErrSalesSuspended):
			return codeSalesSuspended
		case errors.Is(err, ErrNotActivated):
			return codeNotActivated
		case errors.Is(err, ErrInvalidObservation), errors.Is(err, ErrInvalidRequest):
			return codeInvalid // a clock that went back, or a bug
		}
		return codeStore
	}
	code := string(failure.Kind)
	if full := code + "." + failure.Code; len(full) <= 64 && errorCodePattern.MatchString(full) {
		code = full
	}
	return code
}
