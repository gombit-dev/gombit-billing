package stripe

import (
	"context"
	"errors"
	"net/http"

	"github.com/stripe/stripe-go/v87"
)

type pagesKey struct{}

// pageLimit fails a list that goes on forever. The SDK asks for the next page as long
// as Stripe promises one, and does not say so when a page of a search is empty.
type pageLimit struct{ next http.RoundTripper }

// RoundTrip implements http.RoundTripper.
func (l pageLimit) RoundTrip(r *http.Request) (*http.Response, error) {
	if pages, ok := r.Context().Value(pagesKey{}).(*int); ok {
		if *pages++; *pages > maxPages {
			return nil, errors.New("too many pages")
		}
	}
	return l.next.RoundTrip(r)
}

type pages[T any] interface {
	Data() []T
	Err() error
	All(ctx context.Context) stripe.Seq2[T, error]
}

// collect reads every page of a list or search. It returns everything or an error,
// because a caller that misses an object may create it again.
func collect[T any, L pages[T]](ctx context.Context, c call, first func(context.Context) L) ([]T, error) {
	ctx = context.WithValue(ctx, pagesKey{}, new(int))
	list := first(ctx)
	if list.Err() == nil && list.Data() == nil {
		return nil, c.unknown("unexpected_answer") // not a list
	}
	var items []T
	for item, err := range list.All(ctx) {
		if err != nil {
			return nil, c.failed(err)
		}
		items = append(items, item)
	}
	return items, nil
}
