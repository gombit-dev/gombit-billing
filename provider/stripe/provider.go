// Package stripe connects Billing to Stripe: hosted Checkout, the customer Portal, the
// current state of subscriptions, and the webhook that says when to look at it.
//
// The secret key belongs to one Provider. Nothing here reads or sets stripe-go's
// global key. docs/references/stripe.md lists the facts this package relies on.
package stripe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

const (
	// Name is the Namespace.Provider of this adapter.
	Name = "stripe"

	// operationKey is the metadata that links an object to the operation behind it.
	operationKey = "gombit_billing_operation"

	// requestTimeout bounds one request. Shorten it further with the context.
	requestTimeout = 20 * time.Second

	pageSize = 100
	// invoicePage is enough to find the newest payment at once.
	invoicePage = 10
	// maxPages is far more than one customer or operation can fill.
	maxPages = 20
)

// Secret is a credential that does not print itself.
type Secret string

const redacted = "[redacted]"

// String hides the secret.
func (Secret) String() string { return redacted }

// GoString hides the secret.
func (Secret) GoString() string { return redacted }

// MarshalText hides the secret.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Config selects one Stripe account and mode.
type Config struct {
	// Namespace names the account the key must belong to. Service.Activate checks it.
	Namespace billing.Namespace
	// SecretKey is a secret or restricted key of the namespace's mode.
	SecretKey Secret
	// PortalConfigurationID selects the customer Portal's settings ("bpc_…").
	PortalConfigurationID string
	// Transport replaces the HTTP transport, for tests and proxies.
	Transport http.RoundTripper
}

// Provider is a billing.Provider for one Stripe account. It is safe for concurrent
// use. It never retries by itself, because the caller has to record every attempt.
type Provider struct {
	client      *stripe.Client
	mode        billing.Mode
	portalID    string
	fingerprint string
}

var _ billing.Provider = (*Provider)(nil)

var (
	keyPattern           = regexp.MustCompile(`^[sr]k_(test|live)_[A-Za-z0-9]+$`)
	webhookSecretPattern = regexp.MustCompile(`^whsec_[A-Za-z0-9+/=_-]{16,}$`)
)

func checkNamespace(ns billing.Namespace) error {
	if err := ns.Validate(); err != nil {
		return fmt.Errorf("%w: %w", billing.ErrUnconfigured, err)
	}
	if ns.Provider != Name || !strings.HasPrefix(ns.Account, "acct_") {
		return fmt.Errorf("%w: the namespace is not a Stripe account", billing.ErrUnconfigured)
	}
	return nil
}

// New returns a Provider. It checks the form of the settings and sends nothing.
func New(config Config) (*Provider, error) {
	ns := config.Namespace
	if err := checkNamespace(ns); err != nil {
		return nil, err
	}
	key := keyPattern.FindStringSubmatch(string(config.SecretKey))
	if key == nil {
		return nil, fmt.Errorf("%w: a Stripe secret key starts with sk_ or rk_ and the mode", billing.ErrUnconfigured)
	}
	if key[1] != string(ns.Mode) {
		return nil, fmt.Errorf("%w: the Stripe key is not for %s mode", billing.ErrUnconfigured, ns.Mode)
	}
	if !strings.HasPrefix(config.PortalConfigurationID, "bpc_") || !billing.ValidProviderID(config.PortalConfigurationID) {
		return nil, fmt.Errorf("%w: a Stripe Portal configuration ID starts with bpc_", billing.ErrUnconfigured)
	}
	transport := config.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		HTTPClient: &http.Client{
			Transport: pageLimit{next: sendCheck{next: transport}}, Timeout: requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected redirect") },
		},
		// The SDK logs error messages, which can contain personal data.
		LeveledLogger:     &stripe.LeveledLogger{Level: stripe.LevelNull},
		MaxNetworkRetries: stripe.Int64(0),
		EnableTelemetry:   stripe.Bool(false),
	})
	// A secret key has far too much entropy to be guessed from its hash.
	sum := sha256.Sum256([]byte("gombit-billing stripe\n" + string(config.SecretKey) + "\n" + config.PortalConfigurationID))
	return &Provider{
		client: stripe.NewClient(string(config.SecretKey), stripe.WithBackends(backends)), mode: ns.Mode,
		portalID: config.PortalConfigurationID, fingerprint: hex.EncodeToString(sum[:]),
	}, nil
}

// Fingerprint implements billing.Provider.
func (p *Provider) Fingerprint() string { return p.fingerprint }

func modeOf(livemode bool) billing.Mode {
	if livemode {
		return billing.ModeLive
	}
	return billing.ModeTest
}
