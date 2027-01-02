package stripe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

// Made-up signing secrets.
const (
	signingSecret  = "whsec_" + "currentcurrentcurrent"
	previousSecret = "whsec_" + "previouspreviousprevious"
)

func webhookConfig() stripe.WebhookConfig {
	return stripe.WebhookConfig{Namespace: namespace, Secret: signingSecret, PreviousSecret: previousSecret}
}

func newWebhook(t testing.TB) *stripe.Webhook {
	t.Helper()
	w, err := stripe.NewWebhook(webhookConfig())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// eventObject is Stripe's example event with another type and object in it.
func eventObject(t testing.TB, name string, data object) object {
	t.Helper()
	return official(t, "event").with(object{"type": name, "api_version": sdk.APIVersion, "data.object": map[string]any(data)})
}

func encode(t testing.TB, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func sign(body []byte, secret string, age time.Duration) string {
	return webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: body, Secret: secret, Timestamp: time.Now().Add(-age),
	}).Header
}

func paidSession(t testing.TB) object {
	return official(t, "checkout_session").with(object{
		"id": "cs_1", "mode": "subscription", "customer": "cus_1", "subscription": "sub_1", "status": "complete",
	})
}

func subscriptionEvent(t testing.TB) object {
	return eventObject(t, "customer.subscription.updated", official(t, "subscription").with(object{"id": "sub_1", "customer": "cus_1"}))
}

func paidInvoice(t testing.TB) object {
	return official(t, "invoice").with(object{"customer": "cus_1", "parent.subscription_details.subscription": "sub_1"})
}

func TestNewWebhook_RefusesBadConfig(t *testing.T) {
	for name, change := range map[string]func(*stripe.WebhookConfig){
		"no secret":           func(c *stripe.WebhookConfig) { c.Secret = "" },
		"API key as secret":   func(c *stripe.WebhookConfig) { c.Secret = secretKey },
		"short secret":        func(c *stripe.WebhookConfig) { c.Secret = "whsec_" },
		"bad previous secret": func(c *stripe.WebhookConfig) { c.PreviousSecret = " " },
		"namespace":           func(c *stripe.WebhookConfig) { c.Namespace.App = "" },
		"another provider":    func(c *stripe.WebhookConfig) { c.Namespace.Provider = "other" },
		"no Stripe account":   func(c *stripe.WebhookConfig) { c.Namespace.Account = "1" },
		"negative limit":      func(c *stripe.WebhookConfig) { c.MaxBody = -1 },
	} {
		config := webhookConfig()
		change(&config)
		w, err := stripe.NewWebhook(config)
		if w != nil || !errors.Is(err, billing.ErrUnconfigured) {
			t.Errorf("%s: NewWebhook = %v, %v, want ErrUnconfigured", name, w, err)
		}
		if err != nil && strings.Contains(err.Error(), secretKey) {
			t.Errorf("%s: the error repeats the secret: %v", name, err)
		}
	}
}

// Every event that can change access, and nothing but its references.
func TestWebhook_Event(t *testing.T) {
	w := newWebhook(t)
	session := billing.Event{CustomerID: "cus_1", SubscriptionID: "sub_1", CheckoutID: "cs_1"}
	subscription := billing.Event{CustomerID: "cus_1", SubscriptionID: "sub_1"}
	want := map[string]billing.Event{
		"checkout.session.completed": session, "checkout.session.expired": session,
		"checkout.session.async_payment_succeeded": session, "checkout.session.async_payment_failed": session,
		"customer.subscription.created": subscription, "customer.subscription.updated": subscription,
		"customer.subscription.deleted": subscription, "customer.subscription.paused": subscription,
		"customer.subscription.resumed": subscription,
		"invoice.paid":                  subscription, "invoice.payment_failed": subscription,
	}
	for name, event := range want {
		data := official(t, "subscription").with(object{"id": "sub_1", "customer": "cus_1"})
		switch {
		case strings.HasPrefix(name, "checkout."):
			data = paidSession(t)
		case strings.HasPrefix(name, "invoice."):
			data = paidInvoice(t)
		}
		body := encode(t, eventObject(t, name, data))
		event.ID, event.Type = "evt_1", name
		got, relevant, err := w.Event(body, sign(body, signingSecret, 0))
		if err != nil || !relevant || got != event {
			t.Errorf("%s: Event = %+v, %t, %v\nwant %+v", name, got, relevant, err, event)
		}
	}
	names := stripe.EventTypes()
	if len(names) != len(want) || !slices.IsSorted(names) {
		t.Errorf("EventTypes = %v", names)
	}
	for _, name := range names {
		if _, ok := want[name]; !ok {
			t.Errorf("EventTypes has %s", name)
		}
	}
}

func TestWebhook_Signature(t *testing.T) {
	w := newWebhook(t)
	body := encode(t, subscriptionEvent(t))
	current, previous := sign(body, signingSecret, 0), sign(body, previousSecret, 0)
	wrong := sign(body, "whsec_"+"somebodyelsessecret", 0)
	// While a secret is rolled there is one signature for each.
	both := current + previous[strings.Index(previous, ","):]
	for name, test := range map[string]struct {
		body      []byte
		signature string
		want      error
	}{
		"current secret":        {body, current, nil},
		"previous secret":       {body, previous, nil},
		"both":                  {body, both, nil},
		"a few minutes old":     {body, sign(body, signingSecret, 4*time.Minute), nil},
		"old":                   {body, sign(body, signingSecret, 6*time.Minute), stripe.ErrTooOld},
		"old, previous secret":  {body, sign(body, previousSecret, 6*time.Minute), stripe.ErrTooOld},
		"wrong secret":          {body, wrong, stripe.ErrSignature},
		"secret key":            {body, sign(body, secretKey, 0), stripe.ErrSignature},
		"empty secret":          {body, sign(body, "", 0), stripe.ErrSignature},
		"none":                  {body, "", stripe.ErrSignature},
		"garbage":               {body, "t=now,v1=zz", stripe.ErrSignature},
		"test scheme":           {body, strings.Replace(current, "v1=", "v0=", 1), stripe.ErrSignature},
		"changed body":          {bytes.Replace(body, []byte("cus_1"), []byte("cus_2"), 1), current, stripe.ErrSignature},
		"reformatted body":      {append(slices.Clone(body), ' '), current, stripe.ErrSignature},
		"someone else's header": {body, sign([]byte("{}"), signingSecret, 0), stripe.ErrSignature},
		"SDK's hints": {
			body, wrong + ",secret=" + signingSecret + ",destination=we_1,payload=00000000", stripe.ErrSignature,
		},
	} {
		event, relevant, err := w.Event(test.body, test.signature)
		if !errors.Is(err, test.want) || relevant != (test.want == nil) || (event == billing.Event{}) != (test.want != nil) {
			t.Errorf("%s: Event = %+v, %t, %v, want %v", name, event, relevant, err, test.want)
		}
		if err != nil && err != test.want { //nolint:errorlint // exactly this one, without details of the SDK
			t.Errorf("%s: the error has more in it: %v", name, err)
		}
	}

	config := webhookConfig()
	config.PreviousSecret = ""
	rolled, err := stripe.NewWebhook(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rolled.Event(body, previous); !errors.Is(err, stripe.ErrSignature) {
		t.Errorf("the previous secret still works: %v", err)
	}
}

// Genuine events that are not for this service, or that it cannot understand.
func TestWebhook_Content(t *testing.T) {
	w := newWebhook(t)
	refused := func(err error) func(billing.Event, bool, error) bool {
		return func(e billing.Event, relevant bool, got error) bool {
			return e == (billing.Event{}) && !relevant && got == err //nolint:errorlint // exactly this one
		}
	}
	ignored := refused(nil)
	accepted := func(e billing.Event, relevant bool, err error) bool {
		return e.CustomerID == "cus_1" && relevant && err == nil
	}
	session := func(fields object) object {
		return eventObject(t, "checkout.session.completed", paidSession(t).with(fields))
	}
	invoice := func(fields object) object { return eventObject(t, "invoice.paid", paidInvoice(t).with(fields)) }
	for name, test := range map[string]struct {
		body any
		ok   func(billing.Event, bool, error) bool
	}{
		"own account":            {subscriptionEvent(t).with(object{"account": "acct_1", "context": "acct_1"}), accepted},
		"live event":             {subscriptionEvent(t).with(object{"livemode": true}), refused(stripe.ErrWrongEnvironment)},
		"connected account":      {subscriptionEvent(t).with(object{"account": "acct_2"}), refused(stripe.ErrWrongEnvironment)},
		"other context":          {subscriptionEvent(t).with(object{"context": "acct_1/acct_2"}), refused(stripe.ErrWrongEnvironment)},
		"ignored, but live":      {official(t, "event").with(object{"api_version": sdk.APIVersion, "livemode": true}), refused(stripe.ErrWrongEnvironment)},
		"other event":            {official(t, "event").with(object{"api_version": sdk.APIVersion}), ignored},
		"same release train":     {subscriptionEvent(t).with(object{"api_version": "2026-09-30.endive"}), accepted},
		"other API version":      {subscriptionEvent(t).with(object{"api_version": "2025-03-31.basil"}), refused(stripe.ErrAPIVersion)},
		"undated API version":    {subscriptionEvent(t).with(object{"api_version": "2020-08-27"}), refused(stripe.ErrAPIVersion)},
		"no API version":         {subscriptionEvent(t).with(object{"api_version": nil}), refused(stripe.ErrAPIVersion)},
		"thin notification":      {object{"object": "v2.core.event", "id": "evt_1", "type": "customer.subscription.updated"}, refused(stripe.ErrMalformed)},
		"not JSON":               {json.RawMessage(`"event"`), refused(stripe.ErrMalformed)},
		"no data":                {subscriptionEvent(t).with(object{"data": nil}), refused(stripe.ErrMalformed)},
		"empty data":             {subscriptionEvent(t).with(object{"data": object{}}), refused(stripe.ErrMalformed)},
		"null object":            {subscriptionEvent(t).with(object{"data.object": nil}), refused(stripe.ErrMalformed)},
		"list as object":         {subscriptionEvent(t).with(object{"data.object": []int{1}}), refused(stripe.ErrMalformed)},
		"another object":         {eventObject(t, "customer.subscription.updated", paidInvoice(t)), refused(stripe.ErrMalformed)},
		"no event ID":            {subscriptionEvent(t).with(object{"id": ""}), refused(stripe.ErrMalformed)},
		"strange event ID":       {subscriptionEvent(t).with(object{"id": "evt 1"}), refused(stripe.ErrMalformed)},
		"no customer":            {subscriptionEvent(t).with(object{"data.object.customer": nil}), refused(stripe.ErrMalformed)},
		"account customer":       {subscriptionEvent(t).with(object{"data.object.customer": nil, "data.object.customer_account": "acct_2"}), ignored},
		"strange customer":       {subscriptionEvent(t).with(object{"data.object.customer": "jenny@example.com"}), refused(stripe.ErrMalformed)},
		"no subscription ID":     {subscriptionEvent(t).with(object{"data.object.id": ""}), refused(stripe.ErrMalformed)},
		"expanded customer":      {subscriptionEvent(t).with(object{"data.object.customer": object{"id": "cus_1", "email": "jenny@example.com"}}), accepted},
		"one-time purchase":      {session(object{"mode": "payment", "customer": nil, "subscription": nil}), ignored},
		"customer buys a thing":  {session(object{"mode": "payment", "subscription": nil}), ignored},
		"someone else's session": {session(object{"customer": nil}), ignored},
		"session without ID":     {session(object{"id": nil}), refused(stripe.ErrMalformed)},
		"strange session ID":     {session(object{"id": "cs/1"}), refused(stripe.ErrMalformed)},
		"session not paid yet":   {session(object{"subscription": nil}), accepted},
		"strange subscription":   {session(object{"subscription": "sub/1"}), refused(stripe.ErrMalformed)},
		"one-time invoice":       {invoice(object{"parent": nil}), ignored},
		"quote invoice":          {invoice(object{"parent.subscription_details": nil}), ignored},
		"invoice of an account":  {invoice(object{"customer": nil, "customer_account": "acct_2"}), ignored},
		"invoice, no customer":   {invoice(object{"customer": nil}), refused(stripe.ErrMalformed)},
		"invoice, empty ID":      {invoice(object{"parent.subscription_details.subscription": ""}), refused(stripe.ErrMalformed)},
	} {
		body := encode(t, test.body)
		if event, relevant, err := w.Event(body, sign(body, signingSecret, 0)); !test.ok(event, relevant, err) {
			t.Errorf("%s: Event = %+v, %t, %v", name, event, relevant, err)
		}
	}
	for _, body := range []string{"", "{", "null", "[]", `{"object":"event"`, "\x00"} {
		if event, relevant, err := w.Event([]byte(body), sign([]byte(body), signingSecret, 0)); !refused(stripe.ErrMalformed)(event, relevant, err) {
			t.Errorf("%q: Event = %+v, %t, %v", body, event, relevant, err)
		}
	}
}

func FuzzWebhook_Event(f *testing.F) {
	for _, event := range []object{
		subscriptionEvent(f), eventObject(f, "checkout.session.completed", paidSession(f)), eventObject(f, "invoice.paid", paidInvoice(f)),
	} {
		f.Add(encode(f, event))
	}
	w := newWebhook(f)
	f.Fuzz(func(t *testing.T, body []byte) {
		event, relevant, err := w.Event(body, sign(body, signingSecret, 0))
		if relevant && (err != nil || !billing.ValidProviderID(event.ID) || !billing.ValidProviderID(event.CustomerID)) ||
			!relevant && event != (billing.Event{}) {
			t.Errorf("Event = %+v, %t, %v", event, relevant, err)
		}
	})
}

// inbox is the part of a Store that the webhook may use. It panics on anything else.
type inbox struct {
	billing.Store
	events []billing.Event
	err    error
}

func (*inbox) Namespace() billing.Namespace { return namespace }

func (i *inbox) ReceiveEvent(_ context.Context, event billing.Event) (bool, error) {
	if i.err != nil {
		return false, i.err
	}
	if slices.ContainsFunc(i.events, func(e billing.Event) bool { return e.ID == event.ID }) {
		return false, nil
	}
	i.events = append(i.events, event)
	return true, nil
}

func TestWebhook_Handler(t *testing.T) {
	a, provider := newAPI(t)
	store := &inbox{}
	service, err := billing.New(billing.Config{
		Bindings: bindings(t), Provider: provider, Store: store, PortalReturnURL: "https://app.example/billing",
		CheckoutSuccessURL: "https://app.example/done", CheckoutCancelURL: "https://app.example/plans",
	})
	if err != nil {
		t.Fatal(err)
	}
	var reports []error
	config := webhookConfig()
	config.MaxBody = 20_000
	config.Report = func(err error) { reports = append(reports, err) }
	w, err := stripe.NewWebhook(config)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := w.Handler(service)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method string, body io.Reader, signature string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/webhook", body)
		request.Header.Set("Stripe-Signature", signature)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	body := encode(t, subscriptionEvent(t))
	large := append(slices.Clone(body), bytes.Repeat([]byte(" "), 20_001-len(body))...)
	exact := large[:20_000]
	other := encode(t, official(t, "event").with(object{"api_version": sdk.APIVersion}))
	unavailable := fmt.Errorf("%w: private detail", billing.ErrUnavailable)
	for _, test := range []struct {
		name      string
		method    string
		body      io.Reader
		signature string
		storeErr  error
		status    int
		stored    int // events so far
	}{
		{"wrong method", "GET", nil, "", nil, 405, 0},
		{"unsigned", "POST", bytes.NewReader(body), "", nil, 400, 0},
		{"wrong signature", "POST", bytes.NewReader(body), sign(body, secretKey, 0), nil, 400, 0},
		{"too large", "POST", bytes.NewReader(large), sign(large, signingSecret, 0), nil, 413, 0},
		{"interrupted", "POST", io.MultiReader(bytes.NewReader(body), broken{}), sign(body, signingSecret, 0), nil, 400, 0},
		{"irrelevant", "POST", bytes.NewReader(other), sign(other, signingSecret, 0), unavailable, 200, 0},
		{"database is down", "POST", bytes.NewReader(body), sign(body, signingSecret, 0), unavailable, 503, 0},
		{"delivered again", "POST", bytes.NewReader(body), sign(body, signingSecret, 0), nil, 200, 1},
		{"duplicate", "POST", bytes.NewReader(body), sign(body, signingSecret, 0), nil, 200, 1},
		{"largest body", "POST", bytes.NewReader(exact), sign(exact, signingSecret, 0), nil, 200, 1},
	} {
		store.err, reports = test.storeErr, nil
		response := send(test.method, test.body, test.signature)
		if response.Code != test.status || len(store.events) != test.stored {
			t.Errorf("%s: status %d and %d events, want %d and %d", test.name, response.Code, len(store.events), test.status, test.stored)
		}
		if wantReports := test.status >= 400 && test.status != 405; (len(reports) == 1) != wantReports {
			t.Errorf("%s: reports = %v", test.name, reports)
		}
		for _, private := range []string{"private", "whsec", "cus_1"} {
			if strings.Contains(response.Body.String(), private) {
				t.Errorf("%s: the answer repeats %q: %s", test.name, private, response.Body)
			}
		}
	}
	if len(a.requests) != 0 {
		t.Errorf("the webhook asked Stripe: %+v", a.requests)
	}

	for name, namespace := range map[string]billing.Namespace{
		"another app":  {Provider: "stripe", Account: "acct_1", Mode: billing.ModeTest, App: "other"},
		"another mode": {Provider: "stripe", Account: "acct_1", Mode: billing.ModeLive, App: "projects"},
	} {
		config.Namespace = namespace
		w, err := stripe.NewWebhook(config)
		if err != nil {
			t.Fatal(err)
		}
		if handler, err := w.Handler(service); handler != nil || !errors.Is(err, billing.ErrUnconfigured) {
			t.Errorf("%s: Handler = %v, %v, want ErrUnconfigured", name, handler, err)
		}
	}
	if handler, err := w.Handler(nil); handler != nil || err == nil {
		t.Error("Handler accepted no service")
	}
}

func TestWebhook_DefaultLimit(t *testing.T) {
	_, provider := newAPI(t)
	service, err := billing.New(billing.Config{
		Bindings: bindings(t), Provider: provider, Store: &inbox{}, PortalReturnURL: "https://app.example/billing",
		CheckoutSuccessURL: "https://app.example/done", CheckoutCancelURL: "https://app.example/plans",
	})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newWebhook(t).Handler(service)
	if err != nil {
		t.Fatal(err)
	}
	for size, want := range map[int]int{stripe.DefaultMaxBody: http.StatusBadRequest, stripe.DefaultMaxBody + 1: http.StatusRequestEntityTooLarge} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("POST", "/webhook", bytes.NewReader(make([]byte, size))))
		if response.Code != want {
			t.Errorf("%d bytes: status %d, want %d", size, response.Code, want)
		}
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("connection lost") }
