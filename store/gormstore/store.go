// Package gormstore keeps billing state in SQLite, PostgreSQL or MySQL through GORM.
//
// The application owns the connection, the driver and the migrations: give Models
// to its migration tool. The store never creates or changes a table.
//
// docs/adr/002-sql-store.md explains the rules that keep concurrent workers safe.
package gormstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/gombit-dev/gombit-billing/billing"
)

// Store is a billing.Store for one namespace. It is safe for concurrent use.
type Store struct {
	db        *gorm.DB
	bound     billing.Namespace
	namespace ASCII
	clock     billing.Clock
}

var _ billing.Store = (*Store)(nil)

// New returns a Store on db. It refuses a db that is inside a transaction, since a
// claim has to be visible to other workers as soon as it is made.
func New(db *gorm.DB, namespace billing.Namespace, clock billing.Clock) (*Store, error) {
	if err := namespace.Validate(); err != nil {
		return nil, err
	}
	if db == nil || clock == nil {
		return nil, fmt.Errorf("%w: a database and a clock are required", billing.ErrInvalidRequest)
	}
	if _, ok := db.Statement.ConnPool.(gorm.TxCommitter); ok {
		return nil, fmt.Errorf("%w: the database handle is inside a transaction", billing.ErrInvalidRequest)
	}
	return &Store{
		db: db.Session(&gorm.Session{NewDB: true}), bound: namespace, namespace: ASCII(namespace.String()), clock: clock,
	}, nil
}

// Namespace implements billing.Store.
func (s *Store) Namespace() billing.Namespace { return s.bound }

var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	codePattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)
)

func validName(s string, length int) bool { return len(s) <= length && namePattern.MatchString(s) }

// validCode accepts an empty code, and refuses text such as a provider message.
func validCode(s string, length int) bool {
	return s == "" || len(s) <= length && codePattern.MatchString(s)
}

func actorOrSystem(actor string) (ASCII, error) {
	if actor == "" {
		return "system", nil
	}
	return ASCII(actor), billing.ValidateActor(actor)
}

func validOptionalID(id string) bool { return id == "" || billing.ValidProviderID(id) }

func invalid(what string) error { return fmt.Errorf("%w: %s", billing.ErrInvalidRequest, what) }

// newID returns 128 random bits as text.
func newID() ASCII { return ASCII(strings.ToLower(rand.Text())) }

// databaseError hides the driver's message, which can repeat values of a row.
type databaseError struct {
	call  string
	cause error
}

func (e *databaseError) Error() string {
	return billing.ErrUnavailable.Error() + ": database error in " + e.call
}

func (e *databaseError) Unwrap() []error { return []error{billing.ErrUnavailable, e.cause} }

// classify returns the store's own errors as they are. Anything else came from the
// database and means that the answer is not known.
func classify(call string, err error) error {
	if err == nil {
		return nil
	}
	for _, own := range []error{
		billing.ErrInvalidRequest, billing.ErrConflict, billing.ErrCheckoutOpen, billing.ErrNotFound,
		billing.ErrLeaseHeld, billing.ErrLeaseLost, billing.ErrUnavailable,
	} {
		if errors.Is(err, own) {
			return err
		}
	}
	return &databaseError{call: call, cause: err}
}

// find reads one row by a unique key. A missing row is not an error.
func find[T any](db *gorm.DB, query string, args ...any) (row T, found bool, err error) {
	result := db.Where(query, args...).Limit(1).Find(&row)
	return row, result.RowsAffected > 0, result.Error
}

// insert adds a row unless a unique key is taken. Read the row back to see whether
// it is there: the number of affected rows means different things on MySQL.
func insert(db *gorm.DB, row any) error {
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(row).Error
}

// claim takes the lease of a row that was just read. It fails if anything about the
// lease changed since then, so the rest of what was read still holds.
func (s *Store) claim(
	db *gorm.DB, model any, id ASCII, read LeaseColumns, owner string, ttl time.Duration, set map[string]any,
) (billing.Lease, error) {
	now := s.clock.Now()
	if read.LeaseUntil > micros(now) {
		return billing.Lease{}, billing.ErrLeaseHeld
	}
	claimed := LeaseColumns{LeaseOwner: ASCII(owner), LeaseEpoch: read.LeaseEpoch + 1, LeaseUntil: micros(now.Add(ttl))}
	if set == nil {
		set = map[string]any{}
	}
	set["lease_owner"], set["lease_epoch"], set["lease_until"] = claimed.LeaseOwner, claimed.LeaseEpoch, claimed.LeaseUntil
	result := db.Model(model).
		Where("id = ? AND lease_epoch = ? AND lease_until = ?", id, read.LeaseEpoch, read.LeaseUntil).Updates(set)
	if result.Error != nil {
		return billing.Lease{}, result.Error
	}
	if result.RowsAffected != 1 {
		return billing.Lease{}, billing.ErrLeaseHeld
	}
	return billing.Lease{
		Owner: owner, Epoch: claimed.LeaseEpoch, ClaimedAt: micros(now).Time(), Until: claimed.LeaseUntil.Time(),
	}, nil
}

// finish ends a lease and writes set to its row, if the lease is still valid. It
// always changes lease_until, because MySQL does not count rows that stay the same.
func (s *Store) finish(db *gorm.DB, model any, id ASCII, lease billing.Lease, set map[string]any) error {
	if set == nil {
		set = map[string]any{}
	}
	set["lease_until"] = Micros(0)
	result := db.Model(model).
		Where("id = ? AND namespace = ? AND lease_owner = ? AND lease_epoch = ? AND lease_until > ?",
			id, s.namespace, lease.Owner, lease.Epoch, micros(s.clock.Now())).Updates(set)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return billing.ErrLeaseLost
	}
	return nil
}

// stillValid is checked last in a transaction, which may have waited for a lock.
func (s *Store) stillValid(lease billing.Lease) error {
	if !s.clock.Now().Before(lease.Until) {
		return billing.ErrLeaseLost
	}
	return nil
}

func checkLease(owner string, ttl time.Duration) error {
	if !validName(owner, 64) {
		return invalid("the lease owner must be 1 to 64 letters, digits or . _ : -")
	}
	if ttl < billing.MinLease || ttl > billing.MaxLease {
		return invalid(fmt.Sprintf("a lease must last between %v and %v", billing.MinLease, billing.MaxLease))
	}
	return nil
}

func (s *Store) tx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return s.db.WithContext(ctx).Transaction(fn)
}
