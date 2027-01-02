# Stripe facts this library relies on

Read on 2026-12-31 and 2027-01-01 from docs.stripe.com and from the stripe-go v87.3.0 source
(API version `2026-12-16.endive`). Recheck every row when either pin changes.
No Stripe API call was made to confirm them yet. `scripts/test-sandbox.sh` does that for the
most important ones.

| # | Fact | Source | Consequence here |
| --- | --- | --- | --- |
| S1 | The billing period end is on the subscription **item** (`SubscriptionItem.CurrentPeriodEnd`). `Subscription` has no such field. | stripe-go `subscriptionitem.go`, `subscription.go` | `SubscriptionItem.PeriodEnd` in the domain; exactly one item is supported. |
| S2 | Pausing collection (`pause_collection`) leaves the status unchanged, so the subscription stays `active` while nothing is charged. | [Pause payment collection](https://docs.stripe.com/billing/subscriptions/pause-payment), `Subscription.PauseCollection` | `CollectionPaused` is its own fact, and denies access. |
| S3 | `active` does not mean every invoice is paid. By default the latest non-void invoice decides the status. | [Subscription overview](https://docs.stripe.com/billing/subscriptions/overview) | The status never proves a payment ([ADR-008](../adr/008-proof-of-payment.md)). |
| S4 | With `collection_method=send_invoice`, a subscription is `active` before its first invoice is paid. | same page | Only automatic collection is eligible. |
| S5 | With delayed payment methods, a subscription can be `active` while the payment is still processing. | same page | Only cards are eligible. |
| S6 | Cancellation is either `cancel_at_period_end` or a `cancel_at` timestamp. | [Cancel subscriptions](https://docs.stripe.com/billing/subscriptions/cancel) | Access ends at the earlier of the period end and `cancel_at`. |
| S7 | The v1 API replays the first response for an idempotency key, **including a 500**. Validation errors and concurrent-request conflicts are not stored. | [Idempotent requests](https://docs.stripe.com/api/idempotent_requests) | Retrying with the original key can never turn a stored 500 into a success: BIL-04 must recover by lookup, then quarantine. |
| S8 | Keys are removed once they are at least 24 hours old; a reused key is then a new request. Keys hold up to 255 characters. | same page | Never write with an old key after the window. `OperationID` is at most 64 characters. |
| S9 | stripe-go adds a random idempotency key when the caller sets none, retries twice by default and has an 80 s HTTP timeout. | stripe-go `stripe.go` | The adapter must always set the key, the retry count and a shorter timeout. |
| S10 | Search is eventually consistent (normally under a minute), is not for read-after-write, and is unavailable to businesses in India. List calls are not delayed. | [Search](https://docs.stripe.com/search) | An empty customer search is not proof of absence. Checkout sessions are recovered with a list filtered by customer. |
| S11 | Events can arrive out of order and more than once; `created` must not be used for ordering. Live deliveries are retried for up to three days. | [Webhooks](https://docs.stripe.com/webhooks) | Events only trigger a fetch of current state. |
| S12 | After a signing secret is rolled, the old one can stay active for up to 7 days, with one signature per secret. The SDK's default tolerance is 300 s. | same page, stripe-go `webhook/client.go` | `WebhookConfig.PreviousSecret`. The tolerance stays at 300 s. |
| S13 | `webhook.ConstructEvent` rejects an event from another API release train. | stripe-go `webhook/client.go` | The webhook endpoint must be created with the pinned API version. |
| S14 | `Account` has no `livemode`; `Balance` has one. It is also false in a sandbox. | stripe-go `account.go`, `balance.go` | `doctor` cannot read the mode from the account object. |
| S15 | Card amounts hold at most 12 digits. ISK and UGX have no minor unit in ISO 4217, but Stripe wants them multiplied by 100. | [Currencies](https://docs.stripe.com/currencies) | `MaxAmountMinor`; the catalog uses ISO 4217 units and the adapter converts. |
| S16 | Creating a Checkout session has no `payment_method_types` any more. `allowed_payment_method_types` filters the methods that are enabled in the account. | stripe-go `checkout_session.go`, stripe-mock | Sent as `card` only. Cards must be enabled in the account. |
| S17 | Checkout can offer Link next to cards even if only `card` is allowed, unless `wallet_options[link][display]` is `never`. | [Link with Checkout](https://docs.stripe.com/payments/link/checkout-link) | Always sent. |
| S18 | Adaptive Pricing and promotion codes follow the account's settings if a session does not set them. | [Adaptive Pricing](https://docs.stripe.com/payments/currencies/localize-prices/adaptive-pricing), stripe-go | Both are sent as false. |
| S19 | A price with several `currency_options` is charged in the one that fits the customer's location. | stripe-go `price.go` | Activation refuses such a price. |
| S20 | 409 means that another request with the key is still running. Retrying a key with other parameters fails, although the first request may have worked. The outcome of a 500 is unknown. | [Advanced error handling](https://docs.stripe.com/error-low-level) | All of them are "ambiguous" for a write. |
| S21 | The next invoice is charged to the subscription's default payment method, then its legacy source, then the customer's invoice default. | stripe-go `subscription.go` | Only the first one that is set decides. It must be a card, and a legacy source counts as unknown. |
| S22 | `SubscriptionItem.CurrentTrial` is set while an item is in a trial offer. The subscription itself stays `active`. | stripe-go `subscriptionitem.go`, trial offers documentation | Reported as `InTrial`, which denies paid access. |
| S23 | The Portal's `products` are left out unless they are expanded. Without its own payment method configuration it uses the account's default one. | stripe-go `billingportal_configuration.go` | The adapter expands them, and activation needs an explicit configuration. |
| S24 | ISK and UGX have two decimals at Stripe and none in ISO 4217; MGA is the other way round. No currency with three decimals is listed for cards. | [Currencies](https://docs.stripe.com/currencies) | `provider/stripe/currency.go`. |
| S25 | Keys start with `sk_` or `rk_` and the mode. Organization keys (`sk_org_`) need more headers. | [API keys](https://docs.stripe.com/keys) | The prefix is checked at the start, and `livemode` on every object. Organization keys are refused. |
| S26 | A renewal creates a draft invoice, and Stripe finalizes and charges it after about an hour. A subscription is `past_due` once the payment of the latest finalized invoice has failed or was not attempted, which covers a customer without a payment method. | [Subscription invoices](https://docs.stripe.com/billing/invoices/subscription), [Subscription statuses](https://docs.stripe.com/billing/subscriptions/overview#subscription-statuses), [Subscription webhooks](https://docs.stripe.com/billing/subscriptions/webhooks) | The plan needs a paid invoice. A renewal has a grace of three hours ([ADR-008](../adr/008-proof-of-payment.md)). |
| S27 | `Event.account` is set for events of connected accounts, and `context` names the account an event has to be fetched with. | stripe-go `event.go` | An event that names another account is refused. |
| S28 | The SDK's error for a wrong signature can contain the end of the signing secret. An event is only returned with an error if its API version is the problem. | stripe-go `webhooks.go` | The adapter has its own errors. |
| S29 | Deleting a customer cancels its subscriptions at once. The customer can still be retrieved, with `deleted` set. | [Delete a customer](https://docs.stripe.com/api/customers/delete) | The adapter reports no subscriptions then. |
| S30 | A subscription or an invoice can belong to an account (`customer_account`) instead of a customer. | stripe-go `subscription.go`, `invoice.go` | Not Billing's: the webhook ignores such events. |
| S31 | After an invoice is marked as uncollectible, the subscription can be `active` again, although nobody has paid. | [Subscription overview](https://docs.stripe.com/billing/subscriptions/overview) | Only invoices with the status `paid` are evidence. |
| S32 | Each invoice line has a `period`, `pricing.price_details.price` and a `parent` that names the subscription: `subscription_item_details`, or `invoice_item_details` with `proration` for a switch in the classic billing mode. An invoice contains only its first lines. A credit has a negative amount, and is given for invoiced time whether it was paid or not. | stripe-go `invoicelineitem.go`, [Prorations](https://docs.stripe.com/billing/subscriptions/prorations) | `provider/stripe/paid.go` reads the paid price and period from them. |
| S33 | The time until a renewal's invoice is finalized can be set in the Dashboard, up to three days. | [Subscription invoices](https://docs.stripe.com/billing/invoices/subscription) | The operations guide says to leave it at about an hour. |
| S34 | A proration assumes that earlier invoices will be paid, so a switch can credit time that nobody has paid for. The customer's balance is applied to the next invoice that is finalized. In the redesigned Portal, customers cannot switch a `past_due` or `unpaid` subscription while it has an invoice they can pay there. | [Prorations](https://docs.stripe.com/billing/subscriptions/prorations), [Customer balance](https://docs.stripe.com/billing/customer/balance), [Customer portal](https://docs.stripe.com/customer-management) | The invoice of a switch needs an earlier payment. A later invoice that the balance settles is an open question in ADR-008. |

Whether the Portal cancels with `cancel_at_period_end` or `cancel_at` depends on the
subscription's billing mode. The adapter reports both and the policy handles both.

Not confirmed without an account: how long after the end of a period a subscription shows
the next one, that Stripe applies these settings as documented, and which permissions a
restricted key needs for each call, and what Stripe answers if the subscriptions of a deleted
customer are listed.

Currency codes come from the ISO 4217 list published by
[SIX](https://www.six-group.com/en/products-services/financial-information/data-standards.html)
(list one, published 2026-09-17).
