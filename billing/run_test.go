package billing_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

// workStore is the part of a Store that the background work uses. It has one subject,
// which is always due, and no events or operations.
type workStore struct {
	billing.Store
	polls    []time.Time // one per round
	due      int         // how many subjects are due
	eventErr error
	dueErr   error
	claimErr error
	taken    bool // another process does every second subject
	claims   int
	applied  int
	listed   int // how often the operations were asked for
	released []billing.SubjectResult
	expired  bool             // a result came with a context that had ended
	round    func(*workStore) // changes the store at the start of a round
}

func (s *workStore) ClaimEvent(context.Context, string, time.Duration) (billing.EventLease, error) {
	s.polls = append(s.polls, time.Now())
	if s.round != nil {
		s.round(s)
	}
	if s.eventErr != nil {
		return billing.EventLease{}, s.eventErr
	}
	return billing.EventLease{}, billing.ErrNotFound
}

func (s *workStore) DueSubjects(context.Context, int) ([]billing.SubjectRef, error) {
	return slices.Repeat([]billing.SubjectRef{{Kind: "user", ID: "42"}}, s.due), s.dueErr
}

func (s *workStore) Customer(context.Context, billing.SubjectRef) (string, error) {
	return "cus_1", nil
}

func (s *workStore) ClaimSubject(context.Context, billing.SubjectRef, string, time.Duration) (billing.SubjectLease, error) {
	if s.claims++; s.taken && s.claims%2 == 0 {
		return billing.SubjectLease{}, s.claimErr
	}
	return billing.SubjectLease{NextSync: time.Now()}, s.claimErr
}

func (s *workStore) Apply(context.Context, billing.SubjectLease, billing.Projection) error {
	s.applied++
	return nil
}

func (s *workStore) ReleaseSubject(ctx context.Context, _ billing.SubjectLease, result billing.SubjectResult) error {
	s.released = append(s.released, result)
	s.expired = s.expired || ctx.Err() != nil
	return nil
}

func (s *workStore) Activated(context.Context, string) (bool, error) { return true, nil }

func (s *workStore) DueOperations(context.Context, int) ([]billing.OperationID, error) {
	s.listed++
	return nil, nil
}

// answers is a provider that fails, or else knows no subscriptions.
type answers struct {
	*billingtest.Provider
	subscriptions func(context.Context) error
}

func (a answers) Subscriptions(ctx context.Context, _ string) (billing.SubscriptionList, error) {
	return billing.SubscriptionList{Complete: true}, a.subscriptions(ctx)
}

func worker(t *testing.T, store billing.Store, subscriptions func(context.Context) error) *billing.Service {
	t.Helper()
	f := newFixture(t)
	f.config.Store = store
	f.config.Provider = answers{f.provider, subscriptions}
	return f.service(t)
}

// The time in these tests is synctest's, so nothing really waits.

func TestRun_Polls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{}
		began := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 21*time.Second)
		defer cancel()
		worker(t, store, nil).Run(ctx, func(err error) { t.Errorf("reported: %v", err) })
		if len(store.polls) != 5 || store.listed != 5 || !store.polls[0].Equal(began) || store.polls[4].Sub(began) != 20*time.Second {
			t.Errorf("polls = %v since %v, want one at once and then every 5 s", store.polls, began)
		}
		if took := time.Since(began); took != 21*time.Second {
			t.Errorf("Run returned after %v, want it to stop at once", took)
		}
		worker(t, store, nil).Run(ctx, nil)
		if len(store.polls) != 5 {
			t.Error("Run worked although its context had ended")
		}
	})
}

// A full batch means that there can be more, so there is no pause.
func TestRun_Backlog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 20}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		began, calls := time.Now(), 0
		worker(t, store, func(context.Context) error {
			if calls++; calls == 60 {
				store.due = 19
			}
			if calls == 61 {
				if waited := time.Since(began); waited != 0 {
					t.Errorf("waited %v although there was more to do", waited)
				}
			}
			if calls == 80 {
				if waited := time.Since(began); waited != 5*time.Second {
					t.Errorf("waited %v after the backlog was done, want 5 s", waited)
				}
				cancel()
			}
			return nil
		}).Run(ctx, func(err error) { t.Errorf("reported: %v", err) })
		if store.applied != 80 {
			t.Errorf("%d results were stored, want 80", store.applied)
		}
	})
}

// Two processes get through a backlog faster than one only if neither rests.
func TestRun_SharedBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 20, taken: true}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		began, calls := time.Now(), 0
		worker(t, store, func(context.Context) error {
			if calls++; calls == 30 {
				cancel()
			}
			return nil
		}).Run(ctx, func(err error) { t.Errorf("reported: %v", err) })
		if waited := time.Since(began); waited != 0 || store.claims != 59 {
			t.Errorf("waited %v, with %d claims for 30 calls", waited, store.claims)
		}
	})
}

// A store that keeps offering what is not due must not keep the processor busy.
func TestRun_DoesNotSpinOnWorkOfOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 20, claimErr: billing.ErrLeaseHeld}
		ctx, cancel := context.WithTimeout(t.Context(), 11*time.Second)
		defer cancel()
		store.round = func(s *workStore) {
			if len(s.polls) > 100 {
				cancel()
			}
		}
		worker(t, store, nil).Run(ctx, func(err error) { t.Errorf("reported: %v", err) })
		if len(store.polls) != 3 {
			t.Errorf("%d rounds in 11 s, want 3", len(store.polls))
		}
	})
}

// The database can be read but not written, so the same work is always due.
func TestRun_DoesNotSpinOnFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 20, claimErr: billing.ErrUnavailable}
		ctx, cancel := context.WithTimeout(t.Context(), 11*time.Second)
		defer cancel()
		rounds := 0
		store.round = func(*workStore) {
			if rounds++; rounds > 100 {
				cancel()
			}
		}
		worker(t, store, nil).Run(ctx, func(error) {})
		if rounds != 3 {
			t.Errorf("%d rounds in 11 s, want 3", rounds)
		}
	})
}

func TestRun_RateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 20}
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
		defer cancel()
		calls := 0
		worker(t, store, func(context.Context) error {
			calls++
			if calls == 1 {
				return &billing.ProviderError{Kind: billing.ProviderUnavailable} // the first of several failures
			}
			return &billing.ProviderError{Kind: billing.ProviderRateLimited}
		}).Run(ctx, func(error) {})
		if calls != 4 || store.listed != 0 || len(store.polls) != 3 || store.polls[1].Sub(store.polls[0]) != time.Minute {
			t.Errorf("%d calls, polls = %v, want a minute of rest after each refusal", calls, store.polls)
		}
	})
}

func TestRun_Reports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began, one := time.Now(), errors.New("one")
		store := &workStore{round: func(s *workStore) {
			s.eventErr, s.dueErr = one, nil
			switch elapsed := time.Since(began); {
			case elapsed < 10*time.Second:
				s.dueErr = errors.New("two")
			case elapsed == 20*time.Second:
				s.eventErr = nil
			}
		}}
		ctx, cancel := context.WithTimeout(t.Context(), 32*time.Second)
		defer cancel()
		var reports []string
		worker(t, store, nil).Run(ctx, func(err error) { reports = append(reports, err.Error()) })
		if want := []string{"one\ntwo", "one", "one"}; !slices.Equal(reports, want) {
			t.Errorf("reports = %q, want %q", reports, want)
		}
	})
}

func TestRun_LogsWithoutReport(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		worker(t, &workStore{eventErr: errors.New("one")}, nil).Run(ctx, nil)
	})
	if got := log.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "error=one") {
		t.Errorf("log = %q", got)
	}
}

// It is stopped while the provider does not answer.
func TestRun_StopsDuringACall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{due: 3}
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		service := worker(t, store, func(ctx context.Context) error {
			calls++
			<-ctx.Done()
			return &billing.ProviderError{Kind: billing.ProviderUnavailable}
		})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			service.Run(ctx, func(err error) { t.Errorf("reported: %v", err) })
		}()
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("%d calls", calls)
		}
		canceled := time.Now()
		cancel()
		<-stopped
		if time.Since(canceled) != 0 || calls != 1 {
			t.Errorf("stopped after %v and %d calls", time.Since(canceled), calls)
		}
		if len(store.released) != 1 || store.released[0] != (billing.SubjectResult{}) || store.expired {
			t.Errorf("released = %+v, expired = %t, want the claim ended without a failure", store.released, store.expired)
		}
	})
}

// A provider that never answers does not hold the lease for longer than it lasts.
func TestReconcile_CallsEndBeforeTheLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &workStore{}
		began := time.Now()
		err := worker(t, store, func(ctx context.Context) error {
			<-ctx.Done()
			return &billing.ProviderError{Kind: billing.ProviderUnavailable}
		}).Reconcile(t.Context(), billing.SubjectRef{Kind: "user", ID: "42"}, "")
		if took := time.Since(began); !errors.Is(err, billing.ErrUnavailable) || took != 100*time.Second {
			t.Errorf("Reconcile = %v after %v", err, took)
		}
		if len(store.released) != 1 || store.released[0].ErrorCode != "unavailable" || store.released[0].RetryAt.IsZero() {
			t.Errorf("released = %+v, want another attempt", store.released)
		}
	})
}
