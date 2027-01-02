# ADR-008: Proof of payment

## Status

**Proposed**, 2027-01-01, after a review of v0.1. The renewal grace and its conditions were
decided by the maintainer. This replaces what [ADR-001](001-v0.1-baseline.md) (points 4 and 8)
and [ADR-005](005-webhooks-and-reconciliation.md) said about renewals.

## Context

Billing used to grant a plan until the subscription's period end, as long as Stripe called the
subscription `active`. Neither proves a payment:

- Stripe starts a period first and charges about an hour later (S26).
- A subscription is `active` again after its invoice was marked as uncollectible (S31).
- The period and the price of an item change with a switch, whether its invoice was paid or not.

The rule behind everything else is: **never charge a customer without granting what was bought,
and never grant a paid plan without evidence of a payment.**

## Decisions

**A paid invoice is the evidence, and nothing else.** For an active subscription, the adapter
reads its invoices with the status `paid`, the newest first. The line for the subscription's
price says which price was paid, and until when: `SubscriptionItem.Paid`. Credits, and fees that
somebody added by hand, do not count. `Access.PaidThrough` is that time, or the end of the
subscription if that is earlier. Only a paid invoice moves it forward.

**The status can still take a plan away.** `past_due`, `unpaid`, paused, a trial, a payment
method other than a card and everything else in TDD §6.3 deny access as before, even if an
earlier period is paid.

**The plan is the one that was paid for.** After a switch, Stripe shows the new price at once.
As long as the subscription is `active` and the invoice of the switch is not paid, the customer
keeps the old plan until its paid period ends, and does not get the new one. That period is the
one that was paid: after a failed switch from a year to a month, the rest of the year still counts,
although the item's period is a month now. If Stripe makes the subscription `past_due`, the
customer has the default plan.

**The invoice of a switch proves only the difference.** It credits the rest of the old price, which
Stripe has invoiced and not necessarily received. So it counts only if an earlier paid invoice
covers the credited time. Otherwise somebody could switch in the hour before a renewal is charged,
pay a few cents or nothing, and have the whole period. What was paid before still counts then, and
the new plan starts when the missing invoice is paid too.

**No evidence is a reason of its own.** `payment_unconfirmed` means that Stripe calls the
subscription active and shows no payment for it. The customer has the default plan, and
`doctor` reports it, because somebody may have to look at the invoice.

### The exception: a renewal has three hours

Strictly applied, the rule would take the plan away from every paying customer for about an
hour in every period. So there is one exception. It is an authorization for a short time, and
not a payment: `Access.GraceUntil` is separate from `PaidThrough` and never changes it. While it
counts, the reason is `renewal_pending`. All of these conditions have to hold:

1. The period before is verified as paid, and the new one follows it directly.
2. It is a renewal of the same price. A first purchase and a switch never have a grace.
3. Nothing speaks against the payment. If Stripe reports that it failed, the grace ends with
   that reconciliation, which the webhook `invoice.payment_failed` starts.
4. The customer has a card. Whoever removes it keeps the period that is paid, and has no grace
   after it.
5. It ends three hours after the paid period, whatever happens. The time is counted from
   `PaidThrough`, so neither a failed reconciliation nor a successful one moves it.
6. It does not go beyond the end of a subscription that is scheduled to end.

It cannot be configured. Three hours are Stripe's hour plus room for its retries and for a lost
webhook.

**The grace is decided before it starts.** A reconciliation during the paid period already
stores `GraceUntil`, so that the plan does not depend on Stripe answering in the seconds after
the period ends. Billing looks again 10 seconds after the end, and then at least every 15
minutes until the invoice is paid, has failed, or the grace is over.

## Database

`billing_access` gets `grace_until`. Existing rows have none, which is the strict rule, until
the next reconciliation.

## Open question: credit for time that nobody has paid for

If a switch costs less than it credits, Stripe keeps the rest as the customer's balance and settles
later invoices with it. It also credits time whose invoice is still unpaid (S34). Such a later
invoice is `paid` and contains no credit, so **Billing would count it as evidence**, although no
money has come in.

The way we know for a customer to get there is a switch to a cheaper price in the hour before a
renewal is charged. The Portal does not offer a switch once the charge has failed, but somebody
with access to the Dashboard or the API can make one. Whether the credit is left for a later invoice
in the first case is not documented: Stripe may use it for the unpaid renewal first.
`TestSandboxCarriedCredit` tries both with the real Stripe.

Until that has run, this is a possibility and not a known defect, and v0.1 does not keep a ledger
of its own because of it. If the first case fails, v0.1.0 waits for a fix. If only the second one
does, the maintainer decides whether a warning in the operations guide is enough.

## Consequences

- A restricted key needs to read **invoices**. `activate` and `doctor --online` try it.
- An active subscription costs one more request to Stripe each time it is looked at, and more if
  the newest invoices are not for the subscription itself.
- Stripe's Dashboard can delay the finalization of invoices up to three days. **Leave it at
  about an hour.** With more than three, every customer has the default plan between the grace
  and the payment.
- If a payment fails without a webhook, the plan lasts until the next look, 15 minutes later at
  most, and never longer than the grace.
- A refund does not end a plan, because the invoice stays paid. End the subscription as well.
- An invoice that was marked as paid by hand, or that a credit or a discount brought to zero,
  counts as paid. That is the merchant's decision.
- The evidence depends on how Stripe writes invoice lines (S31, S32). stripe-mock confirms the
  requests and not these facts: [the first sandbox run](../release.md#what-the-first-sandbox-run-has-to-settle)
  has to. If a line looks different, Billing finds no evidence and grants nothing.
