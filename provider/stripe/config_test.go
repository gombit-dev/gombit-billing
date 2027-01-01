package stripe_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

func TestNew_RefusesUnusableConfig(t *testing.T) {
	tests := map[string]func(*stripe.Config){
		"no key":              func(c *stripe.Config) { c.SecretKey = "" },
		"publishable key":     func(c *stripe.Config) { c.SecretKey = "pk_test_abcdefghijklmnop" },
		"live key":            func(c *stripe.Config) { c.SecretKey = "sk_live_" + "abcdefghijklmnop" },
		"restricted live key": func(c *stripe.Config) { c.SecretKey = "rk_live_" + "abcdefghijklmnop" },
		"test key in live mode": func(c *stripe.Config) {
			c.Namespace.Mode = billing.ModeLive
		},
		"organization key":      func(c *stripe.Config) { c.SecretKey = "sk_org_test_abcdefghijklmnop" },
		"key with a line break": func(c *stripe.Config) { c.SecretKey = secretKey + "\n" },
		"webhook secret":        func(c *stripe.Config) { c.SecretKey = "whsec_abcdefghijklmnop" },
		"other provider":        func(c *stripe.Config) { c.Namespace.Provider = "paddle" },
		"no account":            func(c *stripe.Config) { c.Namespace.Account = "" },
		"not an account":        func(c *stripe.Config) { c.Namespace.Account = "cus_1" },
		"no Portal setting":     func(c *stripe.Config) { c.PortalConfigurationID = "" },
		"not a Portal setting":  func(c *stripe.Config) { c.PortalConfigurationID = "price_1" },
	}
	for name, change := range tests {
		c := config(nil)
		change(&c)
		provider, err := stripe.New(c)
		if provider != nil || !errors.Is(err, billing.ErrUnconfigured) {
			t.Errorf("%s: New = %v, %v, want ErrUnconfigured", name, provider, err)
		} else if strings.Contains(err.Error(), "abcdefgh") {
			t.Errorf("%s: the error repeats the key: %v", name, err)
		}
	}
	for _, key := range []stripe.Secret{secretKey, "rk_test_" + "abcdefghijklmnop"} {
		c := config(nil)
		c.SecretKey = key
		if _, err := stripe.New(c); err != nil {
			t.Errorf("New: %v", err)
		}
	}
}

func TestConfig_NeverPrintsTheKey(t *testing.T) {
	c := config(nil)
	c.Transport = nil
	provider, err := stripe.New(c)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(struct{ Key stripe.Secret }{c.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	printed := []string{string(encoded), provider.Fingerprint()}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		printed = append(printed, fmt.Sprintf(verb, c), fmt.Sprintf(verb, &c), fmt.Sprintf(verb, c.SecretKey), fmt.Sprintf(verb, provider))
	}
	for _, text := range printed {
		if strings.Contains(text, "abcdefgh") || strings.Contains(text, fmt.Sprintf("%x", "abcdefgh")) {
			t.Errorf("the key was printed: %s", text)
		}
	}
}

func TestFingerprint(t *testing.T) {
	fingerprint := func(change func(*stripe.Config)) string {
		c := config(nil)
		change(&c)
		provider, err := stripe.New(c)
		if err != nil {
			t.Fatal(err)
		}
		return provider.Fingerprint()
	}
	same := fingerprint(func(*stripe.Config) {})
	if same == "" || same != fingerprint(func(*stripe.Config) {}) {
		t.Errorf("fingerprint %q is empty or changes by itself", same)
	}
	if same == fingerprint(func(c *stripe.Config) { c.SecretKey += "x" }) {
		t.Error("a rotated key keeps the fingerprint")
	}
	if same == fingerprint(func(c *stripe.Config) { c.PortalConfigurationID = "bpc_2" }) {
		t.Error("another Portal configuration keeps the fingerprint")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Following one would repeat a request, and could send the key elsewhere.
func TestRedirectsAreNotFollowed(t *testing.T) {
	sent := 0
	provider, err := stripe.New(config(transport(func(r *http.Request) (*http.Response, error) {
		sent++
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect, Request: r, Body: http.NoBody,
			Header: http.Header{"Location": {"https://files.api.stripe.com/elsewhere"}},
		}, nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	if wantKind(t, err, billing.ProviderAmbiguous); sent != 1 {
		t.Errorf("%d requests were sent, want 1", sent)
	}
}

func TestProviderImports(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, path := range strings.Fields(string(out)) {
		allowed := false
		for _, prefix := range []string{
			"github.com/gombit-dev/gombit-billing/billing", "github.com/gombit-dev/gombit-billing/provider/stripe",
			"github.com/stripe/stripe-go/v87", "github.com/shopspring/decimal",
		} {
			allowed = allowed || strings.HasPrefix(path, prefix)
		}
		if !allowed {
			t.Errorf("imports %s", path)
		}
	}
}
