package gombit

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/framework"
	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// The settings that Open reads. Each offer's price ID is in the variable that the catalog
// names in price_ref.
const (
	EnvProvider              = "BILLING_PROVIDER" // "stripe" or "none"
	EnvMode                  = "BILLING_MODE"     // "test" or "live"
	EnvAccount               = "BILLING_PROVIDER_ACCOUNT_ID"
	EnvPublicBaseURL         = "BILLING_PUBLIC_BASE_URL"
	EnvSecretKey             = "BILLING_STRIPE_SECRET_KEY" //nolint:gosec // the name, not the key
	EnvWebhookSecret         = "BILLING_STRIPE_WEBHOOK_SECRET"
	EnvWebhookPreviousSecret = "BILLING_STRIPE_WEBHOOK_PREVIOUS_SECRET" // only while rolling it
	EnvPortalConfiguration   = "BILLING_STRIPE_PORTAL_CONFIGURATION_ID"
)

// ProviderNone is the EnvProvider of an application that sells nothing. Everyone has the
// default plan, and nothing else has to be configured.
const ProviderNone = "none"

// Config is what an application decides in its code. The rest comes from the environment.
type Config struct {
	Catalog *billing.Catalog
	// App names the application in Billing's tables, such as "shop". Never change it once
	// there are customers.
	App string

	// Where the customer's browser goes, below BILLING_PUBLIC_BASE_URL. The defaults are
	// "/billing?checkout=done", "/billing?checkout=canceled" and "/billing".
	SuccessPath, CancelPath, PortalReturnPath string

	// Getenv replaces os.Getenv. config.Load of Gombit adds the variables of .env there.
	Getenv func(string) string
	// Provider and Clock replace Stripe's API and the system's clock, for tests.
	Provider billing.Provider
	Clock    billing.Clock
}

// Billing is a configured Billing for one application. It is safe for concurrent use.
type Billing struct {
	catalog *billing.Catalog
	clock   billing.Clock
	// These are nil and empty with ProviderNone.
	store   *gormstore.Store
	service *billing.Service
	webhook stripe.WebhookConfig

	rawPath string // what Option exempted
}

// Open reads the settings and checks their form. It asks neither the database nor Stripe
// anything, so an outage does not keep the application from starting.
func Open(db *gorm.DB, config Config) (*Billing, error) {
	if config.Catalog == nil {
		return nil, fmt.Errorf("%w: no catalog", billing.ErrUnconfigured)
	}
	if config.Getenv == nil {
		config.Getenv = os.Getenv
	}
	if config.Clock == nil {
		config.Clock = billing.SystemClock{}
	}
	b := &Billing{catalog: config.Catalog, clock: config.Clock}
	switch provider := config.Getenv(EnvProvider); provider {
	case ProviderNone:
		return b, nil
	case stripe.Name:
		if err := b.connect(db, config); err != nil {
			return nil, err
		}
		return b, nil
	default: // also if it is empty, so that nobody turns Billing off by mistake
		return nil, fmt.Errorf("%w: %s must be %q or %q", billing.ErrUnconfigured, EnvProvider, stripe.Name, ProviderNone)
	}
}

func (b *Billing) connect(db *gorm.DB, config Config) error {
	env := config.Getenv
	var wrong []error
	for _, name := range []string{
		EnvMode, EnvAccount, EnvPublicBaseURL, EnvSecretKey, EnvWebhookSecret, EnvPortalConfiguration,
	} {
		if env(name) == "" {
			wrong = append(wrong, fmt.Errorf("%w: %s is not set", billing.ErrUnconfigured, name))
		}
	}
	namespace := billing.Namespace{
		Provider: stripe.Name, Account: env(EnvAccount), Mode: billing.Mode(env(EnvMode)), App: config.App,
	}
	var prices []billing.OfferBinding
	for _, offer := range config.Catalog.Offers() {
		id := env(offer.PriceRef)
		switch {
		case billing.ValidProviderID(id):
			prices = append(prices, billing.OfferBinding{Offer: offer.Key, PriceID: id})
		case id != "":
			wrong = append(wrong, fmt.Errorf("%w: %s is not a price ID", billing.ErrUnconfigured, offer.PriceRef))
		case !offer.Archived:
			wrong = append(wrong, fmt.Errorf("%w: %s is not set", billing.ErrUnconfigured, offer.PriceRef))
		}
	}
	if wrong != nil {
		return errors.Join(wrong...) // at once, and never with a value
	}
	bindings, err := billing.NewBindings(namespace, config.Catalog, prices)
	if err != nil {
		return err
	}

	urls := [3]string{config.SuccessPath, config.CancelPath, config.PortalReturnPath}
	for i, fallback := range []string{"/billing?checkout=done", "/billing?checkout=canceled", "/billing"} {
		if urls[i] == "" {
			urls[i] = fallback
		}
		if urls[i], err = below(env(EnvPublicBaseURL), urls[i]); err != nil {
			return err
		}
	}

	// Checked even if a test replaces the provider, so that every environment has to have them.
	provider, err := stripe.New(stripe.Config{
		Namespace: namespace, SecretKey: stripe.Secret(env(EnvSecretKey)), PortalConfigurationID: env(EnvPortalConfiguration),
	})
	if err != nil {
		return err
	}
	if config.Provider == nil {
		config.Provider = provider
	}
	b.webhook = stripe.WebhookConfig{
		Namespace: namespace, Secret: stripe.Secret(env(EnvWebhookSecret)), PreviousSecret: stripe.Secret(env(EnvWebhookPreviousSecret)),
	}
	if _, err := stripe.NewWebhook(b.webhook); err != nil {
		return err
	}
	if b.store, err = gormstore.New(db, namespace, config.Clock); err != nil {
		return err
	}
	b.service, err = billing.New(billing.Config{
		Bindings: bindings, Provider: config.Provider, Store: b.store, Clock: config.Clock,
		CheckoutSuccessURL: urls[0], CheckoutCancelURL: urls[1], PortalReturnURL: urls[2],
	})
	return err
}

// below joins the public address and a path that the application chose.
func below(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", fmt.Errorf("%w: %s must be an address such as https://app.example", billing.ErrUnconfigured, EnvPublicBaseURL)
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", fmt.Errorf("%w: a return path starts with one slash", billing.ErrUnconfigured)
	}
	return strings.TrimSuffix(base, "/") + path, nil
}

// Catalog returns the application's catalog.
func (b *Billing) Catalog() *billing.Catalog { return b.catalog }

// Service returns the service behind the routes, or nil with ProviderNone.
func (b *Billing) Service() *billing.Service { return b.service }

// Entitlements returns what the subject may do now: see billing.Service.Entitlements. Do
// not call it inside a database transaction, which is what EntitlementsTx is for.
func (b *Billing) Entitlements(ctx context.Context, subject billing.SubjectRef) (billing.Entitlements, error) {
	if b.service == nil {
		return b.none(subject)
	}
	return b.service.Entitlements(ctx, subject)
}

// EntitlementsTx is Entitlements inside the application's own transaction. Use it to
// enforce a limit: lock the row that counts first, then compare, then write.
//
// Entitlements would wait there for a second database connection, and Gombit's SQLite pool
// has only one.
func (b *Billing) EntitlementsTx(tx *gorm.DB, subject billing.SubjectRef) (billing.Entitlements, error) {
	if b.service == nil {
		return b.none(subject)
	}
	access, err := b.store.AccessTx(tx, subject)
	if err != nil {
		return billing.Entitlements{}, err
	}
	return b.catalog.Entitlements(access, b.clock.Now()), nil
}

func (b *Billing) none(subject billing.SubjectRef) (billing.Entitlements, error) {
	if err := subject.Validate(); err != nil {
		return billing.Entitlements{}, err
	}
	return b.catalog.Entitlements(billing.Access{}, b.clock.Now()), nil
}

// Option lets the webhook's body through unchanged and without a CSRF token, for that one
// path. Pass it to framework.New: Mount fails without it.
func (b *Billing) Option(cfg config.Config) framework.Option {
	path := cfg.API.Prefix + webhookPath
	return func(app *framework.App) error {
		b.rawPath = path
		return framework.WithRawBodyPaths(path)(app)
	}
}
