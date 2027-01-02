package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// These tests talk to the real Stripe, in a sandbox. Run them with scripts/test-sandbox.sh.
// Without a key they are skipped, and then nothing was tested against Stripe.

// sandbox calls Stripe's API as the merchant and the customer would with their browsers.
type sandbox struct {
	t   *testing.T
	key string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	key := os.Getenv("BILLING_SANDBOX_STRIPE_KEY")
	if key == "" {
		t.Skip("BILLING_SANDBOX_STRIPE_KEY is not set: nothing was tested against the real Stripe")
	}
	if !strings.HasPrefix(key, "sk_test_") && !strings.HasPrefix(key, "rk_test_") {
		t.Fatal("refusing to run without a test key")
	}
	return &sandbox{t: t, key: key}
}

func (s *sandbox) setting(name string) string {
	s.t.Helper()
	value := os.Getenv("BILLING_SANDBOX_STRIPE_" + name)
	if value == "" {
		s.t.Fatalf("BILLING_SANDBOX_STRIPE_%s is not set: run scripts/test-sandbox.sh --setup", name)
	}
	return value
}

// object is an answer of Stripe.
type object map[string]any

func (o object) id() string { id, _ := o["id"].(string); return id }

// call sends a request with parameters, each as name=value. It fails the test on any error.
func (s *sandbox) call(method, path string, parameters ...string) object {
	s.t.Helper()
	form := url.Values{}
	for _, parameter := range parameters {
		name, value, _ := strings.Cut(parameter, "=")
		form.Add(name, value)
	}
	r, err := http.NewRequestWithContext(s.t.Context(), method, stripeAPI()+path, strings.NewReader(form.Encode()))
	if err != nil {
		s.t.Fatal(err)
	}
	r.SetBasicAuth(s.key, "")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Stripe-Version", stripe.APIVersion)
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var answer object
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		s.t.Fatalf("%s %s: %d %v %v", method, path, response.StatusCode, answer["error"], err)
	}
	return answer
}

// stripeAPI is Stripe's address, or the one of stripe-mock to check the form of requests.
func stripeAPI() string {
	if address := os.Getenv("BILLING_SANDBOX_API_URL"); address != "" {
		return address
	}
	return "https://api.stripe.com"
}

// relay receives the events from the Stripe CLI at a fixed address, and passes them on to
// the application, whose address changes with every start.
type relay struct {
	site      *site
	mutex     sync.Mutex
	delivered []delivery
}

type delivery struct {
	signature string
	body      []byte
	status    int
}

func (r *relay) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(request.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	d := delivery{signature: request.Header.Get("Stripe-Signature"), body: body}
	d.status = r.pass(request.Context(), d)
	r.mutex.Lock()
	r.delivered = append(r.delivered, d)
	r.mutex.Unlock()
	w.WriteHeader(d.status)
}

func (r *relay) pass(ctx context.Context, d delivery) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+r.site.app.Addr()+"/api/v1/billing/webhook/stripe", bytes.NewReader(d.body))
	if err != nil {
		return http.StatusInternalServerError
	}
	request.Header.Set("Stripe-Signature", d.signature)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return http.StatusBadGateway // the application is not running
	}
	_ = response.Body.Close()
	return response.StatusCode
}

// listen starts `stripe listen`, and returns the signing secret.
func (s *sandbox) listen(target string) string {
	s.t.Helper()
	if _, err := exec.LookPath("stripe"); err != nil {
		s.t.Fatal("the Stripe CLI is not installed: https://docs.stripe.com/stripe-cli")
	}
	command := func(arguments ...string) *exec.Cmd {
		// A configuration of its own, so that the developer's login is neither used nor changed.
		arguments = append([]string{"listen", "--config", filepath.Join(s.t.TempDir(), "stripe.toml"), "--skip-update"}, arguments...)
		cmd := exec.CommandContext(s.t.Context(), "stripe", arguments...) //nolint:gosec // our own arguments
		cmd.Env = append(os.Environ(), "STRIPE_API_KEY="+s.key)
		cmd.WaitDelay = 5 * time.Second
		return cmd
	}
	secret, err := command("--print-secret").Output()
	if err != nil {
		s.t.Fatalf("stripe listen --print-secret: %v", err)
	}
	cmd := command("--latest", "--forward-to", target, "--events", strings.Join(stripe.EventTypes(), ","))
	output, input := io.Pipe()
	cmd.Stdout, cmd.Stderr = input, input
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	ready, finished := make(chan struct{}), make(chan struct{})
	go func() {
		_ = input.CloseWithError(cmd.Wait())
	}()
	go func() {
		defer close(finished)
		once := sync.OnceFunc(func() { close(ready) })
		for lines := bufio.NewScanner(output); lines.Scan(); { // it has the secret in it, so do not log it
			if strings.Contains(lines.Text(), "Ready!") {
				once()
			}
		}
	}()
	s.t.Cleanup(func() { <-finished }) // the test's context has ended it
	select {
	case <-ready:
	case <-finished:
		s.t.Fatal("stripe listen ended early")
	case <-time.After(time.Minute):
		s.t.Fatal("stripe listen was not ready after a minute")
	}
	return strings.TrimSpace(string(secret))
}

// real is the merchant at the real Stripe. Without interactive it pays and cancels with
// API calls. Otherwise a person does so on Stripe's pages.
type real struct {
	*sandbox
	site         *site
	annual       string
	interactive  bool
	subscription string
}

func (m *real) ask(what, page string) {
	m.t.Logf("\n\n>>> %s within 10 minutes:\n%s\n", what, page)
}

func (m *real) patience() time.Duration {
	if m.interactive {
		return 10 * time.Minute
	}
	return 2 * time.Minute
}

func (m *real) customer() string {
	m.t.Helper()
	var customer gormstore.Customer
	if err := m.site.app.DB().Take(&customer).Error; err != nil {
		m.t.Fatal(err)
	}
	return string(customer.CustomerID)
}

func (m *real) pay(page string) {
	m.t.Helper()
	if m.interactive {
		m.ask("Pay with the card 4242 4242 4242 4242, any later date and any CVC", page)
		return
	}
	// The same subscription as the page creates, for the same customer.
	customer := m.customer()
	card := m.call("POST", "/v1/payment_methods/pm_card_visa/attach", "customer="+customer)
	m.call("POST", "/v1/subscriptions", "customer="+customer, "items[0][price]="+m.setting("PRICE"),
		"default_payment_method="+card.id(), "payment_behavior=error_if_incomplete")
	var operation gormstore.Operation
	if err := m.site.app.DB().Where("kind = ?", "checkout").Take(&operation).Error; err != nil {
		m.t.Fatal(err)
	}
	m.call("POST", "/v1/checkout/sessions/"+string(operation.CheckoutID)+"/expire")
}

// current returns the customer's only subscription and its item.
func (m *real) current() (subscription, item string) {
	m.t.Helper()
	list, _ := m.call("GET", "/v1/subscriptions?customer="+m.customer())["data"].([]any)
	if len(list) != 1 {
		m.t.Fatalf("the customer has %d subscriptions, want 1", len(list))
	}
	found := object(list[0].(map[string]any))
	items := found["items"].(map[string]any)["data"].([]any)
	return found.id(), object(items[0].(map[string]any)).id()
}

func (m *real) switchToAnnual(portal string) {
	m.t.Helper()
	if m.interactive {
		m.ask("Change the plan to the annual price", portal)
		return
	}
	subscription, item := m.current()
	m.call("POST", "/v1/subscriptions/"+subscription, "items[0][id]="+item, "items[0][price]="+m.annual, "proration_behavior=always_invoice")
}

func (m *real) cancel(portal string) {
	m.t.Helper()
	m.subscription, _ = m.current()
	if m.interactive {
		m.ask("Cancel the subscription", portal)
		return
	}
	m.call("POST", "/v1/subscriptions/"+m.subscription, "cancel_at_period_end=true")
}

func (m *real) end() {
	m.t.Helper()
	m.call("DELETE", "/v1/subscriptions/"+m.subscription)
}

// The example application with the real Stripe, from signing up to the end.
func TestSandboxLife(t *testing.T) {
	stripeSide := newSandbox(t)
	events := &relay{}
	receiver := httptest.NewServer(events)
	t.Cleanup(receiver.Close)
	annual := stripeSide.setting("PRICE_ANNUAL")
	events.site = &site{t: t, database: sqlite(t), settings: map[string]string{
		gombit.EnvProvider:                 "stripe",
		gombit.EnvMode:                     "test",
		gombit.EnvAccount:                  stripeSide.setting("ACCOUNT"),
		gombit.EnvPublicBaseURL:            "http://localhost:5173",
		gombit.EnvSecretKey:                stripeSide.key,
		gombit.EnvWebhookSecret:            stripeSide.listen(receiver.URL),
		gombit.EnvPortalConfiguration:      stripeSide.setting("PORTAL"),
		"BILLING_PRICE_PRO_MONTHLY_USD_V1": stripeSide.setting("PRICE"),
		"BILLING_PRICE_PRO_ANNUAL_USD_V1":  annual,
	}}
	s := events.site
	s.start() // also activates, which compares the account, the prices and the Portal
	t.Cleanup(func() { s.stop() })
	subscriptionLife(t, s, &real{
		sandbox: stripeSide, site: s, annual: annual, interactive: os.Getenv("BILLING_SANDBOX_INTERACTIVE") != "",
	})

	// What Stripe really sent was accepted, and once only.
	events.mutex.Lock()
	delivered := events.delivered
	events.mutex.Unlock()
	accepted := 0
	for _, d := range delivered {
		switch d.status {
		case http.StatusOK:
			accepted++
		case http.StatusBadGateway: // while the application was stopped
		default:
			t.Errorf("an event of Stripe was answered with %d", d.status)
		}
	}
	if accepted < 3 {
		t.Fatalf("%d of %d events were accepted, want at least those of the payment, the switch and the cancellation", accepted, len(delivered))
	}
	stored := func() (n int64) {
		t.Helper()
		if err := s.app.DB().Model(&gormstore.InboxEvent{}).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := stored()
	for i := len(delivered) - 1; i >= 0; i-- {
		if d := delivered[i]; d.status == http.StatusOK {
			changed := delivery{signature: d.signature, body: append(bytes.Clone(d.body), ' ')}
			if again, forged := events.pass(t.Context(), d), events.pass(t.Context(), changed); forged != http.StatusBadRequest ||
				again != http.StatusOK && again != http.StatusBadRequest { // 400 if it is older than 5 minutes by now
				t.Errorf("a repeated event was answered with %d, and a changed one with %d", again, forged)
			}
			break
		}
	}
	if after := stored(); after != before {
		t.Errorf("there are %d events, want %d as before", after, before)
	}
	t.Logf("Stripe delivered %d signed events, and %d were accepted", len(delivered), accepted)

	// What the operations guide says about a customer that was deleted in Stripe.
	var customer gormstore.Customer
	if err := s.app.DB().Take(&customer).Error; err != nil {
		t.Fatal(err)
	}
	stripeSide.call("DELETE", "/v1/customers/"+string(customer.CustomerID))
	if err := s.billing.Service().Reconcile(t.Context(), billing.SubjectRef{Kind: "user", ID: "1"}, "test"); err != nil {
		t.Errorf("reconcile a deleted customer: %v", err)
	}
}

// subscriber is a customer with a subscription at the real Stripe, on a test clock.
type subscriber struct {
	*sandbox
	provider        *stripe.Provider
	clock, customer string
}

func (s *sandbox) subscribe(price string) *subscriber {
	s.t.Helper()
	provider, err := stripe.New(stripe.Config{
		Namespace: billing.Namespace{Provider: "stripe", Account: s.setting("ACCOUNT"), Mode: billing.ModeTest, App: "saas"},
		SecretKey: stripe.Secret(s.key), PortalConfigurationID: s.setting("PORTAL"),
	})
	if err != nil {
		s.t.Fatal(err)
	}
	id := s.call("POST", "/v1/test_helpers/test_clocks", "frozen_time="+unix(time.Now())).id()
	c := &subscriber{sandbox: s, provider: provider, clock: "/v1/test_helpers/test_clocks/" + id}
	s.t.Cleanup(func() { s.remove(c.clock) }) // with its customer
	c.customer = s.call("POST", "/v1/customers", "test_clock="+id).id()
	s.call("POST", "/v1/subscriptions", "customer="+c.customer, "items[0][price]="+price,
		"default_payment_method="+c.card("pm_card_visa"))
	return c
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func (c *subscriber) card(name string) string {
	c.t.Helper()
	return c.call("POST", "/v1/payment_methods/"+name+"/attach", "customer="+c.customer).id()
}

func (c *subscriber) advance(to time.Time) {
	c.t.Helper()
	c.call("POST", c.clock+"/advance", "frozen_time="+unix(to))
	for deadline := time.Now().Add(5 * time.Minute); c.call("GET", c.clock)["status"] != "ready"; {
		if time.Now().After(deadline) {
			c.t.Fatal("the test clock did not get there in 5 minutes")
		}
		time.Sleep(time.Second)
	}
}

// raw returns the subscription as Stripe describes it.
func (c *subscriber) raw() object {
	c.t.Helper()
	list, _ := c.call("GET", "/v1/subscriptions?customer="+c.customer)["data"].([]any)
	if len(list) != 1 {
		c.t.Fatalf("the customer has %d subscriptions, want 1", len(list))
	}
	return object(list[0].(map[string]any))
}

// decline gives the subscription a card that Stripe refuses to charge.
func (c *subscriber) decline() {
	c.t.Helper()
	c.call("POST", "/v1/subscriptions/"+c.raw().id(), "default_payment_method="+c.card("pm_card_chargeCustomerFail"))
}

// switchTo changes the price in the way the Portal is configured to.
func (c *subscriber) switchTo(price string) {
	c.t.Helper()
	found := c.raw()
	item := object(found["items"].(map[string]any)["data"].([]any)[0].(map[string]any)).id()
	c.call("POST", "/v1/subscriptions/"+found.id(), "items[0][id]="+item, "items[0][price]="+price, "proration_behavior=always_invoice")
}

// look returns the item as the adapter sees it, and checks the rest of the subscription.
func (c *subscriber) look(when string, status billing.SubscriptionStatus, invoice billing.InvoiceState) billing.SubscriptionItem {
	c.t.Helper()
	list, err := c.provider.Subscriptions(c.t.Context(), c.customer)
	if err != nil || !list.Complete || len(list.Items) != 1 || len(list.Items[0].Items) != 1 {
		c.t.Fatalf("%s: %+v, %v", when, list, err)
	}
	found, item := list.Items[0], list.Items[0].Items[0]
	c.t.Logf("%s: %s, latest invoice %s, by %s; item %+v", when, found.Status, found.LatestInvoice, found.Payment, item)
	if found.Status != status || found.LatestInvoice != invoice || found.Payment != billing.PaymentCard || found.Collection != billing.CollectionAutomatic {
		c.t.Errorf("%s: %+v, want %s and the invoice %s", when, found, status, invoice)
	}
	return item
}

// wantPaid checks what the adapter found out about the payments.
func (c *subscriber) wantPaid(when string, item billing.SubscriptionItem, price string, through time.Time) {
	c.t.Helper()
	if item.Paid.PriceID != price || !item.Paid.Through.Equal(through) {
		c.t.Errorf("%s: %+v is paid, want %s through %s", when, item.Paid, price, through)
	}
}

// What docs/adr/008-proof-of-payment.md relies on around renewals, with Stripe's test clock.
func TestSandboxRenewal(t *testing.T) {
	s := newSandbox(t)
	price := s.setting("PRICE")
	c := s.subscribe(price)

	item := c.look("at the start", billing.StatusActive, billing.InvoicePaid)
	first := item.PeriodEnd
	c.wantPaid("at the start", item, price, first)

	c.advance(first.Add(time.Minute))
	item = c.look("a minute after the renewal", billing.StatusActive, billing.InvoicePending) // S26: not charged yet
	second := item.PeriodEnd
	if !item.PeriodStart.Equal(first) || !second.After(first) {
		t.Errorf("the next period is %s to %s, want it to start %s", item.PeriodStart, second, first)
	}
	c.wantPaid("a minute after the renewal", item, price, first)
	c.advance(first.Add(billing.RenewalGrace)) // long enough, or paying customers lose the plan
	c.wantPaid("after the charge", c.look("after the charge", billing.StatusActive, billing.InvoicePaid), price, second)

	c.decline()
	c.advance(second.Add(time.Minute))
	item = c.look("a minute after the next renewal", billing.StatusActive, billing.InvoicePending)
	c.wantPaid("a minute after the next renewal", item, price, second)
	c.advance(second.Add(billing.RenewalGrace))
	c.look("after the charge failed", billing.StatusPastDue, billing.InvoiceFailed)

	// S31: writing the invoice off makes the subscription active again, without a payment.
	unpaid, _ := c.raw()["latest_invoice"].(string)
	s.call("POST", "/v1/invoices/"+unpaid+"/mark_uncollectible")
	item = c.look("after the invoice was written off", billing.StatusActive, billing.InvoiceFailed)
	c.wantPaid("after the invoice was written off", item, price, second)
}

// A switch to the annual price is settled first, and grants nothing if it cannot be.
func TestSandboxSwitch(t *testing.T) {
	s := newSandbox(t)
	monthly, annual := s.setting("PRICE"), s.setting("PRICE_ANNUAL")

	c := s.subscribe(monthly)
	c.switchTo(annual)
	item := c.look("after the switch", billing.StatusActive, billing.InvoicePaid)
	c.wantPaid("after the switch", item, annual, item.PeriodEnd)

	c = s.subscribe(monthly)
	c.decline()
	c.switchTo(annual)
	list, err := c.provider.Subscriptions(t.Context(), c.customer)
	if err != nil || len(list.Items) != 1 || len(list.Items[0].Items) != 1 {
		t.Fatalf("after the failed switch: %+v, %v", list, err)
	}
	t.Logf("after the failed switch: %+v", list.Items[0])
	if got := list.Items[0]; got.Items[0].Paid.PriceID == annual || got.LatestInvoice == billing.InvoicePaid {
		t.Errorf("after the failed switch: %+v counts as paid", got)
	}

	// The credit is for the new period, which nobody has paid for yet.
	c = s.subscribe(monthly)
	first := c.look("at the start", billing.StatusActive, billing.InvoicePaid).PeriodEnd
	c.advance(first.Add(time.Minute))
	c.switchTo(annual)
	if list, err = c.provider.Subscriptions(t.Context(), c.customer); err != nil || len(list.Items) != 1 || len(list.Items[0].Items) != 1 {
		t.Fatalf("after a switch before the renewal was charged: %+v, %v", list, err)
	}
	t.Logf("after a switch before the renewal was charged: %+v", list.Items[0])
	c.wantPaid("after a switch before the renewal was charged", list.Items[0].Items[0], monthly, first)
}

// A switch credits the rest of the old price even if nobody has paid for it, and Stripe settles
// later invoices with what is left of the credit. The customer pays for one year here, and the card
// is refused from then on. So nothing after that year may count as paid. If this fails, the open
// question in docs/adr/008-proof-of-payment.md is a defect.
func TestSandboxCarriedCredit(t *testing.T) {
	for name, charged := range map[string]bool{
		"before the renewal is charged": false, // what a customer can do in the Portal
		"after the charge failed":       true,  // only with the API or the Dashboard: S34
	} {
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			c := s.subscribe(s.setting("PRICE_ANNUAL"))
			year := c.look("at the start", billing.StatusActive, billing.InvoicePaid).PeriodEnd
			check := func(when string) {
				t.Helper()
				c.ledger(when)
				list, err := c.provider.Subscriptions(t.Context(), c.customer)
				if err != nil || !list.Complete {
					t.Fatalf("%s: %+v, %v", when, list, err)
				}
				t.Logf("%s: %+v", when, list.Items)
				for _, found := range list.Items {
					for _, item := range found.Items {
						if item.Paid.Through.After(year) {
							t.Errorf("%s: %+v counts as paid, and the last payment was for the time until %s", when, item.Paid, year)
						}
					}
				}
			}

			c.decline()
			c.advance(year.Add(time.Minute))
			if charged {
				c.advance(year.Add(billing.RenewalGrace))
				c.look("after the charge failed", billing.StatusPastDue, billing.InvoiceFailed)
			}
			c.switchTo(s.setting("PRICE"))
			check("after the switch")
			c.advance(year.Add(2 * billing.RenewalGrace))
			check("after the renewal's invoice was due")
			c.advance(year.AddDate(0, 1, 1)) // the monthly price is due again
			check("a month later")
			t.Logf("Stripe settled %d invoices without any money", c.ledger("at the end"))
		})
	}
}

// ledger logs the customer's credit and invoices. It returns how many invoices for a renewal were
// settled without any money.
func (c *subscriber) ledger(when string) int {
	c.t.Helper()
	c.t.Logf("%s: the customer's balance is %v", when, c.call("GET", "/v1/customers/"+c.customer)["balance"])
	settled := 0
	list, _ := c.call("GET", "/v1/invoices?limit=100&customer="+c.customer)["data"].([]any)
	for _, entry := range list {
		invoice := object(entry.(map[string]any))
		c.t.Logf("%s: invoice %s (%v) is %v: total %v, paid %v, balance %v to %v", when, invoice.id(), invoice["billing_reason"],
			invoice["status"], invoice["total"], invoice["amount_paid"], invoice["starting_balance"], invoice["ending_balance"])
		if total, _ := invoice["total"].(float64); total > 0 && invoice["status"] == "paid" && invoice["amount_paid"] == 0.0 {
			settled++
		}
	}
	return settled
}

// remove deletes an object after the test's context has ended.
func (s *sandbox) remove(path string) {
	r, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, stripeAPI()+path, nil)
	if err != nil {
		s.t.Error(err)
		return
	}
	r.SetBasicAuth(s.key, "")
	response, err := http.DefaultClient.Do(r)
	if err == nil && response.StatusCode != http.StatusOK {
		err = errors.New(response.Status)
	}
	if err != nil {
		s.t.Errorf("delete %s: %v", path, err)
		return
	}
	_ = response.Body.Close()
}
