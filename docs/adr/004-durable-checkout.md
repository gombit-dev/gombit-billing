# ADR-004: Durable checkout

## Status

**Proposed**, 2027-01-01 (BIL-04). It implements TDD §6.1 on top of the operations of
[ADR-002](002-sql-store.md) and the error kinds of
[ADR-003](003-stripe-adapter-and-activation.md).

## Context

Starting a checkout writes to two systems that share no transaction: the database and
Stripe. A process can die between them, an answer can get lost, and a user can click
twice. None of this may create a second subscription, or lose a customer.

## Decisions

**One worker takes an operation as far as it gets.** `Service.Checkout` and
`Service.RecoverOperations` run the same code: claim the operation, look at what exists
at the provider, create what is missing, store the result. A crash leaves the operation
due, and whoever claims it next continues. No provider call happens inside a
transaction.

**The URL is returned only after it is stored.** So a checkout that Billing does not
know about has an address that nobody has seen, and nobody can pay for it.

**Every checkout looks before it creates again.** After an attempt that may have
reached Stripe, the next one lists the customer's checkouts first. That list does not
lag (S10). One match is taken over, several are quarantined, and a failed lookup is not
an empty one. Customers can only be searched, and the search lags. So a customer is
requested again with the same key first, which returns the first one, and searched for
only if that does not help.

**An operation ID is sent again for 23 hours and never after.** Stripe remembers keys
for at least 24 hours (S8). The time counts from the first attempt that may have reached
Stripe. An attempt that certainly created nothing (an outage before sending, a rate
limit, a wrong key) does not start it: the worker stores it as `Unsent`. Without that
distinction, an outage of a day would quarantine everyone who clicked during it.

**What stays unknown is quarantined.** This happens if the 23 hours are over and
nothing is found, or if there are several matches. It also happens if Stripe does not
know a stored checkout any more, or if the customer belongs to another subject. The
subject cannot start another checkout until an operator has looked at it.

**Existing subscriptions are checked at the provider, just before creating.** Any
subscription that has not ended blocks a new one, including an unpaid or paused one.
The stored access is not enough, because it can be older than a payment.

**There is one customer operation per subject.** Its request key is always the same, and
it never fails for good: a rejection is tried again later. A rejected checkout does fail,
which makes room for the next request.

**Work in the background backs off** from one minute to one hour, plus up to a quarter.
A rate limit ends the round. A checkout that never reached Stripe is given up after 24
hours.

**While sales are stopped, recovery looks and does not create.** Without an activated
configuration, or while sales are suspended, `Checkout` is refused. `RecoverOperations` goes on,
because a customer can have paid on a page that was opened before, and the webhook can get lost.
Only the two calls that create something check first, right before they are made:

| | Not activated | Suspended |
| --- | --- | --- |
| Create a customer or a checkout | no | no |
| Create a Portal session | no | yes, so that customers can cancel |
| Look at an existing checkout or customer | yes | yes |
| Reconcile a subscription | yes | yes |
| Receive and process events | yes | yes |

An operation that would have to create something waits with the code `not_activated` or
`sales_suspended`. That is not a failure, and is not reported as one.

**An operation is leased for two minutes, and its calls end after 100 seconds.** The
result is stored even if the user has closed the page in the meantime.

## What the caller sees

| Situation | Result |
| --- | --- |
| Same key, or another key for the same offer | the open checkout |
| Another offer while a checkout is open | `ErrCheckoutOpen` with the open checkout |
| Same key for another offer | `ErrConflict` |
| Outage, lost answer, or another request is working on it | `ErrUnavailable`; repeat with the same key |
| The checkout of this key was paid, expired or failed | `ErrCheckoutClosed`; use a new key |
| A subscription exists | `ErrAlreadySubscribed`; open the Portal |
| Sales are suspended, or the configuration is not activated | `ErrSalesSuspended`, `ErrNotActivated` |
| Quarantined | `ErrQuarantined` |

A rejection or a wrong configuration comes back as the `ProviderError` itself.

## Consequences

- After a crash the user waits up to two minutes, until the lease ends.
- A stored 500 from Stripe blocks the subject for 23 hours, and then until an operator
  acts. The TDD asks for this. The command is `billing operations release`
  ([ADR-006](006-gombit-integration.md)).
- Changing the offer means waiting until the open checkout expires, up to 24 hours.
  Billing does not expire it early.
- `Service.Run` calls `RecoverOperations` since BIL-05. If nobody runs it, an operation
  continues with the subject's next request.
- A paid checkout does not change access. It asks for a reconciliation, which reads the
  subscription ([ADR-005](005-webhooks-and-reconciliation.md)).
- An unknown outcome can pass its 23 hours while sales are stopped. It is quarantined then if
  nothing is found.
- A call that was on its way when sales were stopped can still succeed. The checkout is found,
  and can be paid.
- If the configured URLs change, Stripe refuses a key it has already seen with the old
  ones. The checkout is found by its operation then. If it does not exist, the operation
  ends in quarantine.
