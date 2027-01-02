# ADR-007: Operations

## Status

**Proposed**, 2027-01-01 (BIL-07). It implements the rest of TDD §8 and adds what the
[operations guide](../operations.md) needed.

## Context

The TDD asks to reconcile before enabling checkout after a restore. That was not possible: a
restored database is activated, and nothing could close sales. Besides, a subject without a
current subscription is not looked at any more ([ADR-005](005-webhooks-and-reconciliation.md)),
so somebody who subscribed after the backup kept the free plan.

## Decisions

**`Deactivate` closes sales and the Portal.** It is a failed check of the configuration, so it
needs no new table or state. It counts even if the clock of the machine is behind the one that
activated. `Activate` returns `ErrNotActivated` if its own result does not count.

**`SuspendSales` stops the sales of the whole namespace.** `Deactivate` is not enough in an
emergency: another version of the application, with other offers or another key, has an
activation of its own, and a deployment or an `activate` opens sales again. A suspension is
independent of both. It is a row in `billing_sales_changes`. Every change adds one with the next
revision, and the latest revision counts, so that two operators cannot overwrite each other and
no clock has a say. Every process reads it before a checkout, and once more right before it
creates something. If the database does not answer, nothing is sold. Only `ResumeSales` ends it.

It changes nothing for subscribers: entitlements, webhooks, reconciliation and the recovery of
open checkouts go on. The Portal stays open, since customers must be able to cancel. They can
also switch plans there if its configuration allows that. `Deactivate` closes it.

**`ReconcileAll` makes every customer due.** The background work does the rest at its usual
pace. It records no actor, because it changes nothing by itself.

**Nobody links a customer again.** A restore can forget a customer, and only the email address
at Stripe says who it was. That is no proof, so Billing has no command for it. The guide says
what to do by hand.

**A deleted customer has no subscriptions.** The adapter believes this only if Stripe returns
the customer as deleted.

**Interrupted checkouts count as due work** in `Health`, like events and subjects. They are looked
at while sales are stopped too, so old ones mean that nobody does the work.

**Nothing is deleted automatically.** The guide has the SQL for old events, with 90 days as the
TDD proposes, and for erasing a subject. A test runs the SQL of the guide on every database.

**Numbers instead of metrics.** `Health` has no labels and names no customer, and `doctor` exits
with an error. An application that has a metrics system exports the numbers itself.

**The sandbox test is separate from CI.** `scripts/test-sandbox.sh` and the workflow that
somebody starts by hand fail without a key, so a green run has talked to Stripe. The steps of
the subscription are the same code that runs with the scripted Stripe in every CI run.

## Database

A tenth table, `billing_sales_changes`.

## Consequences

- The Portal is closed while the configuration is not activated. Customers cannot cancel in the application then.
- Payment pages that are already open work for up to 24 hours. Billing never expires them. The
  guide says when an operator has to. Who pays on one gets the plan.
- Between two versions of an application, only the newer one knows a new offer. Activate when
  the older one is gone, and keep the offer in the catalog when going back.
