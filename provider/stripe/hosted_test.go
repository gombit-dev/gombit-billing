package stripe_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

const operation = billing.OperationID("op_1")

func checkoutRequest() billing.CheckoutRequest {
	return billing.CheckoutRequest{
		Operation: operation, CustomerID: "cus_1", PriceID: "price_1",
		SuccessURL: "https://app.example/done", CancelURL: "https://app.example/plans",
	}
}

func customerObject(t testing.TB, id string, operation billing.OperationID) object {
	return official(t, "customer").with(object{"id": id, "metadata": object{"gombit_billing_operation": operation}})
}

func sessionObject(t testing.TB, id string, operation billing.OperationID) object {
	return official(t, "checkout_session").with(object{
		"id": id, "customer": "cus_1", "mode": "subscription", "expires_at": 1798804800,
		"metadata": object{"gombit_billing_operation": operation},
	})
}

func TestRequests_ArePinnedAndMinimal(t *testing.T) {
	a, p := newAPI(t)
	a.on("POST /v1/customers", 200, customerObject(t, "cus_1", operation))
	a.on("GET /v1/checkout/sessions/cs_1", 200, sessionObject(t, "cs_1", operation))
	if _, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Checkout(ctx, "cs_1"); err != nil {
		t.Fatal(err)
	}
	for i, wantKey := range []string{string(operation), ""} {
		header := a.requests[i].Header
		for name, want := range map[string]string{
			"Authorization": "Bearer " + secretKey, "Stripe-Version": "2026-12-16.endive",
			"Stripe-Account": "", "Stripe-Context": "", "X-Stripe-Client-Telemetry": "", "Idempotency-Key": wantKey,
		} {
			if got := header.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", a.requests[i].Path, name, got, want)
			}
		}
	}
	if want := (url.Values{"metadata[gombit_billing_operation]": {"op_1"}}); !reflect.DeepEqual(a.requests[0].Form, want) {
		t.Errorf("customer parameters = %v, want %v", a.requests[0].Form, want)
	}
}

// These parameters decide what a customer can be charged, so all of them are listed.
func TestCreateCheckout_SendsOnlyKnownParameters(t *testing.T) {
	a, p := newAPI(t)
	a.on("POST /v1/checkout/sessions", 200, sessionObject(t, "cs_1", operation))
	got, err := p.CreateCheckout(ctx, checkoutRequest())
	if err != nil {
		t.Fatal(err)
	}
	want := billing.Checkout{
		ID: "cs_1", Operation: operation, CustomerID: "cus_1", Status: billing.CheckoutOpen,
		URL: got.URL, ExpiresAt: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC),
	}
	if got != want || !strings.HasPrefix(got.URL, "https://checkout.stripe.com/") {
		t.Errorf("CreateCheckout = %+v", got)
	}
	form := url.Values{
		"mode": {"subscription"}, "customer": {"cus_1"},
		"line_items[0][price]": {"price_1"}, "line_items[0][quantity]": {"1"},
		"allowed_payment_method_types[0]": {"card"}, "payment_method_collection": {"always"},
		"wallet_options[link][display]": {"never"}, "adaptive_pricing[enabled]": {"false"},
		"allow_promotion_codes": {"false"},
		"success_url":           {"https://app.example/done"}, "cancel_url": {"https://app.example/plans"},
		"metadata[gombit_billing_operation]":                    {"op_1"},
		"subscription_data[metadata][gombit_billing_operation]": {"op_1"},
	}
	if sent := a.last(); !reflect.DeepEqual(sent.Form, form) {
		t.Errorf("parameters = %v\nwant %v", sent.Form, form)
	}
}

func TestCreatePortal(t *testing.T) {
	a, p := newAPI(t)
	a.on("POST /v1/billing_portal/sessions", 200, official(t, "portal_session").with(object{
		"customer": "cus_1", "livemode": false, "url": "https://billing.stripe.com/p/session/test_1",
	}))
	request := billing.PortalRequest{CustomerID: "cus_1", ReturnURL: "https://app.example/billing"}
	portal, err := p.CreatePortal(ctx, request)
	if err != nil || portal.URL != "https://billing.stripe.com/p/session/test_1" {
		t.Errorf("CreatePortal = %+v, %v", portal, err)
	}
	form := url.Values{"customer": {"cus_1"}, "configuration": {"bpc_1"}, "return_url": {"https://app.example/billing"}}
	if sent := a.last(); !reflect.DeepEqual(sent.Form, form) {
		t.Errorf("parameters = %v, want %v", sent.Form, form)
	}

	a.on("POST /v1/billing_portal/sessions", 200, official(t, "portal_session").with(object{
		"customer": "cus_2", "livemode": false, "url": "https://billing.stripe.com/p/session/test_2"}))
	if portal, err := p.CreatePortal(ctx, request); err == nil || portal != (billing.Portal{}) {
		t.Errorf("another customer's Portal was returned: %+v, %v", portal, err)
	}
	a.on("POST /v1/billing_portal/sessions", 400, failure("invalid_request_error", "resource_missing"))
	_, err = p.CreatePortal(ctx, request)
	wantKind(t, err, billing.ProviderNotFound)
	a.on("POST /v1/billing_portal/sessions", 400, object{"error": object{
		"type": "invalid_request_error", "code": "resource_missing", "param": "configuration"}})
	_, err = p.CreatePortal(ctx, request)
	wantKind(t, err, billing.ProviderMisconfigured)
}

func TestHosted_RefusesBadRequestsWithoutSending(t *testing.T) {
	a, p := newAPI(t)
	change := func(f func(*billing.CheckoutRequest)) billing.CheckoutRequest {
		r := checkoutRequest()
		f(&r)
		return r
	}
	calls := map[string]func() error{
		"customer without operation": func() error { _, err := p.CreateCustomer(ctx, billing.CustomerRequest{}); return err },
		"find a malformed operation": func() error { _, err := p.FindCustomers(ctx, "x' OR metadata['a']:'b"); return err },
		"portal without customer": func() error {
			_, err := p.CreatePortal(ctx, billing.PortalRequest{ReturnURL: "https://app.example"})
			return err
		},
		"portal with an open redirect": func() error {
			_, err := p.CreatePortal(ctx, billing.PortalRequest{CustomerID: "cus_1", ReturnURL: "//evil.example"})
			return err
		},
		"session ID with a path":            func() error { _, err := p.Checkout(ctx, "../customers"); return err },
		"no session ID":                     func() error { _, err := p.Checkout(ctx, ""); return err },
		"subscriptions of nobody":           func() error { _, err := p.Subscriptions(ctx, ""); return err },
		"sessions of nobody":                func() error { _, err := p.FindCheckouts(ctx, "", operation); return err },
		"sessions of a malformed operation": func() error { _, err := p.FindCheckouts(ctx, "cus_1", ""); return err },
	}
	for name, request := range map[string]billing.CheckoutRequest{
		"operation":   change(func(r *billing.CheckoutRequest) { r.Operation = "" }),
		"customer":    change(func(r *billing.CheckoutRequest) { r.CustomerID = "" }),
		"price":       change(func(r *billing.CheckoutRequest) { r.PriceID = "" }),
		"success URL": change(func(r *billing.CheckoutRequest) { r.SuccessURL = "http://evil.example" }),
		"cancel URL":  change(func(r *billing.CheckoutRequest) { r.CancelURL = "" }),
	} {
		calls["checkout: "+name] = func() error { _, err := p.CreateCheckout(ctx, request); return err }
	}
	for name, call := range calls {
		if err := call(); err == nil {
			t.Errorf("%s: no error", name)
		} else {
			wantKind(t, err, billing.ProviderRejected)
		}
	}
	if len(a.requests) != 0 {
		t.Errorf("sent %+v", a.requests)
	}
}

// What a failure means depends on whether the call could have created something.
func TestErrors_AreClassified(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        any
		write, read billing.ProviderErrorKind
	}{
		{"connection lost", 0, errors.New("private detail"), billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"500", 500, failure("api_error", ""), billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"503 from a proxy", 503, "<html>private</html>", billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"truncated answer", 200, `{"id": "cu`, billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"empty answer", 200, `{}`, billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"redirect", 302, `{}`, billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"key still in use", 409, failure("invalid_request_error", "idempotency_key_in_use"), billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"key used with other parameters", 400, failure("idempotency_error", ""), billing.ProviderAmbiguous, billing.ProviderRejected},
		{"dependency failed", 424, failure("api_error", ""), billing.ProviderAmbiguous, billing.ProviderUnavailable},
		{"rate limit", 429, failure("invalid_request_error", "rate_limit"), billing.ProviderRateLimited, billing.ProviderRateLimited},
		{"lock timeout", 429, failure("invalid_request_error", "lock_timeout"), billing.ProviderRateLimited, billing.ProviderRateLimited},
		{"bad parameter", 400, failure("invalid_request_error", "parameter_invalid_empty"), billing.ProviderRejected, billing.ProviderRejected},
		{"price is gone", 400, failure("invalid_request_error", "resource_missing"), billing.ProviderRejected, billing.ProviderNotFound},
		{"not found", 404, failure("invalid_request_error", "resource_missing"), billing.ProviderRejected, billing.ProviderNotFound},
		{"wrong key", 401, failure("invalid_request_error", ""), billing.ProviderMisconfigured, billing.ProviderMisconfigured},
		{"missing permission", 403, failure("invalid_request_error", ""), billing.ProviderMisconfigured, billing.ProviderMisconfigured},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			a, p := newAPI(t)
			for _, route := range []string{
				"POST /v1/customers", "POST /v1/checkout/sessions", "GET /v1/checkout/sessions/cs_1",
			} {
				a.on(route, test.status, test.body)
			}
			_, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
			wantKind(t, err, test.write)
			_, err = p.CreateCheckout(ctx, checkoutRequest())
			wantKind(t, err, test.write)
			_, err = p.Checkout(ctx, "cs_1")
			wantKind(t, err, test.read)
			if len(a.requests) != 3 {
				t.Errorf("%d requests for 3 calls: the SDK must not retry by itself", len(a.requests))
			}
		})
	}
}

func TestErrors_KeepTheCodeOnly(t *testing.T) {
	a, p := newAPI(t)
	a.on("GET /v1/checkout/sessions/cs_1", 400, failure("invalid_request_error", "parameter_missing"))
	_, err := p.Checkout(ctx, "cs_1")
	got := &billing.ProviderError{Kind: billing.ProviderRejected, Call: "Checkout", Code: "parameter_missing"}
	if wantKind(t, err, billing.ProviderRejected); !reflect.DeepEqual(err, error(got)) {
		t.Errorf("error = %+v, want %+v", err, got)
	}
	a.on("GET /v1/checkout/sessions/cs_1", 400, failure("invalid_request_error", "private jenny@example.com"))
	_, err = p.Checkout(ctx, "cs_1")
	wantKind(t, err, billing.ProviderRejected)
}

func TestCanceledContext_SendsNothing(t *testing.T) {
	a, p := newAPI(t)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := p.CreateCustomer(canceled, billing.CustomerRequest{Operation: operation})
	wantKind(t, err, billing.ProviderUnavailable) // not ambiguous, because nothing was sent
	if len(a.requests) != 0 {
		t.Errorf("sent %+v", a.requests)
	}
}

// An answer that does not match the request proves nothing about what was created.
func TestCreate_RefusesAnAnswerForSomethingElse(t *testing.T) {
	sessions := map[string]object{
		"no ID":           {"id": ""},
		"other operation": {"metadata": object{"gombit_billing_operation": "op_2"}},
		"no operation":    {"metadata": object{}},
		"other customer":  {"customer": "cus_2"},
		"no customer":     {"customer": nil},
		"unknown status":  {"status": "pending"},
		"no URL":          {"url": nil},
		"insecure URL":    {"url": "http://checkout.stripe.com/pay"},
		"other mode":      {"mode": "payment"},
	}
	for name, fields := range sessions {
		a, p := newAPI(t)
		a.on("POST /v1/checkout/sessions", 200, sessionObject(t, "cs_1", operation).with(fields))
		got, err := p.CreateCheckout(ctx, checkoutRequest())
		if err == nil || got != (billing.Checkout{}) {
			t.Errorf("checkout with %s: %+v, %v", name, got, err)
			continue
		}
		wantKind(t, err, billing.ProviderAmbiguous)
	}
	a, p := newAPI(t)
	a.on("POST /v1/checkout/sessions", 200, sessionObject(t, "cs_1", operation).with(object{"livemode": true}))
	_, err := p.CreateCheckout(ctx, checkoutRequest())
	wantKind(t, err, billing.ProviderAmbiguous) // it exists, so something was written
	a.on("POST /v1/customers", 200, customerObject(t, "cus_1", "op_2"))
	_, err = p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	wantKind(t, err, billing.ProviderAmbiguous)
	a.on("POST /v1/customers", 200, customerObject(t, "cus_1", operation).with(object{"livemode": true}))
	_, err = p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	wantKind(t, err, billing.ProviderAmbiguous)
}

func TestCheckout_States(t *testing.T) {
	a, p := newAPI(t)
	for _, test := range []struct {
		fields object
		want   billing.Checkout
	}{
		{object{"status": "complete", "subscription": "sub_1", "url": nil},
			billing.Checkout{Status: billing.CheckoutComplete, SubscriptionID: "sub_1"}},
		{object{"status": "expired", "url": nil}, billing.Checkout{Status: billing.CheckoutExpired}},
		// A link that no longer works is not handed out.
		{object{"status": "expired", "url": "https://checkout.stripe.com/x"}, billing.Checkout{Status: billing.CheckoutExpired}},
	} {
		a.on("GET /v1/checkout/sessions/cs_1", 200, sessionObject(t, "cs_1", operation).with(test.fields))
		got, err := p.Checkout(ctx, "cs_1")
		want := test.want
		want.ID, want.Operation, want.CustomerID = "cs_1", operation, "cus_1"
		want.ExpiresAt = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
		if err != nil || got != want {
			t.Errorf("Checkout = %+v, %v, want %+v", got, err, want)
		}
	}
	// A session of another integration on the same account has no operation.
	a.on("GET /v1/checkout/sessions/cs_1", 200, sessionObject(t, "cs_1", "").with(object{"metadata": object{}}))
	if got, err := p.Checkout(ctx, "cs_1"); err != nil || got.Operation != "" {
		t.Errorf("foreign session = %+v, %v", got, err)
	}
	a.on("GET /v1/checkout/sessions/cs_1", 200, sessionObject(t, "cs_2", operation))
	_, err := p.Checkout(ctx, "cs_1")
	wantKind(t, err, billing.ProviderUnavailable)
}

func TestFindCustomers(t *testing.T) {
	a, p := newAPI(t)
	a.handle("GET /v1/customers/search", func(r request) (int, any) {
		if r.Form.Get("page") == "" {
			return 200, search("page_2",
				customerObject(t, "cus_1", operation), customerObject(t, "cus_2", "op_12"),
				customerObject(t, "cus_3", operation).with(object{"deleted": true}))
		}
		return 200, search(nil, customerObject(t, "cus_4", operation))
	})
	got, err := p.FindCustomers(ctx, operation)
	want := []billing.Customer{{ID: "cus_1", Operation: operation}, {ID: "cus_4", Operation: operation}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("FindCustomers = %+v, %v, want %+v", got, err, want)
	}
	if query := a.requests[0].Form.Get("query"); query != `metadata['gombit_billing_operation']:'op_1'` {
		t.Errorf("query = %s", query)
	}

	a.handle("GET /v1/customers/search", func(r request) (int, any) {
		if r.Form.Get("page") == "" {
			return 200, search("page_2", customerObject(t, "cus_1", operation))
		}
		return 500, failure("api_error", "")
	})
	got, err = p.FindCustomers(ctx, operation)
	if wantKind(t, err, billing.ProviderUnavailable); got != nil {
		t.Errorf("a partial result was returned: %+v", got)
	}
	a.on("GET /v1/customers/search", 500, failure("api_error", ""))
	_, err = p.FindCustomers(ctx, operation)
	wantKind(t, err, billing.ProviderUnavailable)
}

func TestFindCheckouts(t *testing.T) {
	a, p := newAPI(t)
	a.handle("GET /v1/checkout/sessions", func(r request) (int, any) {
		if r.Form.Get("starting_after") == "" {
			return 200, list(true, sessionObject(t, "cs_3", "op_2"), sessionObject(t, "cs_2", operation).with(object{"status": "expired"}))
		}
		return 200, list(false, sessionObject(t, "cs_1", operation))
	})
	got, err := p.FindCheckouts(ctx, "cus_1", operation)
	if err != nil || len(got) != 2 || got[0].ID != "cs_2" || got[1].ID != "cs_1" {
		t.Errorf("FindCheckouts = %+v, %v", got, err)
	}
	if form := a.requests[0].Form; form.Get("customer") != "cus_1" || form.Get("limit") != "100" || form.Has("status") {
		t.Errorf("parameters = %v, want every session of the customer", form)
	}
	if form := a.last().Form; form.Get("starting_after") != "cs_2" {
		t.Errorf("second page = %v", form)
	}

}

// A lookup that misses something makes its caller create it a second time.
func TestFind_IncompleteAnswersAreErrors(t *testing.T) {
	calls := map[string]struct {
		route  string
		answer func(more bool, items ...object) object
		item   object
		find   func(*stripe.Provider) (int, error)
	}{
		"FindCustomers": {
			"GET /v1/customers/search",
			func(more bool, items ...object) object {
				if more {
					return search("next", items...)
				}
				return search(nil, items...)
			},
			customerObject(t, "cus_1", operation),
			func(p *stripe.Provider) (int, error) {
				got, err := p.FindCustomers(ctx, operation)
				return len(got), err
			},
		},
		"FindCheckouts": {
			"GET /v1/checkout/sessions", list, sessionObject(t, "cs_1", operation),
			func(p *stripe.Provider) (int, error) {
				got, err := p.FindCheckouts(ctx, "cus_1", operation)
				return len(got), err
			},
		},
		"Subscriptions": {
			"GET /v1/subscriptions", list, object{"id": "sub_1", "object": "subscription"},
			func(p *stripe.Provider) (int, error) {
				got, err := p.Subscriptions(ctx, "cus_1")
				return len(got.Items), err
			},
		},
	}
	for name, call := range calls {
		for answer, body := range map[string]any{
			"endless":             call.answer(true, call.item),
			"endless and empty":   call.answer(true),
			"not a list":          object{},
			"list without data":   object{"object": "list", "has_more": false},
			"list with null data": object{"object": "list", "data": nil},
		} {
			t.Run(name+"/"+answer, func(t *testing.T) {
				a, p := newAPI(t)
				a.on(call.route, 200, body)
				got, err := call.find(p)
				if wantKind(t, err, billing.ProviderUnavailable); got != 0 {
					t.Errorf("%d results came with the error", got)
				}
				if len(a.requests) > 20 {
					t.Errorf("%d requests were sent", len(a.requests))
				}
			})
		}
		t.Run(name+"/empty", func(t *testing.T) {
			a, p := newAPI(t)
			a.on(call.route, 200, call.answer(false))
			if got, err := call.find(p); got != 0 || err != nil {
				t.Errorf("= %d, %v, want nothing", got, err)
			}
		})
	}
}

// idempotent imitates the documented behaviour of Stripe's v1 idempotency keys.
func idempotent(execute func(request) (int, any)) func(request) (int, any) {
	type stored struct {
		form   url.Values
		status int
		body   any
	}
	seen := map[string]stored{}
	return func(r request) (int, any) {
		key := r.Header.Get("Idempotency-Key")
		known, ok := seen[key]
		if !ok {
			known = stored{form: r.Form}
			known.status, known.body = execute(r)
			seen[key] = known
		}
		if !reflect.DeepEqual(known.form, r.Form) {
			return 400, failure("idempotency_error", "")
		}
		return known.status, known.body
	}
}

func TestCreateCheckout_AmbiguousOutcomes(t *testing.T) {
	t.Run("lost response is replayed", func(t *testing.T) {
		a, p := newAPI(t)
		created, lost := 0, true
		server := idempotent(func(request) (int, any) { created++; return 200, sessionObject(t, "cs_1", operation) })
		a.handle("POST /v1/checkout/sessions", func(r request) (int, any) {
			status, body := server(r)
			if lost {
				lost = false
				return 0, errors.New("connection reset")
			}
			return status, body
		})
		_, err := p.CreateCheckout(ctx, checkoutRequest())
		wantKind(t, err, billing.ProviderAmbiguous)
		got, err := p.CreateCheckout(ctx, checkoutRequest())
		if err != nil || got.ID != "cs_1" || created != 1 {
			t.Errorf("retry = %+v, %v, created %d sessions, want 1", got, err, created)
		}
	})

	t.Run("stored 500 is found by lookup", func(t *testing.T) {
		a, p := newAPI(t)
		created := 0
		a.handle("POST /v1/checkout/sessions", idempotent(func(request) (int, any) {
			created++ // it was created, and then something broke
			return 500, failure("api_error", "")
		}))
		a.on("GET /v1/checkout/sessions", 200, list(false, sessionObject(t, "cs_1", operation)))
		for range 3 {
			_, err := p.CreateCheckout(ctx, checkoutRequest())
			wantKind(t, err, billing.ProviderAmbiguous)
		}
		found, err := p.FindCheckouts(ctx, "cus_1", operation)
		if err != nil || len(found) != 1 || found[0].ID != "cs_1" || created != 1 {
			t.Errorf("FindCheckouts = %+v, %v, created %d sessions, want 1", found, err, created)
		}
	})

	// A deployment can change a URL between two attempts. The first one may still
	// have created a session, so the operation must not be given up.
	t.Run("changed parameters stay ambiguous", func(t *testing.T) {
		a, p := newAPI(t)
		a.handle("POST /v1/checkout/sessions", idempotent(func(request) (int, any) { return 200, sessionObject(t, "cs_1", operation) }))
		if _, err := p.CreateCheckout(ctx, checkoutRequest()); err != nil {
			t.Fatal(err)
		}
		changed := checkoutRequest()
		changed.SuccessURL = "https://app.example/welcome"
		_, err := p.CreateCheckout(ctx, changed)
		wantKind(t, err, billing.ProviderAmbiguous)
	})
}
