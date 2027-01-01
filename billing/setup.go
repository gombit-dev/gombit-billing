package billing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ProviderSetup is how the merchant's account at the provider is configured. Leave
// out what the provider does not confirm: Bindings.Verify then reports it.
type ProviderSetup struct {
	Account string // the account that the credentials belong to
	Mode    Mode
	Prices  []ProviderPrice // the requested ones that exist
	Portal  ProviderPortal
}

// ProviderPrice is a price at the provider, in the terms of an Offer.
type ProviderPrice struct {
	ID          string
	Active      bool // can be bought
	AmountMinor int64
	Currency    Currency
	Interval    Interval
	// Unsupported names what makes this something else than one flat amount per
	// interval, in short codes such as "usage_type".
	Unsupported []string
}

// ProviderPortal is what customers can do on the provider's management page.
type ProviderPortal struct {
	Active            bool
	CancelAtPeriodEnd bool     // customers can cancel, and keep what they paid for
	SwitchPrices      []string // the prices they can switch to
	// Unsupported names the settings that Billing cannot honour, in short codes.
	Unsupported []string
}

// Verify compares the provider's configuration with the catalog. The error is a
// *ValidationError for ErrSetupMismatch that lists every difference.
//
// Archived offers must still have their original terms, but may be inactive.
func (b *Bindings) Verify(setup ProviderSetup) error {
	var found problems
	if setup.Account != b.namespace.Account {
		found.add(CodeAccountMismatch, "account", "the credentials belong to another account")
	}
	if setup.Mode != b.namespace.Mode {
		found.add(CodeModeMismatch, "mode", fmt.Sprintf("the provider is not in %s mode", b.namespace.Mode))
	}
	for _, offer := range b.catalog.offers {
		if id, ok := b.prices[offer.Key]; ok {
			verifyPrice(&found, offer, id, setup.Prices)
		}
	}
	b.verifyPortal(&found, setup.Portal)
	return found.err(ErrSetupMismatch)
}

func verifyPrice(found *problems, offer Offer, id string, prices []ProviderPrice) {
	path := string(offer.Key)
	i := slices.IndexFunc(prices, func(p ProviderPrice) bool { return p.ID == id })
	if i < 0 {
		found.add(CodePriceNotFound, path, "its price does not exist in this account and mode")
		return
	}
	price := prices[i]
	if !price.Active && !offer.Archived {
		found.add(CodePriceInactive, path, "its price or product is not active")
	}
	if len(price.Unsupported) > 0 {
		found.add(CodeUnsupportedPrice, path, "its price is not one flat amount per interval: "+strings.Join(price.Unsupported, ", "))
	}
	if price.AmountMinor != offer.AmountMinor {
		found.add(CodePriceMismatch, path+".amount_minor", fmt.Sprintf("is %d, but the price is %d", offer.AmountMinor, price.AmountMinor))
	}
	if price.Currency != offer.Currency {
		found.add(CodePriceMismatch, path+".currency", fmt.Sprintf("is %q, but the price is in %q", offer.Currency, price.Currency))
	}
	if price.Interval != offer.Interval {
		found.add(CodePriceMismatch, path+".interval", fmt.Sprintf("is %q, but the price is per %q", offer.Interval, price.Interval))
	}
}

func (b *Bindings) verifyPortal(found *problems, portal ProviderPortal) {
	if !portal.Active {
		found.add(CodePortalInactive, "portal", "the configuration does not exist or is not active")
		return
	}
	if !portal.CancelAtPeriodEnd {
		found.add(CodeUnsupportedPortal, "portal.cancellation", "customers must be able to cancel at the end of the period")
	}
	for _, id := range portal.SwitchPrices {
		offer, ok := b.OfferForPrice(id)
		switch {
		case !ok:
			found.add(CodeUnsupportedPortal, "portal.prices", "customers can switch to a price that no offer uses")
		case offer.Archived:
			found.add(CodeUnsupportedPortal, "portal.prices", fmt.Sprintf("customers can switch to the archived offer %q", offer.Key))
		}
	}
	if len(portal.Unsupported) > 0 {
		found.add(CodeUnsupportedPortal, "portal", "unsupported settings: "+strings.Join(portal.Unsupported, ", "))
	}
}

// ActivationCheck is the result of comparing one configuration with the provider.
type ActivationCheck struct {
	Fingerprint string // of the configuration that was checked
	Verified    bool
	CheckedAt   time.Time // just before the provider was asked
	Actor       string    // who asked for it; empty means "system"
}

// verificationVersion changes when Verify becomes stricter, which makes operators
// activate again.
const verificationVersion = 1

// fingerprint identifies everything that Verify depends on. Labels, features and
// limits are left out: the provider knows nothing about them.
func (b *Bindings) fingerprint(provider string) string {
	type offer struct {
		Offer
		PriceID string
	}
	content := struct {
		Version   int
		Namespace Namespace
		Provider  string
		Offers    []offer
	}{Version: verificationVersion, Namespace: b.namespace, Provider: provider}
	for _, o := range b.catalog.offers {
		content.Offers = append(content.Offers, offer{Offer: o, PriceID: b.prices[o.Key]})
	}
	slices.SortFunc(content.Offers, func(a, b offer) int { return strings.Compare(string(a.Key), string(b.Key)) })
	encoded, err := json.Marshal(content)
	if err != nil {
		panic(err) // strings, numbers and booleans always encode
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

const maxURLLength = 2048

// ValidateReturnURL reports whether the provider may send a customer's browser back
// to raw. It must be an absolute https URL. In test mode, http to this computer is
// fine too. Take the URL from the configuration, never from a request.
func ValidateReturnURL(raw string, mode Mode) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxURLLength || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("%w: a return URL must be absolute and without credentials", ErrUnconfigured)
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme == "https" || u.Scheme == "http" && local && mode == ModeTest {
		return nil
	}
	return fmt.Errorf("%w: a return URL must use https", ErrUnconfigured)
}
