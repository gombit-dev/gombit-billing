package stripe_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

const (
	// stripe-mock is Stripe's own test server. It checks every request against the
	// API description, and answers with fixed examples.
	mockEnv    = "BILLING_TEST_STRIPE_MOCK_URL"
	requireEnv = "BILLING_TEST_REQUIRE_ALL"
)

// mock sends requests to stripe-mock and records the status of each answer.
type mock struct {
	target   *url.URL
	statuses map[string]int
	bodies   map[string]string
}

func (m *mock) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = m.target.Scheme, m.target.Host, m.target.Host
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(res.Body)
	if err := errors.Join(err, res.Body.Close()); err != nil {
		return nil, err
	}
	route := r.Method + " " + r.URL.Path
	if m.statuses[route] == 0 || m.statuses[route] == http.StatusOK { // a route can be called with several parameters
		m.statuses[route], m.bodies[route] = res.StatusCode, string(body)
	}
	if r.URL.Query().Get("status") == "paid" {
		m.statuses["paid invoices"] = res.StatusCode
	}
	var example map[string]any
	if json.Unmarshal(body, &example) == nil {
		adapt(example)
		if body, err = json.Marshal(example); err != nil {
			return nil, err
		}
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// adapt changes the examples where the adapter would rightly stop before its last request.
func adapt(example map[string]any) {
	if example["livemode"] == true {
		example["livemode"] = false
	}
	if features, ok := example["features"].(map[string]any); ok { // customers can change their card
		features["payment_method_update"] = object{"enabled": true, "payment_method_configuration": "pmc_1"}
	}
	list, _ := example["data"].([]any)
	for _, entry := range list {
		switch o, _ := entry.(map[string]any); o["object"] {
		case "subscription":
			o["status"] = "active"
		case "invoice": // with more lines than it contains
			o["id"], o["status"] = "in_1", "paid"
			o["lines"] = object{"object": "list", "data": []any{}, "has_more": true, "url": "/v1/invoices/in_1/lines"}
		}
	}
}

// Shows that Stripe's API description accepts every request the adapter makes. It
// says nothing about how Stripe behaves.
func TestContract_RequestsMatchTheAPIDescription(t *testing.T) {
	address := os.Getenv(mockEnv)
	if address == "" {
		if os.Getenv(requireEnv) != "" {
			t.Fatalf("%s is not set, but %s is", mockEnv, requireEnv)
		}
		t.Skipf("%s is not set: make test-integration starts stripe-mock", mockEnv)
	}
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	m := &mock{target: target, statuses: map[string]int{}, bodies: map[string]string{}}
	p, err := stripe.New(config(m))
	if err != nil {
		t.Fatal(err)
	}
	// The results are examples of something else, so only the requests count here.
	_, _ = p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	_, _ = p.FindCustomers(ctx, operation)
	_, _ = p.CreateCheckout(ctx, checkoutRequest())
	_, _ = p.Checkout(ctx, "cs_1")
	_, _ = p.FindCheckouts(ctx, "cus_1", operation)
	_, _ = p.CreatePortal(ctx, billing.PortalRequest{CustomerID: "cus_1", ReturnURL: "https://app.example/billing"})
	_, _ = p.Subscriptions(ctx, "cus_1")
	_, err = p.Inspect(ctx, []string{"price_1"})
	if err != nil {
		t.Errorf("Inspect: %v", err)
	}
	for _, route := range []string{
		"POST /v1/customers", "GET /v1/customers/search", "POST /v1/checkout/sessions", "GET /v1/checkout/sessions/cs_1",
		"GET /v1/checkout/sessions", "POST /v1/billing_portal/sessions", "GET /v1/subscriptions", "GET /v1/account",
		"GET /v1/invoices", "paid invoices", "GET /v1/invoices/in_1/lines",
		"GET /v1/prices/price_1", "GET /v1/billing_portal/configurations/bpc_1", "GET /v1/payment_method_configurations/pmc_1",
	} {
		if m.statuses[route] != http.StatusOK {
			t.Errorf("%s: status %d, %s", route, m.statuses[route], m.bodies[route])
		}
	}
}

// The real Stripe, in test mode. It runs only when a developer provides the
// settings, and never in ordinary CI. It creates one customer and one unpaid
// checkout in the sandbox.
func TestSandbox(t *testing.T) {
	key, account, portal, price := os.Getenv("BILLING_SANDBOX_STRIPE_KEY"), os.Getenv("BILLING_SANDBOX_STRIPE_ACCOUNT"),
		os.Getenv("BILLING_SANDBOX_STRIPE_PORTAL"), os.Getenv("BILLING_SANDBOX_STRIPE_PRICE")
	if key == "" {
		t.Skip("BILLING_SANDBOX_STRIPE_KEY is not set: nothing was tested against the real Stripe")
	}
	if strings.Contains(key, "_live_") {
		t.Fatal("refusing to run with a live key")
	}
	ns := namespace
	ns.Account = account
	p, err := stripe.New(stripe.Config{Namespace: ns, SecretKey: stripe.Secret(key), PortalConfigurationID: portal})
	if err != nil {
		t.Fatal(err)
	}
	setup, err := p.Inspect(ctx, []string{price})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if setup.Account != account || len(setup.Prices) != 1 {
		t.Fatalf("setup = %+v", setup)
	}
	id := billing.OperationID("sandbox_" + strings.ToLower(rand.Text()))
	customer, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: id})
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	if again, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: id}); err != nil || again != customer {
		t.Errorf("replay = %+v, %v, want %+v", again, err, customer)
	}
	r := checkoutRequest()
	r.Operation, r.CustomerID, r.PriceID = id+"_c", customer.ID, price
	checkout, err := p.CreateCheckout(ctx, r)
	if err != nil {
		t.Fatalf("CreateCheckout: %v", err)
	}
	r.CancelURL = "https://app.example/other"
	_, err = p.CreateCheckout(ctx, r)
	wantKind(t, err, billing.ProviderAmbiguous)
	if found, err := p.FindCheckouts(ctx, customer.ID, r.Operation); err != nil || len(found) != 1 || found[0].ID != checkout.ID {
		t.Errorf("FindCheckouts = %+v, %v", found, err)
	}
	if got, err := p.Subscriptions(ctx, customer.ID); err != nil || !got.Complete || len(got.Items) != 0 {
		t.Errorf("Subscriptions = %+v, %v", got, err)
	}
	if _, err := p.CreatePortal(ctx, billing.PortalRequest{CustomerID: customer.ID, ReturnURL: r.SuccessURL}); err != nil {
		t.Errorf("CreatePortal: %v", err)
	}
}
