package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/stripe/stripe-go/v87"

	"github.com/gombit-dev/gombit-billing/billing"
)

// Inspect implements billing.Provider. It only reads. A restricted key needs read
// access to the account, invoices, prices, products, and Portal and payment method settings.
func (p *Provider) Inspect(ctx context.Context, priceIDs []string) (billing.ProviderSetup, error) {
	c := call{name: "Inspect"}
	account, err := p.client.V1Accounts.Retrieve(ctx, nil)
	if err != nil {
		return billing.ProviderSetup{}, c.failed(err)
	}
	// An account does not tell its mode. New compared the key's, and every object
	// below is compared too.
	setup := billing.ProviderSetup{Account: account.ID, Mode: p.mode}
	for _, id := range priceIDs {
		price, found, err := p.price(ctx, c, id)
		if err != nil {
			return billing.ProviderSetup{}, err
		}
		if found {
			setup.Prices = append(setup.Prices, price)
		}
	}
	if setup.Portal, err = p.portal(ctx, c); err != nil {
		return billing.ProviderSetup{}, err
	}
	// A key that may not read invoices could sell, and would never see a payment.
	params := &stripe.InvoiceListParams{}
	params.Limit = stripe.Int64(1)
	if err := p.client.V1Invoices.List(ctx, params).Err(); err != nil {
		return billing.ProviderSetup{}, c.failed(err)
	}
	return setup, nil
}

func notFound(err error) bool {
	var failure *billing.ProviderError
	return errors.As(err, &failure) && failure.Kind == billing.ProviderNotFound
}

func (p *Provider) price(ctx context.Context, c call, id string) (billing.ProviderPrice, bool, error) {
	if !billing.ValidProviderID(id) {
		return billing.ProviderPrice{}, false, c.invalid("invalid_id")
	}
	params := &stripe.PriceRetrieveParams{}
	params.AddExpand("product")
	params.AddExpand("currency_options")
	price, err := p.client.V1Prices.Retrieve(ctx, id, params)
	if err != nil {
		if err = c.failed(err); notFound(err) {
			err = nil
		}
		return billing.ProviderPrice{}, false, err
	}
	if price.ID != id {
		return billing.ProviderPrice{}, false, c.unknown("unexpected_answer")
	}
	if err := p.sameMode(c, price.Livemode); err != nil {
		return billing.ProviderPrice{}, false, err
	}

	result := billing.ProviderPrice{
		ID: id, Active: price.Active && price.Product != nil && price.Product.Active,
		Currency: billing.Currency(strings.ToUpper(string(price.Currency))),
	}
	unsupported := func(code string, is bool) {
		if is {
			result.Unsupported = append(result.Unsupported, code)
		}
	}
	unsupported("type", price.Type != stripe.PriceTypeRecurring || price.Recurring == nil)
	if r := price.Recurring; r != nil {
		result.Interval = billing.Interval(r.Interval)
		unsupported("interval_count", r.IntervalCount != 1)
		unsupported("usage_type", r.UsageType != stripe.PriceRecurringUsageTypeLicensed)
	}
	unsupported("billing_scheme", price.BillingScheme != stripe.PriceBillingSchemePerUnit)
	unsupported("custom_unit_amount", price.CustomUnitAmount != nil)
	unsupported("transform_quantity", price.TransformQuantity != nil)
	unsupported("unit_amount_decimal", !price.UnitAmountDecimal.IsInteger())
	// Checkout picks one of these by the customer's location.
	unsupported("currency_options", len(price.CurrencyOptions) > 1)
	amount, ok := isoAmount(result.Currency, price.UnitAmount)
	result.AmountMinor = amount
	unsupported("currency", !ok)
	return result, true, nil
}

func (p *Provider) portal(ctx context.Context, c call) (billing.ProviderPortal, error) {
	params := &stripe.BillingPortalConfigurationRetrieveParams{}
	params.AddExpand("features.subscription_update.products") // left out otherwise
	config, err := p.client.V1BillingPortalConfigurations.Retrieve(ctx, p.portalID, params)
	if err != nil {
		if err = c.failed(err); notFound(err) {
			err = nil
		}
		return billing.ProviderPortal{}, err
	}
	if config.ID != p.portalID || config.Features == nil {
		return billing.ProviderPortal{}, c.unknown("unexpected_answer")
	}
	if err := p.sameMode(c, config.Livemode); err != nil {
		return billing.ProviderPortal{}, err
	}

	features := config.Features
	result := billing.ProviderPortal{Active: config.Active}
	unsupported := func(code string, is bool) {
		if is && !slices.Contains(result.Unsupported, code) {
			result.Unsupported = append(result.Unsupported, code)
		}
	}
	if cancel := features.SubscriptionCancel; cancel != nil {
		result.CancelAtPeriodEnd = cancel.Enabled &&
			cancel.Mode == stripe.BillingPortalConfigurationFeaturesSubscriptionCancelModeAtPeriodEnd
	}
	if update := features.SubscriptionUpdate; update != nil && update.Enabled {
		for _, allowed := range update.DefaultAllowedUpdates {
			unsupported("default_allowed_updates", allowed != stripe.BillingPortalConfigurationFeaturesSubscriptionUpdateDefaultAllowedUpdatePrice)
		}
		// Access follows the switch at once, so the difference has to be paid at once.
		unsupported("proration_behavior",
			update.ProrationBehavior != stripe.BillingPortalConfigurationFeaturesSubscriptionUpdateProrationBehaviorAlwaysInvoice)
		unsupported("trial_update_behavior",
			update.TrialUpdateBehavior == stripe.BillingPortalConfigurationFeaturesSubscriptionUpdateTrialUpdateBehaviorContinueTrial)
		unsupported("products", len(update.Products) == 0)
		for _, product := range update.Products {
			result.SwitchPrices = append(result.SwitchPrices, product.Prices...)
			unsupported("adjustable_quantity", product.AdjustableQuantity != nil && product.AdjustableQuantity.Enabled)
		}
	}
	unsupported("subscription_pause", features.SubscriptionPause != nil && features.SubscriptionPause.Enabled)
	if update := features.PaymentMethodUpdate; update != nil && update.Enabled {
		cardsOnly, err := p.cardsOnly(ctx, c, update.PaymentMethodConfiguration)
		if err != nil {
			return billing.ProviderPortal{}, err
		}
		unsupported("payment_method_update", !cardsOnly)
	}
	return result, nil
}

// cardsOnly reports whether a payment method configuration offers nothing but cards,
// wallets that pay with a card included. Without a configuration the Portal uses the
// account's default, which can change at any time.
func (p *Provider) cardsOnly(ctx context.Context, c call, id string) (bool, error) {
	if !billing.ValidProviderID(id) {
		return false, nil
	}
	config, err := p.client.V1PaymentMethodConfigurations.Retrieve(ctx, id, nil)
	if err != nil {
		return false, c.failed(err)
	}
	if config.ID != id {
		return false, c.unknown("unexpected_answer")
	}
	if err := p.sameMode(c, config.Livemode); err != nil {
		return false, err
	}
	// Read from the JSON, so that a method newer than the SDK is noticed.
	var fields map[string]json.RawMessage
	if config.LastResponse == nil || json.Unmarshal(config.LastResponse.RawJSON, &fields) != nil {
		return false, c.unknown("unexpected_answer")
	}
	card := false
	for name, field := range fields {
		var method struct {
			Available bool `json:"available"`
		}
		if json.Unmarshal(field, &method) != nil || !method.Available {
			continue // not a payment method, or turned off
		}
		switch name {
		case "card":
			card = true
		case "apple_pay", "google_pay", "cartes_bancaires":
		default:
			return false, nil
		}
	}
	return card, nil
}
