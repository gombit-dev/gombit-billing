# ADR-005: Webhooks and reconciliation

## Status

**Proposed**, 2027-01-01 (BIL-05). It implements TDD §6.2 and §6.3 on top of the leases
of [ADR-002](002-sql-store.md), and decides the renewal gap that
[ADR-001](001-v0.1-baseline.md) left open.

## Context

Stripe says that something changed by calling a webhook: out of order, more than once,
or not at all (S11). A process can die at any point between that call and the stored
access. None of this may grant access that was not paid for, or keep access that ended.

## Decisions

**An event is only a hint.** The webhook verifies the signature, stores the IDs in the
inbox, and answers. It reads nothing else from the payload. Processing an event means
reading all of the customer's subscriptions from Stripe as they are now. So neither the
order of events nor their age matters, and there is nothing to compare timestamps for.

**There is one way to change access.** Webhook events, the periodic reconciliation and
`Service.Reconcile` all run the same code: claim the subject, ask Stripe, decide, and
apply. The access, the audit entry and the finished event are one transaction that
checks both leases. A worker that was too slow writes nothing.

**What the webhook answers.** 200 after the event is stored, if it was stored before,
or if Billing has no use for it. 400 if the signature, the content, the API version, the
mode or the account is wrong, and 413 if the body is larger than 1 MiB. 503 if the
database does not answer, so that Stripe delivers it again. Only 200 after storing leaves
a row. The answer says why, because Stripe shows it to the account's owner. It never
repeats the SDK's message, which can describe the signing secret.

**One-time purchases are ignored, not refused.** An account may sell other things. A
checkout that is not for a subscription or has no customer, and an invoice without a
subscription, are acknowledged without a row.

**Every subscriber is looked at every 4.5 to 6 hours**, at a time that stays the same for
each one. A subject without a current subscription is not looked at any more: it needs a
checkout first. A checkout that turns out to be paid makes the subject due in the
transaction that stores this, so a crash in between loses nothing. Open checkouts are
looked at after a minute, then less and less often up to once an hour. A payment is found
this way even if no webhook ever arrives.

**A renewal is followed closely.** Billing looks 10 seconds after the end of the paid period. It
waits another 10 seconds and then doubles the wait each time, up to 15 minutes, until it sees
the payment or its failure. A webhook is usually earlier. The plan stays for up to three hours
meanwhile, under the conditions of [ADR-008](008-proof-of-payment.md). After that, or if they do
not hold, the subject has the default plan with the reason `period_elapsed`. Applications should
not delete anything when a plan ends.

**Failures are tried again, and access stays as it was.** It ends by itself at most 24
hours after the last answer. A subject is retried after one minute, doubling to one hour,
plus up to a quarter, for as long as it takes. An event is retried the same way and given
up after 30 attempts, which is about a day. That loses nothing, since its subject is still
being retried. Waiting for another worker counts as neither a failure nor a reason to give
up. A rate limit ends the round and pauses this process for a minute.

**An event of an unknown customer is given up after 6 attempts**, about half an hour. The
link is stored before a checkout can be paid, so the customer is almost certainly not
Billing's. Nothing in the event is used to create a link.

**A process with the wrong catalog does not revoke access.** If a price is unknown, but
this database has recorded it as sold, the decision is refused as `ErrSetupMismatch`. This
happens when an old and a new version run side by side during a deployment. A price that
was never sold is quarantined as before.

**Reconciliation does not need an activated configuration.** Changing a key must not end
everyone's access a day later. A key of another account finds no customer, which is an
error and not "no subscription". `RecoverOperations` does not need it either: it looks at
what exists, and creates nothing ([ADR-004](004-durable-checkout.md)).

**`Service.Run` does all of it in the application's process**, in any number of them. It
looks for work every 5 seconds, or at once while it finds full batches without failures.
The inbox is a table, so there is no queue, no Redis and no scheduler. When its context
ends, it gives up the call in progress, stores the result, and returns. An interrupted
subject or event is not counted as failed.

## Database

`billing_subjects` gets `sync_failures` and `sync_error`, both with a default, so the
migration is additive. `Apply` and `ReleaseSubject` leave `next_sync_at` alone if a
checkout has changed it since the claim.

## Consequences

- Access appears a few seconds after the payment, and not when the customer comes back
  from the payment page. Show that page as "being confirmed".
- If webhooks stop arriving, a cancellation or a failed payment is noticed within 6 hours.
  If Stripe cannot be reached either, within 24.
- Stripe moves a subscription to its next period first and charges about an hour later
  (S26). `active` is therefore no evidence of a payment ([ADR-008](008-proof-of-payment.md)).
- One process works on one item at a time. That limits how hard it can press Stripe, and
  means that thousands of renewals in one hour need several processes or some patience.
- If two applications share a Stripe account, each one receives the other's events and
  ends up with dead events of unknown customers. They are harmless, but an alarm on dead
  events should leave out the code `unknown_customer`.
- `billing events` lists events and retries dead ones ([ADR-006](006-gombit-integration.md)).
  `billing reconcile` does the same for a subject.
- A customer that Stripe does not find is an error, not the end of the subscription, because a
  key of another account gives the same answer. The access ends within 24 hours, and the
  subject is retried once an hour. Since BIL-07 the adapter then asks for the customer itself:
  Stripe says so if it was deleted, and that does end the subscription.
- Nothing is deleted automatically. [ADR-007](007-operations.md) decides on retention.
