package billingtest_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

var start = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

func newProvider() (*billingtest.Provider, *billingtest.Clock) {
	clock := billingtest.NewClock(start)
	return billingtest.NewProvider(clock), clock
}

func customer(t *testing.T, p billing.Provider, op billing.OperationID) billing.Customer {
	t.Helper()
	c, err := p.CreateCustomer(context.Background(), billing.CustomerRequest{Operation: op})
	if err != nil {
		t.Fatalf("CreateCustomer: %v", err)
	}
	return c
}

func checkoutRequest(customerID string) billing.CheckoutRequest {
	return billing.CheckoutRequest{
		Operation: "op_checkout", CustomerID: customerID, PriceID: "price_1",
		SuccessURL: "https://app.example/done", CancelURL: "https://app.example/plans",
	}
}

func wantKind(t *testing.T, err error, kind billing.ProviderErrorKind) {
	t.Helper()
	var provider *billing.ProviderError
	if !errors.As(err, &provider) || provider.Kind != kind {
		t.Fatalf("error = %v, want kind %s", err, kind)
	}
}

func TestProvider_SameOperationIsReplayed(t *testing.T) {
	p, _ := newProvider()
	first := customer(t, p, "op_1")
	if again := customer(t, p, "op_1"); again != first {
		t.Errorf("replay = %+v, want %+v", again, first)
	}
	if other := customer(t, p, "op_2"); other.ID == first.ID {
		t.Error("another operation must create another customer")
	}

	request := checkoutRequest(first.ID)
	session, err := p.CreateCheckout(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := p.CreateCheckout(context.Background(), request); err != nil || again != session {
		t.Errorf("replay = %+v, %v, want %+v", again, err, session)
	}
	request.PriceID = "price_2"
	_, err = p.CreateCheckout(context.Background(), request)
	wantKind(t, err, billing.ProviderAmbiguous) // the first request did create something
}

func TestProvider_KeyExpiryCreatesADuplicate(t *testing.T) {
	p, clock := newProvider()
	first := customer(t, p, "op_1")
	clock.Advance(billingtest.IdempotencyWindow)
	if again := customer(t, p, "op_1"); again.ID == first.ID {
		t.Fatal("an expired key must be treated as a new request")
	}
	found, err := p.FindCustomers(context.Background(), "op_1")
	if err != nil || len(found) != 2 {
		t.Errorf("FindCustomers = %+v, %v, want both duplicates", found, err)
	}
}

func TestProvider_LostResponseKeepsTheObject(t *testing.T) {
	p, _ := newProvider()
	p.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderAmbiguous, AfterWrite: true})
	_, err := p.CreateCustomer(context.Background(), billing.CustomerRequest{Operation: "op_1"})
	wantKind(t, err, billing.ProviderAmbiguous)
	if !errors.Is(err, billing.ErrUnavailable) {
		t.Errorf("error = %v, want ErrUnavailable", err)
	}

	found, err := p.FindCustomers(context.Background(), "op_1")
	if err != nil || len(found) != 1 {
		t.Fatalf("FindCustomers = %+v, %v, want the created customer", found, err)
	}
	if retried := customer(t, p, "op_1"); retried != found[0] {
		t.Errorf("retry = %+v, want %+v", retried, found[0])
	}
}

func TestProvider_FailureBeforeTheWriteCreatesNothing(t *testing.T) {
	p, _ := newProvider()
	p.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderUnavailable})
	_, err := p.CreateCustomer(context.Background(), billing.CustomerRequest{Operation: "op_1"})
	wantKind(t, err, billing.ProviderUnavailable)
	if found, _ := p.FindCustomers(context.Background(), "op_1"); len(found) != 0 {
		t.Errorf("FindCustomers = %+v, want none", found)
	}
	customer(t, p, "op_1")
}

// Stripe stores a 500 under the idempotency key and returns it to every retry.
func TestProvider_StoredErrorIsReplayedUntilTheKeyExpires(t *testing.T) {
	p, clock := newProvider()
	p.Fail(billingtest.OpCreateCustomer, billingtest.Fault{Kind: billing.ProviderAmbiguous, Stored: true})
	for range 3 {
		_, err := p.CreateCustomer(context.Background(), billing.CustomerRequest{Operation: "op_1"})
		wantKind(t, err, billing.ProviderAmbiguous)
	}
	clock.Advance(billingtest.IdempotencyWindow)
	customer(t, p, "op_1")
}

func TestProvider_Checkout(t *testing.T) {
	ctx := context.Background()
	p, _ := newProvider()
	c := customer(t, p, "op_1")
	session, err := p.CreateCheckout(ctx, checkoutRequest(c.ID))
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != billing.CheckoutOpen || session.URL == "" || session.CustomerID != c.ID {
		t.Errorf("session = %+v, want an open session for %s", session, c.ID)
	}
	p.SetCheckout(session.ID, billing.CheckoutComplete, "sub_1")
	got, err := p.Checkout(ctx, session.ID)
	if err != nil || got.Status != billing.CheckoutComplete || got.SubscriptionID != "sub_1" {
		t.Errorf("Checkout = %+v, %v", got, err)
	}
	if found, err := p.FindCheckouts(ctx, c.ID, "op_checkout"); err != nil || len(found) != 1 || found[0] != got {
		t.Errorf("FindCheckouts = %+v, %v", found, err)
	}
	if found, _ := p.FindCheckouts(ctx, c.ID, "op_other"); len(found) != 0 {
		t.Errorf("FindCheckouts for another operation = %+v", found)
	}
	_, err = p.Checkout(ctx, "cs_missing")
	wantKind(t, err, billing.ProviderNotFound)
	missing := checkoutRequest("cus_missing")
	missing.Operation = "op_missing"
	_, err = p.CreateCheckout(ctx, missing)
	wantKind(t, err, billing.ProviderRejected)
	_, err = p.CreatePortal(ctx, billing.PortalRequest{CustomerID: "cus_missing", ReturnURL: "https://app.example"})
	wantKind(t, err, billing.ProviderNotFound)
}

func TestProvider_SubscriptionsAreCopies(t *testing.T) {
	ctx := context.Background()
	p, _ := newProvider()
	c := customer(t, p, "op_1")
	given := billing.Subscription{ID: "sub_1", CustomerID: c.ID, Items: []billing.SubscriptionItem{{PriceID: "price_1"}}}
	p.SetSubscriptions(c.ID, given)
	given.Items[0].PriceID = "changed"

	list, err := p.Subscriptions(ctx, c.ID)
	if err != nil || !list.Complete || len(list.Items) != 1 || list.Items[0].Items[0].PriceID != "price_1" {
		t.Fatalf("Subscriptions = %+v, %v", list, err)
	}
	list.Items[0].Items[0].PriceID = "changed"
	if again, _ := p.Subscriptions(ctx, c.ID); again.Items[0].Items[0].PriceID != "price_1" {
		t.Error("a returned list must not share memory with the provider")
	}
	p.Fail(billingtest.OpSubscriptions, billingtest.Fault{Kind: billing.ProviderRateLimited})
	list, err = p.Subscriptions(ctx, c.ID)
	wantKind(t, err, billing.ProviderRateLimited)
	if list.Complete {
		t.Error("a failed list must not be complete")
	}
}

func TestProvider_CanceledContextWritesNothing(t *testing.T) {
	p, _ := newProvider()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: "op_1"})
	wantKind(t, err, billing.ProviderUnavailable)
	if found, _ := p.FindCustomers(context.Background(), "op_1"); len(found) != 0 {
		t.Errorf("FindCustomers = %+v, want none", found)
	}
}

func TestProvider_ConcurrentReplaysShareOneObject(t *testing.T) {
	p, _ := newProvider()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { _, _ = p.CreateCustomer(context.Background(), billing.CustomerRequest{Operation: "op_1"}) })
	}
	wg.Wait()
	if found, _ := p.FindCustomers(context.Background(), "op_1"); len(found) != 1 {
		t.Errorf("FindCustomers = %+v, want one", found)
	}
	if got := p.Calls(billingtest.OpCreateCustomer); got != 20 {
		t.Errorf("Calls = %d, want 20", got)
	}
}

func TestOperationID_Validate(t *testing.T) {
	for id, valid := range map[billing.OperationID]bool{"op_1": true, "": false, "op 1": false, "user@example.com": false} {
		if err := id.Validate(); (err == nil) != valid {
			t.Errorf("OperationID(%q).Validate() = %v, want valid = %t", id, err, valid)
		}
	}
	p, _ := newProvider()
	_, err := p.CreateCustomer(context.Background(), billing.CustomerRequest{})
	wantKind(t, err, billing.ProviderRejected)
}
