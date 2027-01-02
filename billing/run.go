package billing

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

const (
	// pollInterval is how long an event or a due subject waits at most.
	pollInterval = 5 * time.Second
	// limitedInterval gives the provider a rest after it refused a request.
	limitedInterval = time.Minute
	// batch keeps one kind of work from blocking the others.
	batch = 20
)

// Run does all background work until ctx ends: ProcessEvents, ReconcileDue and
// RecoverOperations. Any number of processes may run it at once. Everything it has to
// do is in the database, so nothing is lost if it stops at any point.
//
// After ctx ends it only stores the result of what it was doing, which takes a few
// seconds at most. Wait for it to return before closing the database.
//
// report gets the failures, which Run tries again by itself where that makes sense. An
// error that stays the same is reported once. If report is nil, they are logged with slog.
func (s *Service) Run(ctx context.Context, report func(error)) {
	if report == nil {
		report = func(err error) { slog.ErrorContext(ctx, "billing: background work failed", "error", err) }
	}
	last := ""
	for ctx.Err() == nil {
		more, err := s.round(ctx)
		message := ""
		if err != nil {
			message = err.Error()
		}
		if message != "" && message != last && ctx.Err() == nil {
			report(err)
		}
		last = message
		wait := pollInterval
		switch {
		case errors.Is(err, errRateLimited):
			wait = limitedInterval
		case more && err == nil: // otherwise the same work can be due again at once
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

// round does a batch of each kind of work, and reports whether there may be more.
func (s *Service) round(ctx context.Context) (more bool, err error) {
	var failures []error
	events := func(ctx context.Context, limit int) (int, bool, error) {
		worked, err := s.ProcessEvents(ctx, limit)
		return worked, worked == limit, err
	}
	for _, work := range []func(context.Context, int) (int, bool, error){events, s.reconcileDue, s.recoverOperations} {
		_, left, err := work(ctx, batch)
		more = more || left
		failures = append(failures, err)
		if errors.Is(err, errRateLimited) {
			break
		}
	}
	return more, errors.Join(failures...)
}
