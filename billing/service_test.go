package billing_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
)

// activationStore is the part of a Store that activation and the Portal use.
type activationStore struct {
	billing.Store // panics on anything else
	namespace     billing.Namespace
	offers        []billing.OfferBinding
	checks        []billing.ActivationCheck
	customers     map[billing.SubjectRef]string
	err           error
	saveErr       error // only of SaveOffers
}

func (s *activationStore) Namespace() billing.Namespace { return s.namespace }

func (*activationStore) Sales(context.Context) (billing.SalesState, error) {
	return billing.SalesState{}, nil
}

func (s *activationStore) OfferBindings(context.Context) ([]billing.OfferBinding, error) {
	return s.offers, s.err
}

func (s *activationStore) SaveOffers(_ context.Context, bindings *billing.Bindings) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.offers = nil
	for _, offer := range bindings.Catalog().Offers() {
		if id, ok := bindings.PriceID(offer.Key); ok {
			s.offers = append(s.offers, billing.OfferBinding{Offer: offer.Key, PriceID: id})
		}
	}
	return s.err
}

func (s *activationStore) RecordActivation(_ context.Context, check billing.ActivationCheck) error {
	s.checks = append(s.checks, check)
	return s.err
}

func (s *activationStore) Activated(_ context.Context, fingerprint string) (bool, error) {
	for i := len(s.checks) - 1; i >= 0; i-- {
		if s.checks[i].Fingerprint == fingerprint {
			return s.checks[i].Verified, s.err
		}
	}
	return false, s.err
}

func (s *activationStore) Customer(_ context.Context, subject billing.SubjectRef) (string, error) {
	if id, ok := s.customers[subject]; ok {
		return id, s.err
	}
	return "", billing.ErrNotFound
}

type fixture struct {
	store    *activationStore
	provider *billingtest.Provider
	clock    *billingtest.Clock
	config   billing.Config
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{store: &activationStore{namespace: namespace}, clock: billingtest.NewClock(observedAt)}
	f.provider = billingtest.NewProvider(f.clock)
	f.provider.SetSetup(validSetup())
	f.config = billing.Config{
		Bindings: mustBindings(t), Provider: f.provider, Store: f.store, Clock: f.clock,
		PortalReturnURL:    "https://app.example/billing",
		CheckoutSuccessURL: "https://app.example/done", CheckoutCancelURL: "https://app.example/plans",
	}
	return f
}

func (f *fixture) service(t *testing.T) *billing.Service {
	t.Helper()
	service, err := billing.New(f.config)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return service
}

func TestNew_RefusesIncompleteConfig(t *testing.T) {
	for name, change := range map[string]func(*billing.Config){
		"bindings":    func(c *billing.Config) { c.Bindings = nil },
		"provider":    func(c *billing.Config) { c.Provider = nil },
		"store":       func(c *billing.Config) { c.Store = nil },
		"return URL":  func(c *billing.Config) { c.PortalReturnURL = "http://app.example" },
		"success URL": func(c *billing.Config) { c.CheckoutSuccessURL = "" },
		"cancel URL":  func(c *billing.Config) { c.CheckoutCancelURL = "/plans" },
	} {
		config := newFixture(t).config
		change(&config)
		if service, err := billing.New(config); service != nil || !errors.Is(err, billing.ErrUnconfigured) {
			t.Errorf("%s: New = %v, %v, want ErrUnconfigured", name, service, err)
		}
	}
}

func TestActivate(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	service := f.service(t)
	if err := service.CheckActivation(ctx); !errors.Is(err, billing.ErrNotActivated) {
		t.Fatalf("before activation: %v, want ErrNotActivated", err)
	}
	if calls := f.provider.Calls(billingtest.OpInspect); calls != 0 {
		t.Fatalf("starting asked the provider %d times", calls)
	}
	if err := service.Activate(ctx, "operator:7"); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if err := service.CheckActivation(ctx); err != nil {
		t.Errorf("after activation: %v", err)
	}
	if len(f.store.offers) != 4 || len(f.store.checks) != 1 {
		t.Fatalf("stored %d offers and %d checks, want 4 and 1", len(f.store.offers), len(f.store.checks))
	}
	check := f.store.checks[0]
	if calls := f.provider.Calls(billingtest.OpInspect); calls != 1 {
		t.Errorf("activation asked the provider %d times", calls)
	}
	if !check.Verified || check.Actor != "operator:7" || !check.CheckedAt.Equal(observedAt) {
		t.Errorf("check = %+v", check)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(check.Fingerprint) {
		t.Errorf("fingerprint = %q", check.Fingerprint)
	}
	// Another process with the same configuration is activated too.
	if err := f.service(t).CheckActivation(ctx); err != nil {
		t.Errorf("another process: %v", err)
	}
}

func TestActivate_MismatchBlocksTheConfiguration(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	service := f.service(t)
	if err := service.Activate(ctx, "operator:7"); err != nil {
		t.Fatal(err)
	}
	offers := len(f.store.offers)
	setup := validSetup()
	setup.Prices[1].AmountMinor = 2900
	f.provider.SetSetup(setup)
	if err := service.Activate(ctx, "operator:7"); !errors.Is(err, billing.ErrSetupMismatch) {
		t.Fatalf("Activate = %v, want ErrSetupMismatch", err)
	}
	if err := service.CheckActivation(ctx); !errors.Is(err, billing.ErrNotActivated) {
		t.Errorf("after a failed check: %v, want ErrNotActivated", err)
	}
	if len(f.store.offers) != offers {
		t.Errorf("a failed check changed the stored offers: %v", f.store.offers)
	}
}

func TestActivate_OutageChangesNothing(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	service := f.service(t)
	if err := service.Activate(ctx, "operator:7"); err != nil {
		t.Fatal(err)
	}
	f.provider.Fail(billingtest.OpInspect, billingtest.Fault{Kind: billing.ProviderUnavailable})
	if err := service.Activate(ctx, "operator:7"); !errors.Is(err, billing.ErrUnavailable) {
		t.Fatalf("Activate = %v, want ErrUnavailable", err)
	}
	if err := service.CheckActivation(ctx); err != nil || len(f.store.checks) != 1 {
		t.Errorf("an outage ended the activation: %v, %d checks", err, len(f.store.checks))
	}
}

// slowProvider takes a minute to answer.
type slowProvider struct {
	*billingtest.Provider
	clock *billingtest.Clock
}

func (p slowProvider) Inspect(ctx context.Context, ids []string) (billing.ProviderSetup, error) {
	defer p.clock.Advance(time.Minute)
	return p.Provider.Inspect(ctx, ids)
}

// The answer can be as old as the question, so a check that took longer must not
// outrank one that started later.
func TestActivate_IsDatedBeforeAsking(t *testing.T) {
	f := newFixture(t)
	f.config.Provider = slowProvider{f.provider, f.clock}
	if err := f.service(t).Activate(context.Background(), "operator:7"); err != nil {
		t.Fatal(err)
	}
	if got := f.store.checks[0].CheckedAt; !got.Equal(observedAt) {
		t.Errorf("checked at %v, want %v", got, observedAt)
	}
}

// Subscribers of an offer that was sold before need its price to keep their access.
func TestActivate_RefusesToForgetASoldOffer(t *testing.T) {
	f := newFixture(t)
	f.store.offers = []billing.OfferBinding{{Offer: "pro-weekly-usd-v0", PriceID: "price_week"}}
	err := f.service(t).Activate(context.Background(), "operator:7")
	if got := problemsOf(t, err); len(got) != 1 || got[0] != "missing_binding pro-weekly-usd-v0" {
		t.Errorf("problems = %v", got)
	}
}

func TestActivation_IsBoundToTheConfiguration(t *testing.T) {
	ctx := context.Background()
	rebind := func(t *testing.T, ns billing.Namespace, catalog string, annual string) *billing.Bindings {
		t.Helper()
		parsed, err := billing.ParseCatalog([]byte(catalog))
		if err != nil {
			t.Fatal(err)
		}
		bindings, err := billing.NewBindings(ns, parsed, []billing.OfferBinding{
			{Offer: "pro-monthly-usd-v1", PriceID: "price_month_v1"}, {Offer: "pro-monthly-usd-v2", PriceID: "price_month_v2"},
			{Offer: "pro-annual-usd-v1", PriceID: annual}, {Offer: "legacy-monthly-usd-v1", PriceID: "price_legacy"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return bindings
	}
	other := namespace
	other.Account = "acct_2"
	amount := strings.Replace(validCatalog, `"amount_minor": 19000,`, `"amount_minor": 20000,`, 1)
	label := strings.Replace(validCatalog, `"label": "Pro"`, `"label": "Professional"`, 1)
	feature := strings.Replace(validCatalog, `"projects": 100`, `"projects": 200`, 1)
	legacy := `{"key": "legacy-monthly-usd-v1", "plan": "legacy", "amount_minor": 900,
     "currency": "USD", "interval": "month", "price_ref": "BILLING_PRICE_LEGACY", "archived": true}`
	order := strings.Replace(strings.Replace(validCatalog, ",\n    "+legacy, "", 1), `"offers": [`, `"offers": [`+legacy+",", 1)
	for _, text := range []string{amount, label, feature, order} {
		if text == validCatalog {
			t.Fatal("a replacement did nothing")
		}
	}
	for name, test := range map[string]struct {
		change func(*fixture)
		valid  bool
	}{
		"nothing":    {func(f *fixture) { f.config.Bindings = rebind(t, namespace, validCatalog, "price_year") }, true},
		"label":      {func(f *fixture) { f.config.Bindings = rebind(t, namespace, label, "price_year") }, true},
		"limit":      {func(f *fixture) { f.config.Bindings = rebind(t, namespace, feature, "price_year") }, true},
		"order":      {func(f *fixture) { f.config.Bindings = rebind(t, namespace, order, "price_year") }, true},
		"return URL": {func(f *fixture) { f.config.PortalReturnURL = "https://app.example/other" }, true},
		"price":      {func(f *fixture) { f.config.Bindings = rebind(t, namespace, validCatalog, "price_2") }, false},
		"amount":     {func(f *fixture) { f.config.Bindings = rebind(t, namespace, amount, "price_year") }, false},
		"account": {func(f *fixture) {
			f.config.Bindings, f.store.namespace = rebind(t, other, validCatalog, "price_year"), other
		}, false},
		"key or Portal setting": {func(f *fixture) { f.provider.SetFingerprint("rotated") }, false},
	} {
		f := newFixture(t)
		if err := f.service(t).Activate(ctx, "operator:7"); err != nil {
			t.Fatal(err)
		}
		test.change(f)
		err := f.service(t).CheckActivation(ctx)
		if (err == nil) != test.valid || err != nil && !errors.Is(err, billing.ErrNotActivated) {
			t.Errorf("changed %s: CheckActivation = %v, want activated = %t", name, err, test.valid)
		}
	}
}

func TestActivation_StoreFailureIsNotAnAnswer(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.store.err = fmt.Errorf("%w: test", billing.ErrUnavailable)
	if err := f.service(t).Activate(ctx, "operator:7"); !errors.Is(err, billing.ErrUnavailable) {
		t.Errorf("Activate = %v, want ErrUnavailable", err)
	}
	if err := f.service(t).CheckActivation(ctx); !errors.Is(err, billing.ErrUnavailable) || errors.Is(err, billing.ErrNotActivated) {
		t.Errorf("CheckActivation = %v, want only ErrUnavailable", err)
	}

	// An offer that could not be recorded must not be sold.
	f = newFixture(t)
	f.store.saveErr = fmt.Errorf("%w: test", billing.ErrConflict)
	if err := f.service(t).Activate(ctx, "operator:7"); !errors.Is(err, billing.ErrConflict) || len(f.store.checks) != 0 {
		t.Errorf("offers were not saved: Activate = %v, %d checks, want ErrConflict and none", err, len(f.store.checks))
	}
}

func TestPortal(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	customer, err := f.provider.CreateCustomer(ctx, billing.CustomerRequest{Operation: "op_1"})
	if err != nil {
		t.Fatal(err)
	}
	subject := billing.SubjectRef{Kind: "user", ID: "42"}
	f.store.customers = map[billing.SubjectRef]string{subject: customer.ID}
	service := f.service(t)

	_, err = service.Portal(ctx, subject)
	if !errors.Is(err, billing.ErrNotActivated) || f.provider.Calls(billingtest.OpCreatePortal) != 0 {
		t.Errorf("before activation: %v, %d calls", err, f.provider.Calls(billingtest.OpCreatePortal))
	}
	if err := service.Activate(ctx, "operator:7"); err != nil {
		t.Fatal(err)
	}
	portal, err := service.Portal(ctx, subject)
	if err != nil || portal.URL != "https://provider.invalid/portal/"+customer.ID {
		t.Errorf("Portal = %+v, %v", portal, err)
	}
	if got := f.provider.PortalRequests(); len(got) != 1 || got[0].ReturnURL != "https://app.example/billing" {
		t.Errorf("requests = %+v, want the configured return URL", got)
	}
	if _, err := service.Portal(ctx, billing.SubjectRef{Kind: "user", ID: "43"}); !errors.Is(err, billing.ErrNotFound) {
		t.Errorf("subject without a customer: %v, want ErrNotFound", err)
	}
	if _, err := service.Portal(ctx, billing.SubjectRef{Kind: "user"}); !errors.Is(err, billing.ErrInvalidSubject) {
		t.Errorf("malformed subject: %v, want ErrInvalidSubject", err)
	}
	f.provider.Fail(billingtest.OpCreatePortal, billingtest.Fault{Kind: billing.ProviderUnavailable})
	if _, err := service.Portal(ctx, subject); !errors.Is(err, billing.ErrUnavailable) {
		t.Errorf("outage: %v, want ErrUnavailable", err)
	}
}
