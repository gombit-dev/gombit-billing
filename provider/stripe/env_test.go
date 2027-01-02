package stripe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

// A made-up key. It has the form of a test key and belongs to nobody.
const secretKey = "sk_test_" + "abcdefghijklmnop"

var (
	ctx       = context.Background()
	namespace = billing.Namespace{Provider: "stripe", Account: "acct_1", Mode: billing.ModeTest, App: "projects"}
)

func config(transport http.RoundTripper) stripe.Config {
	return stripe.Config{
		Namespace: namespace, SecretKey: secretKey, PortalConfigurationID: "bpc_1", Transport: transport,
	}
}

// request is what was sent to Stripe.
type request struct {
	Method, Path string
	Form         url.Values // the query of a GET, the body of a POST
	Header       http.Header
}

// api is a scripted Stripe. Every route answers through a function.
type api struct {
	t        testing.TB
	mu       sync.Mutex
	routes   map[string]func(request) (int, any)
	requests []request
}

func newAPI(t testing.TB) (*api, *stripe.Provider) {
	t.Helper()
	a := &api{t: t, routes: map[string]func(request) (int, any){}}
	provider, err := stripe.New(config(a))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.on("GET /v1/invoices", 200, list(false, settled(t, charge(t, "price_1", periodStart, periodEnd))))
	return a, provider
}

// on answers a route such as "GET /v1/account". The body is an object, a string to
// send as it is, or an error to fail the connection with.
func (a *api) on(route string, status int, body any) {
	a.handle(route, func(request) (int, any) { return status, body })
}

func (a *api) handle(route string, answer func(request) (int, any)) { a.routes[route] = answer }

func (a *api) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "api.stripe.com" {
		a.t.Errorf("request to %s://%s", r.URL.Scheme, r.URL.Host)
	}
	got := request{Method: r.Method, Path: r.URL.Path, Form: r.URL.Query(), Header: r.Header}
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			if got.Form, err = url.ParseQuery(string(body)); err != nil {
				return nil, err
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = append(a.requests, got)
	answer, ok := a.routes[r.Method+" "+r.URL.Path]
	if !ok {
		a.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		return nil, errors.New("unexpected request")
	}
	status, body := answer(got)
	var content []byte
	switch body := body.(type) {
	case error:
		return nil, body
	case string:
		content = []byte(body)
	default:
		var err error
		if content, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	return &http.Response{
		StatusCode: status, Request: r, Body: io.NopCloser(bytes.NewReader(content)),
		Header: http.Header{"Content-Type": {"application/json"}, "Stripe-Should-Retry": {"true"}},
	}, nil
}

func (a *api) last() request {
	a.t.Helper()
	if len(a.requests) == 0 {
		a.t.Fatal("nothing was sent")
	}
	return a.requests[len(a.requests)-1]
}

// object is a JSON object. Keys given to with may be paths such as "a.b".
type object map[string]any

// official returns one of Stripe's own example objects, as served by stripe-mock
// v0.208.0 for the API version of the pinned SDK.
func official(t testing.TB, name string) object {
	t.Helper()
	content, err := os.ReadFile("testdata/" + name + ".json") //nolint:gosec // our own testdata
	if err != nil {
		t.Fatal(err)
	}
	var o object
	if err := json.Unmarshal(content, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

// with sets fields in place. Every parent has to exist.
func (o object) with(fields object) object {
	for path, value := range fields {
		parts := strings.Split(path, ".")
		target := map[string]any(o)
		for _, part := range parts[:len(parts)-1] {
			if nested, ok := target[part].(object); ok {
				target = nested
				continue
			}
			target = target[part].(map[string]any)
		}
		target[parts[len(parts)-1]] = value
	}
	return o
}

func list(hasMore bool, objects ...object) object {
	if objects == nil {
		objects = []object{}
	}
	return object{"object": "list", "data": objects, "has_more": hasMore, "url": "/v1/list"}
}

func search(nextPage any, objects ...object) object {
	if objects == nil {
		objects = []object{}
	}
	return object{"object": "search_result", "data": objects, "has_more": nextPage != nil, "next_page": nextPage, "url": "/v1/search"}
}

// failure is an error response that carries what must never be repeated.
func failure(kind, code string) object {
	return object{"error": object{
		"type": kind, "code": code, "param": "customer",
		"message": "private detail of jenny@example.com with " + secretKey,
	}}
}

func wantKind(t testing.TB, err error, want billing.ProviderErrorKind) {
	t.Helper()
	var got *billing.ProviderError
	if !errors.As(err, &got) {
		t.Fatalf("error = %v, want a ProviderError of kind %s", err, want)
	}
	if got.Kind != want {
		t.Fatalf("error = %v, want kind %s", err, want)
	}
	for _, private := range []string{"private", "jenny", secretKey} {
		if strings.Contains(err.Error(), private) {
			t.Errorf("the error repeats %q: %v", private, err)
		}
	}
}
