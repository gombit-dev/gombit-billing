package billing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	// subjectLease is how long one worker has for a subject.
	subjectLease = 2 * time.Minute
	// eventLease covers looking after a checkout and the subject.
	eventLease = 5 * time.Minute

	// syncEvery is the longest time between two reconciliations of a subscriber. It
	// leaves several attempts before access ends after MaxAccessAge.
	syncEvery = 6 * time.Hour
	// renewalDelay is how long after the end of a period to look for the next one.
	renewalDelay = 10 * time.Second
	// renewalCheck is the longest time between two looks at a renewal that is being
	// charged, in case the webhook gets lost.
	renewalCheck = 15 * time.Minute

	// maxAttempts gives up an event after about a day of failures.
	maxAttempts = 30
	// maxUnlinkedAttempts gives up an event of an unknown customer after half an hour.
	// A customer is linked before its checkout exists, so it is usually not ours.
	maxUnlinkedAttempts = 6

	minBusyWait = 5 * time.Second
	maxBusyWait = time.Minute
)

// Namespace returns the environment that the service works in.
func (s *Service) Namespace() Namespace { return s.bindings.namespace }

// Entitlements returns what the subject may do now. It reads the stored state and never
// asks the provider. A subject without a subscription gets the default plan.
//
// An error, such as ErrUnavailable, means that the answer is not known. Refuse the
// action then, and do not treat the subject as a free one.
func (s *Service) Entitlements(ctx context.Context, subject SubjectRef) (Entitlements, error) {
	access, err := s.store.Access(ctx, subject)
	if err != nil {
		return Entitlements{}, err
	}
	return s.bindings.catalog.Entitlements(access, s.clock.Now()), nil
}

// Receive records an event that the provider's adapter has verified. It returns false
// for one that is already recorded. Acknowledge the delivery only if there is no error.
//
// The event is a hint to look at the customer's state again, which ProcessEvents does.
func (s *Service) Receive(ctx context.Context, event Event) (bool, error) {
	return s.store.ReceiveEvent(ctx, event)
}

// Reconcile reads the subject's subscriptions from the provider and stores the access
// that follows from them. It does nothing for a subject that was never a customer.
//
// If it fails, the access stored before stays as it is and ends on time by itself, and
// another attempt is scheduled for ReconcileDue.
//
// The actor is recorded if the access changes. Empty means "system".
func (s *Service) Reconcile(ctx context.Context, subject SubjectRef, actor string) error {
	if err := ValidateActor(actor); err != nil {
		return err
	}
	return tryAgain(s.sync(ctx, subject, reason{actor: actor}))
}

// ReconcileAll makes everyone due who has ever started a checkout, also those without a
// current subscription, and returns how many that are. Run does the work, one subject
// after the other. It is for operators who do not trust the stored state, for example
// after restoring a backup.
func (s *Service) ReconcileAll(ctx context.Context) (int, error) { return s.store.ScheduleAll(ctx) }

// ReconcileDue reconciles up to limit subjects whose time has come: subscribers a few
// times a day and right after the end of their period, anyone whose checkout was just
// paid, and those whose last attempt failed. It returns how many it worked on. The error
// joins the failures, which are tried again later.
//
// Several processes share the work: what another one has done meanwhile is left out.
func (s *Service) ReconcileDue(ctx context.Context, limit int) (int, error) {
	worked, _, err := s.reconcileDue(ctx, limit)
	return worked, err
}

// reconcileDue also reports whether there may be more than limit.
func (s *Service) reconcileDue(ctx context.Context, limit int) (worked int, more bool, err error) {
	due, err := s.store.DueSubjects(ctx, limit)
	if err != nil {
		return 0, false, err
	}
	var failures []error
	for _, subject := range due {
		if ctx.Err() != nil {
			break
		}
		err := s.sync(ctx, subject, reason{due: true})
		if isBusy(err) || errors.Is(err, errNotDue) {
			continue
		}
		worked++
		if err != nil {
			failures = append(failures, fmt.Errorf("subject %s: %w", subject, err))
		}
		if errors.Is(err, errRateLimited) {
			break
		}
	}
	return worked, worked > 0 && len(due) == limit, errors.Join(failures...)
}

// ProcessEvents works on up to limit events that Receive has recorded. Each one makes it
// read the customer's current state, so their order does not matter. It returns how many
// it worked on.
//
// The error joins the failures. They are tried again for about a day and then given up.
// The same goes, after half an hour, for events of customers that Billing did not create.
func (s *Service) ProcessEvents(ctx context.Context, limit int) (int, error) {
	worked := 0
	var failures []error
	for worked < limit && ctx.Err() == nil {
		lease, err := s.store.ClaimEvent(ctx, s.owner, eventLease)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			failures = append(failures, err)
			break
		}
		worked++
		if err := s.process(ctx, lease); err != nil {
			failures = append(failures, fmt.Errorf("event %s: %w", lease.Event.ID, err))
			if errors.Is(err, errRateLimited) {
				break
			}
		}
	}
	return worked, errors.Join(failures...)
}

// process brings the event's customer up to date, or decides when to try again.
func (s *Service) process(ctx context.Context, lease EventLease) error {
	subject, err := s.store.CustomerSubject(ctx, lease.Event.CustomerID)
	unlinked := errors.Is(err, ErrNotFound)
	if err == nil {
		if lease.Event.CheckoutID != "" {
			s.refreshCheckout(ctx, subject, lease.Event.CheckoutID)
		}
		err = s.sync(ctx, subject, reason{event: &lease})
	}
	if err == nil {
		return nil
	}

	now := s.clock.Now()
	result := EventResult{RetryAt: now.Add(backoff(lease.Event.ID, lease.Attempts)), ErrorCode: codeOf(err)}
	quiet, last := false, lease.Attempts >= maxAttempts
	switch {
	case isBusy(err): // the others will be done soon
		quiet, last = true, false
		result = EventResult{RetryAt: now.Add(busyWait(lease)), ErrorCode: codeBusy}
	case ctx.Err() != nil: // this process is stopping
		quiet, last, result.RetryAt = true, false, now
	case unlinked:
		quiet, last, result.ErrorCode = true, lease.Attempts >= maxUnlinkedAttempts, ErrorCodeUnknownCustomer
	}
	if last {
		result.RetryAt, result.Dead, quiet = time.Time{}, true, false
		err = fmt.Errorf("given up after %d attempts (%s): %w", lease.Attempts, result.ErrorCode, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	// Without this result the event comes back when its lease ends.
	if failure := s.store.FinishEvent(ctx, lease, result); failure != nil && !errors.Is(failure, ErrLeaseLost) {
		return errors.Join(err, failure)
	}
	if quiet {
		return nil
	}
	return err
}

func isBusy(err error) bool { return errors.Is(err, ErrLeaseHeld) || errors.Is(err, ErrLeaseLost) }

func busyWait(lease EventLease) time.Duration {
	wait := maxBusyWait
	if shift := lease.Attempts - 1; shift < 4 {
		wait = min(minBusyWait<<shift, maxBusyWait)
	}
	return wait + upTo(wait/4, lease.Event.ID, lease.Attempts)
}

// refreshCheckout makes room for the next checkout if this one is over. It may fail: the
// operation has its own schedule, and access does not depend on it.
func (s *Service) refreshCheckout(ctx context.Context, subject SubjectRef, checkoutID string) {
	id, err := s.store.OpenCheckout(ctx, subject)
	if err != nil {
		return
	}
	// Anything else could create a checkout, and this is not the place for that.
	if operation, err := s.store.Operation(ctx, id); err == nil && operation.CheckoutID == checkoutID {
		_, _, _ = s.advance(ctx, id)
	}
}

// reason is why a subject is reconciled.
type reason struct {
	event *EventLease // it is finished together with the subject
	actor string      // who asked for it
	due   bool        // its time has come, unless another process was faster
}

var errNotDue = errors.New("billing: another process has done it")

// sync is the only way to change a subject's access: claim it, ask the provider, and
// apply the answer.
func (s *Service) sync(ctx context.Context, subject SubjectRef, why reason) error {
	customerID, err := s.store.Customer(ctx, subject)
	if errors.Is(err, ErrNotFound) && why.event == nil {
		return nil
	}
	if err != nil {
		return err
	}
	lease, err := s.store.ClaimSubject(ctx, subject, s.owner, subjectLease)
	if err != nil {
		return err
	}
	var projection Projection
	if why.due && (lease.NextSync.IsZero() || lease.NextSync.After(s.clock.Now())) {
		err = errNotDue
	} else {
		projection, err = s.observe(ctx, subject, customerID)
	}

	stopping := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err == nil {
		projection.Event, projection.Actor = why.event, why.actor
		if err = s.store.Apply(ctx, lease, projection); err == nil {
			return nil
		}
	}
	var result SubjectResult
	if !stopping && !isBusy(err) && !errors.Is(err, errNotDue) {
		result = SubjectResult{
			RetryAt: s.clock.Now().Add(backoff(subject.String(), lease.Failures+1)), ErrorCode: codeOf(err),
		}
	}
	// If this fails as well, the lease ends by itself.
	_ = s.store.ReleaseSubject(ctx, lease, result)
	return err
}

// observe asks the provider for the customer's state and decides what it means.
func (s *Service) observe(ctx context.Context, subject SubjectRef, customerID string) (Projection, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	observedAt := s.clock.Now()
	list, err := s.provider.Subscriptions(ctx, customerID)
	if err != nil {
		return Projection{}, err
	}
	access, err := Evaluate(s.bindings, Observation{
		Namespace: s.bindings.namespace, CustomerID: customerID, ObservedAt: observedAt, Subscriptions: list,
	})
	if err != nil {
		return Projection{}, err
	}
	if access.Reason == ReasonUnknownPrice {
		if err := s.checkUnknownPrice(ctx, find(list.Items, access.SubscriptionID)); err != nil {
			return Projection{}, err
		}
	}
	return Projection{
		Access: access, NextSync: nextSync(subject, access, find(list.Items, access.SubscriptionID)),
		Subscriptions: slices.DeleteFunc(slices.Clone(list.Items), func(item Subscription) bool {
			return !ValidProviderID(item.ID) || item.CustomerID != customerID || item.Mode != s.bindings.namespace.Mode
		}),
	}, nil
}

func find(subscriptions []Subscription, id string) Subscription {
	for _, subscription := range subscriptions {
		if subscription.ID == id {
			return subscription
		}
	}
	return Subscription{}
}

// checkUnknownPrice fails if the price was sold before. Then this process has the wrong
// configuration, for example an older one during a deployment, and must not take a
// subscriber's access away.
func (s *Service) checkUnknownPrice(ctx context.Context, subscription Subscription) error {
	sold, err := s.store.OfferBindings(ctx)
	if err != nil {
		return err
	}
	for _, item := range subscription.Items {
		if slices.ContainsFunc(sold, func(b OfferBinding) bool { return b.PriceID == s.unbound(item) }) {
			return fmt.Errorf("%w: a price that was sold before is not bound", ErrSetupMismatch)
		}
	}
	return nil
}

// unbound returns the item's price that the configuration does not know.
func (s *Service) unbound(item SubscriptionItem) string {
	if _, ok := s.bindings.OfferForPrice(item.PriceID); ok {
		return item.Paid.PriceID
	}
	return item.PriceID
}

// nextSync returns when to look at the subject again. A subject without a current
// subscription needs a new checkout first, which makes it due.
func nextSync(subject SubjectRef, access Access, subscription Subscription) time.Time {
	now := access.ObservedAt
	next := now.Add(syncEvery - upTo(syncEvery/4, subject))
	switch access.Reason {
	case ReasonNoSubscription, ReasonEnded:
		return time.Time{}
	case ReasonActive:
		// The grace is for the time of the charge, so look as soon as the renewal can be there.
		return earliest(next, access.PaidThrough.Add(renewalDelay))
	case ReasonRenewalPending:
		return now.Add(min(max(now.Sub(access.PaidThrough), renewalDelay), renewalCheck))
	case ReasonPeriodElapsed, ReasonPaymentUnconfirmed:
		// The provider is late. Wait for as long as it has been late already.
		item := subscription.Items[0]
		since := item.PeriodStart
		for _, end := range []time.Time{item.PeriodEnd, subscription.CancelAt} {
			if !end.After(now) {
				since = latest(since, end)
			}
		}
		return earliest(next, now.Add(max(now.Sub(since), renewalDelay)))
	}
	return next
}
