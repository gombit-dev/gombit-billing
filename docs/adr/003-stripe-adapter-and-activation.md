# ADR-003: Stripe adapter and activation

## Status

**Proposed**, 2027-01-01 (BIL-03). It implements the provider side of TDD §4, §6.1
and §6.4. The Stripe facts behind it are in
[references/stripe.md](../references/stripe.md).

## Context

A catalog says what an offer costs, and a price ID points to what Stripe charges.
Nothing keeps the two equal. The Portal can also do things that Billing would answer
by ending access, such as switching to an unknown price. This has to be found before
customers pay, but without asking Stripe at every start.

## Decisions

### Activation

**An operator activates a configuration; the application only looks it up.**
`Service.Activate` reads the account, the prices and the Portal settings, compares
them with the catalog and records the result. `New` and `CheckActivation` never ask
Stripe, so an outage there does not stop a deployment. Activation only reads from
Stripe.

**The record belongs to a fingerprint.** That is a hash of the namespace, every
offer's terms and price ID, the secret key and the Portal configuration ID. If one of
them changes, the new configuration is not activated. Instances with the old one keep
working during a deployment. Labels, features, limits and the order of offers are not
part of it, because Stripe does not know them.

**The latest check counts.** A difference from Stripe is recorded as a failed check
and ends the activation. An outage records nothing, because it proves nothing. A check
is dated before Stripe is asked, and a failure wins over a success of the same time.
Checks are only added, so the table also says who activated what and when.

**Without activation, paid actions stop.** `Portal` and `Checkout` return
`ErrNotActivated`. Access that customers already have does not change.

**Activation is about one configuration, and not a switch for sales.** Ending it does not reach
another version of the application that is activated by itself. `Service.SuspendSales` does
([ADR-007](007-operations.md)). Both have to allow a sale.

**What was sold before is followed up in any case.** Without activation nothing is created at
Stripe, but open checkouts are still looked at ([ADR-004](004-durable-checkout.md)).

**A sold offer cannot be forgotten.** Activation fails if an offer that was recorded
before is missing from the catalog or has another price, because its subscribers would
lose access.

Activation describes one moment. Somebody can change the Portal in the Stripe
Dashboard the next minute, and Billing notices at the next activation. The access
policy still refuses a subscription it does not understand.

### What the Portal may allow

| Setting | Required | Otherwise |
| --- | --- | --- |
| Cancellation | on, at the end of the period | customers could not leave, or would lose what they paid for |
| Switching plans | off, or only to prices of offers on sale | access would end after a switch to an unknown price |
| Proration | `always_invoice` | the difference would be charged later or never, and the new plan starts when it is paid |
| Quantity, promotion codes, pausing, keeping a trial | off | the policy gives Free to such subscriptions, or the price is not the offer's |
| Payment method update | off, or with a payment method configuration that offers only cards | a customer could switch to a method that Billing does not accept. If it is off, nobody can replace an expired card, so turn it on |

Stripe's retention offers are not part of this configuration, so Billing cannot check them.
The [operations guide](../operations.md#before-the-first-sale) says to keep them off.

Apple Pay, Google Pay and Cartes Bancaires count as cards. Link does not. A payment
method that this version does not know is refused.

### Errors say whether something may have happened

| Result | Writes | Reads |
| --- | --- | --- |
| No connection, and nothing was sent | unavailable | unavailable |
| No answer, 5xx, 409, 424, an answer that makes no sense | ambiguous | unavailable |
| Key reused with other parameters | ambiguous | – |
| 429 | rate limited | rate limited |
| 401, 403 | misconfigured | misconfigured |
| An object of the other mode | ambiguous | misconfigured |
| 404 | rejected | not found |
| Other 4xx | rejected | rejected |

A failed connection alone does not prove that nothing was sent. Go's HTTP client repeats a
request with an idempotency key by itself if an old connection breaks, so the adapter also looks
whether anything was written.

A reused key is ambiguous because the first request may have succeeded. Errors keep
Stripe's code and never its message.

**A lookup is complete or an error.** An answer that is not a list, or a list of more
than 20 pages, fails. A caller that took it for "nothing found" would create the
object a second time.

### The client

Each `Provider` has its own client. stripe-go's global key is neither read nor set.
The SDK's retries, telemetry and logging are off: the caller has to record every
attempt, and the SDK logs messages that can contain personal data. Redirects are not
followed. A request ends after 20 seconds.

**Checkout sends the settings that would otherwise follow the account**: cards only,
Link hidden, no local currencies, no promotion codes, and a payment method is always
collected. Managed Payments is not among them: whether it needs to be turned off is
[still open](../release.md#what-the-first-sandbox-run-has-to-settle).

**Amounts convert through an explicit table** of the currencies Stripe lists. An
unknown currency, or an amount that has no exact ISO 4217 value, fails activation.

## Differences from the TDD

- The TDD puts the catalog hash and the verification state on `billing_offers`. They
  are in a table of their own, `billing_activations`: a check covers the account and
  the Portal too, and two versions of an application can run at once.
- `billing activate` and `billing doctor` came with BIL-06
  ([ADR-006](006-gombit-integration.md)).

## Consequences

- **Rotating the Stripe key needs a new activation**, as the TDD asks. Until then
  customers cannot open the Portal through the application, and so cannot cancel
  there. Activate right after a deployment that changes one of these settings. The
  link that Stripe offers for its own Portal login is not affected.
- Activation also reads one invoice, because the evidence of payments needs that permission
  ([ADR-008](008-proof-of-payment.md)).
- The Portal settings apply to every subscription it shows. Use a separate Portal
  configuration for Billing.
- A repeated Checkout request must send the same URLs. If the configured URLs change
  in between, Stripe refuses the key, and the session has to be looked up
  ([ADR-004](004-durable-checkout.md)).
- stripe-mock checks the form of requests, not Stripe's behaviour. A real sandbox run
  is still needed before a release ([how](../release.md)).
