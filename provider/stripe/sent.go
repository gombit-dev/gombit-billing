package stripe

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// notSentError is a request that certainly did not reach Stripe.
type notSentError struct{ cause error }

func (e *notSentError) Error() string { return e.cause.Error() }
func (e *notSentError) Unwrap() error { return e.cause }

// sendCheck finds out which failed requests were never sent. A failed connection alone does
// not prove it: http.Transport repeats a request that has an idempotency key by itself if
// an old connection breaks, and Stripe may have read the first one.
type sendCheck struct{ next http.RoundTripper }

// RoundTrip implements http.RoundTripper.
func (s sendCheck) RoundTrip(r *http.Request) (*http.Response, error) {
	var wrote atomic.Bool
	response, err := s.next.RoundTrip(r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { wrote.Store(true) },
		WroteHeaders:     func() { wrote.Store(true) },
	})))
	var failure *net.OpError
	if err != nil && !wrote.Load() && errors.As(err, &failure) && (failure.Op == "dial" || failure.Op == "proxyconnect") {
		return response, &notSentError{cause: err}
	}
	return response, err
}
