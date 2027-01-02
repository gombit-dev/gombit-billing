package gormstore

import (
	"context"
	"errors"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
)

const (
	eventPending = ASCII(billing.EventPending)
	eventDone    = ASCII(billing.EventDone)
	eventDead    = ASCII(billing.EventDead)

	// claimCandidates is how many due events a worker tries before it gives up.
	claimCandidates = 16
)

func done(now Micros) map[string]any {
	return map[string]any{"state": eventDone, "due_at": Micros(0), "error_code": ASCII(""), "completed_at": now}
}

// ReceiveEvent implements billing.Store.
func (s *Store) ReceiveEvent(ctx context.Context, event billing.Event) (bool, error) {
	if !billing.ValidProviderID(event.ID) || event.Type == "" || !validCode(event.Type, 100) {
		return false, invalid("an event needs an ID and a type")
	}
	if !validOptionalID(event.CustomerID) || !validOptionalID(event.SubscriptionID) || !validOptionalID(event.CheckoutID) {
		return false, invalid("malformed provider ID")
	}
	now := micros(s.clock.Now())
	row := InboxEvent{
		ID: newID(), Namespace: s.namespace, EventID: ASCII(event.ID), Type: ASCII(event.Type),
		CustomerID: ASCII(event.CustomerID), SubscriptionID: ASCII(event.SubscriptionID), CheckoutID: ASCII(event.CheckoutID),
		State: eventPending, DueAt: now, ReceivedAt: now,
	}
	db := s.db.WithContext(ctx)
	if err := insert(db, &row); err != nil {
		return false, classify("ReceiveEvent", err)
	}
	stored, found, err := find[InboxEvent](db, "namespace = ? AND event_id = ?", s.namespace, row.EventID)
	if err == nil && !found {
		err = billing.ErrUnavailable
	}
	if err != nil {
		return false, classify("ReceiveEvent", err)
	}
	return stored.ID == row.ID, nil
}

func (e InboxEvent) event() billing.Event {
	return billing.Event{
		ID: string(e.EventID), Type: string(e.Type), CustomerID: string(e.CustomerID),
		SubscriptionID: string(e.SubscriptionID), CheckoutID: string(e.CheckoutID),
	}
}

// ClaimEvent implements billing.Store.
func (s *Store) ClaimEvent(ctx context.Context, owner string, ttl time.Duration) (billing.EventLease, error) {
	if err := checkLease(owner, ttl); err != nil {
		return billing.EventLease{}, err
	}
	db := s.db.WithContext(ctx)
	now := micros(s.clock.Now())
	var due []InboxEvent
	if err := db.Where("namespace = ? AND due_at > 0 AND due_at <= ? AND lease_until <= ?", s.namespace, now, now).
		Order("due_at, id").Limit(claimCandidates).Find(&due).Error; err != nil {
		return billing.EventLease{}, classify("ClaimEvent", err)
	}
	for _, row := range due {
		lease, err := s.claim(db, &InboxEvent{}, row.ID, row.LeaseColumns, owner, ttl, map[string]any{"attempts": row.Attempts + 1})
		if errors.Is(err, billing.ErrLeaseHeld) {
			continue // another worker was faster
		}
		if err != nil {
			return billing.EventLease{}, classify("ClaimEvent", err)
		}
		return billing.EventLease{
			Lease: lease, RowID: string(row.ID), Attempts: row.Attempts + 1,
			Event: row.event(),
		}, nil
	}
	return billing.EventLease{}, billing.ErrNotFound
}

// FinishEvent implements billing.Store.
func (s *Store) FinishEvent(ctx context.Context, lease billing.EventLease, result billing.EventResult) error {
	if result.Dead && !result.RetryAt.IsZero() {
		return invalid("an event is either dead or tried again")
	}
	if !validCode(result.ErrorCode, 64) {
		return invalid("the error code must be a short code")
	}
	now := micros(s.clock.Now())
	set := done(now)
	set["error_code"] = ASCII(result.ErrorCode)
	switch {
	case result.Dead:
		set["state"] = eventDead
	case !result.RetryAt.IsZero():
		set["state"], set["due_at"], set["completed_at"] = eventPending, micros(result.RetryAt), Micros(0)
	}
	return classify("FinishEvent", s.finish(s.db.WithContext(ctx), &InboxEvent{}, ASCII(lease.RowID), lease.Lease, set))
}
