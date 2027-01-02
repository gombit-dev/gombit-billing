# Operating Billing

For whoever runs an application that uses Billing. The commands are those of the
[Gombit integration](adr/006-gombit-integration.md); without Gombit, call the function of
`billing.Service` that is named in the [last section](#without-gombit). No command grants
access or changes anything at Stripe, except for `operations release`, which can lead to a
missing customer being created.

`gombit billing …` stands for your application's own command, which contains its catalog, and
not for the `gombit` tool that you install. Build it with `go build ./cmd/gombit` and ship it with the
server: `gombit build` does not.

The SQL on this page is run by `store/gormstore/runbook_test.go` on SQLite, PostgreSQL and
MySQL.

## Before the first sale

Do all of it in a [sandbox](https://docs.stripe.com/sandboxes) first. `scripts/test-sandbox.sh`
does so for the example application.

1. In Stripe, create the products, the prices and a Portal configuration for Billing alone.
   [ADR-003](adr/003-stripe-adapter-and-activation.md) lists what the Portal may allow. Let
   customers update their payment method there, with a payment method configuration that offers
   only cards. Otherwise nobody can replace a card that has expired.
   Turn [retention offers](https://docs.stripe.com/billing/retention/rules) off. Billing cannot
   see these settings, and a discount, a pause or another price would cost the customer the plan.
   Leave the time until invoices are finalized at Stripe's default of about an hour. Billing waits
   for the payment of a renewal for [three hours](adr/008-proof-of-payment.md).
2. Create a [restricted key](https://docs.stripe.com/keys) with the permissions in the
   [README](../README.md#stripe).
3. Create the webhook endpoint with Billing's API version and events, as the README says.
   Choose the **Snapshot** payload, not Thin. If the Dashboard does not offer that API version any
   more, create the endpoint with Stripe's API, which accepts `api_version`.
   Its address is `https://<your application>/<API prefix>/billing/webhook/stripe`.
4. In Stripe's subscription settings, decide what happens after the last failed payment
   attempt. Billing ends access as soon as the subscription is `past_due`, whatever you choose.
5. Put the secrets in your host's secret store. They must not be in the repository, in a
   `VITE_…` variable or in a build argument.
6. Apply the migrations, then run `gombit billing activate` and `gombit billing doctor --online`.
7. Subscribe with a test card, and cancel in the Portal.
8. Run `gombit billing doctor` every few minutes from your monitoring. It exits with an
   error if something needs a look.

Live mode is a separate namespace: its own key, prices, Portal, webhook and activation.
Nothing is carried over from test mode. Taxes, invoices, refunds, disputes, terms and
privacy notices are between you, your customers and Stripe. Billing does not handle them.

## What to watch

`gombit billing doctor` checks all of this. `Service.Health` returns the same numbers, for
an application that exports metrics. They contain no customer, so they can be metric values
without labels.

| Sign | `Health` | Means |
| --- | --- | --- |
| oldest due work older than 5 minutes | `Due`, `DueSince` | nobody runs the background work, or it cannot keep up |
| events given up | `DeadEvents` | a failure that lasted about a day |
| quarantined operations | `QuarantinedOperations` | nobody knows whether Stripe has created something |
| quarantined subjects | `QuarantinedSubjects` | a subscription that Billing does not understand, or several |
| failing subjects | `FailingSubjects` | Stripe or the database did not answer, or refused |
| lapsed for more than 5 minutes | `LapsedSubjects` | **a paying customer may have lost the plan** |
| active without a payment | `UnconfirmedSubjects` | Stripe calls the subscription active and shows no paid invoice for it; the customer has the default plan |
| events of unknown customers | `UnlinkedEvents` | usually another application on the same Stripe account; after a restore, see [below](#restore-a-backup) |

Watch these outside of Billing too: failed deliveries of the webhook endpoint in Stripe,
and 503 answers of your application's `/billing/…` routes. Billing has no metrics endpoint
of its own, and it writes failures of the background work to the application's log.

Keep the clocks of all servers synchronized. A webhook signature is refused if it is more
than 5 minutes off, and leases are measured with the application's clock.

## When something is wrong

**Nothing can be sold.** If `doctor` says `PROBLEM sales`, somebody has suspended them; it says
who and when. If it says `PROBLEM activation`, run `gombit billing activate`:
it lists every difference to Stripe. Fix it on the side that is wrong, and repeat.

**A customer paid and still has the free plan.** Run `gombit billing reconcile --subject
user:42`. It prints the plan, the state at Stripe and the reason. If it helps, the webhook
is the problem: look at its deliveries in Stripe. A 400 there means a wrong secret, mode,
payload format or API version; the answer says which. If it prints `paused` or
`trial_unsupported`, the subscription was paused or has a trial, which Billing does not
support: end that in Stripe. `doctor` does not report these two.

If it prints `payment_unconfirmed`, Stripe shows no paid invoice for the subscription. Look at
its invoices there. If the latest one is open, the customer has to pay it. If it was written off
or voided, the customer has not paid, and the default plan is right: end the subscription, or
collect the money and mark the invoice as paid. `renewal_pending` is normal for about an hour
after a renewal.

**Subjects are failing.** `gombit billing subjects` shows the error. `unavailable` and
`rate_limited` pass by themselves. `misconfigured` means that the key is wrong or lacks a
permission. `price_not_bound` means that this version of the application does not know a price
that was sold before: put the offer back into the catalog as archived. `not_found` means
that this Stripe account does not have the customer: the key belongs to another account.

**A customer was deleted in Stripe.** That ended the subscription, and Billing gives the user
the default plan. The user cannot subscribe again, because the link to the customer stays.
To allow it, erase the user's rows as described in [Delete a user](#delete-a-user).

**A subject is quarantined.** `gombit billing subjects` shows the reason. With several
subscriptions, end the wrong one at Stripe and refund it there. With `unknown_price`, change
it at Stripe to one of your offers, or end it. `unsupported_billing` means that it is not charged to
a card, or has several items or seats. Change that in
Stripe, or cancel it at the end of the period. Then run `gombit billing reconcile --subject …`.

**A customer removed the card.** Do nothing. The plan stays until the paid period ends, and not
longer. The customer has the default plan then, until they add a card in the Portal and the
invoice is paid.

**A switch to another plan was not paid.** The customer keeps the old plan for as long as it is
paid and Stripe calls the subscription active. If it is `past_due`, they have the default plan
until the invoice is paid.

**You refunded a payment.** That does not end the plan, since the invoice stays paid. Cancel the
subscription in Stripe as well.

**An operation is quarantined.** `gombit billing operations inspect <id>` shows what is
known. In Stripe, search for the operation's ID: it is in the metadata of everything that
Billing creates, as `gombit_billing_operation`. Expire an open checkout, and delete all but
one of several customers that have no subscription. Then run `gombit billing operations release <id>`,
which checks again before it does anything.

**Events were given up.** Nobody lost anything, because the subject is tried again by
itself. After fixing the cause, run `gombit billing events retry <id>`, so that `doctor` is content.

**Stripe cannot be reached.** Do nothing. Subscribers keep their plan for up to 24 hours
after the last answer. Nobody can subscribe meanwhile.

**Sales have to stop now.** Run `gombit billing suspend-sales`. It works with the settings of any
version, and for all of them at once: also for those that are deployed or activated later. Only
`gombit billing resume-sales` ends it.

Subscribers keep their plan, and everything in the background goes on. Payment pages that
customers have already opened still work for up to 24 hours, and who pays there gets the plan:
[expire them](#expire-open-payment-pages) if that must not happen.

The Portal stays open, so that customers can cancel. If it allows switching plans, that still
works too. To stop it, turn switching off in Stripe, or close the Portal with `gombit billing
deactivate`. Customers cannot cancel in the application then, so do not leave it like that.

| | `suspend-sales` | `deactivate` |
| --- | --- | --- |
| Stops new checkouts | of every version and configuration | of the configuration it runs with |
| Stops the Portal | no | yes |
| Ends with | `resume-sales` | `activate`, which compares everything with Stripe again |
| Use it | in an emergency, after a restore | when the settings at Stripe are wrong |

### Expire open payment pages

Stopping sales does not close the pages at Stripe. Each one ends 24 hours after it was made, so
waiting for a day is enough. To do it at once, list them with the
[Stripe CLI](https://docs.stripe.com/stripe-cli), and expire each one:

```sh
stripe checkout sessions list --live -d status=open -d limit=100
stripe checkout sessions expire --live cs_live_...
```

**The list stops at 100.** Repeat both until the list is empty. If the account sells other
things as well, leave out the sessions without `gombit_billing_operation` in their metadata, and
get the next 100 with `-d starting_after=<the last ID>` until a list is empty.

## Change a price, a key or a secret

**A price.** Never change the terms or the price ID of an offer that was sold, and never remove
it: everyone who has it would lose the plan within a day, and Stripe would go on charging. Add
an offer with a new key and a new price instead:

1. Create the price in Stripe. Add the offer, mark the old one as archived, and deploy.
2. Wait until **no process of the old version is left**. It does not know the new offer and would
   give its buyers the default plan. Nothing can be sold meanwhile.
3. If the Portal allows switching plans, replace the old price with the new one in its
   configuration. The activation fails while customers can switch to an archived offer.
4. Run `gombit billing activate`. `doctor --online` tells you what is still wrong.

Subscribers of the old offer keep it and its price.

**The Stripe key.** Nobody can subscribe or open the Portal between a change of the key and
the next activation. To avoid the gap, activate before deploying, in a shell where only the
new key is different. Environment variables win over `.env`:

1. Create the new key in the same Stripe account. Keep the old one.
2. Run `gombit billing activate` with the new key in `BILLING_STRIPE_SECRET_KEY`. Both keys
   work now.
3. Deploy the new key, and delete the old one in Stripe.

If a key has leaked, delete it first and accept the gap. Another Portal configuration works the
same way. A price ID does not.

**The webhook secret.** Roll it in Stripe and let the old one live for a day. Deploy the new
one as `BILLING_STRIPE_WEBHOOK_SECRET` and the old one as
`BILLING_STRIPE_WEBHOOK_PREVIOUS_SECRET`. Remove the old one when it has ended. No
activation is needed.

**Another Stripe account** is another namespace, and everyone starts at the default plan.
Moving subscriptions between accounts is not supported.

## Upgrade

Read the [changelog](../CHANGELOG.md). Generate and review the migration, apply it before
the new version starts, and run `gombit billing doctor` afterwards. Migrations only add
things, so the old version keeps working while both run. Activate again if the changelog
says so, or if the Stripe API version has changed.

If the API version has changed, the webhook endpoint has to change as well. Create a second one
with the new version. It has its own secret: deploy that as `BILLING_STRIPE_WEBHOOK_SECRET`
and the old one as `BILLING_STRIPE_WEBHOOK_PREVIOUS_SECRET`. Each version of the application
refuses the events of the other endpoint, which Stripe shows as failed. Remove the old endpoint
and its secret when the old version is gone.

Going back to the previous version does not undo anything at Stripe, and needs no change of
the database. But **if the new version has sold an offer that the old one does not know, add that
offer to the old catalog first**, as archived. Otherwise its buyers get the default plan. The
old version then has a new configuration: take the offer's price out of the Portal's list, and run
`gombit billing activate`. Nothing can be sold until then.

## Restore a backup

Everything that happened after the backup is missing, but Stripe still has it. **The restored
database is still activated.** If the application sold something right away, customers
whom it has forgotten could pay twice.

Stop all processes of the application first, then:

1. Restore the database, and apply the migrations if the backup is older.
2. Run `gombit billing suspend-sales`.
3. Start the application. Run `gombit billing reconcile --all`, and wait until `gombit
   billing doctor` shows no due background work, and no problem but the suspended sales.
4. Find the customers that the database has forgotten. In Stripe, list the customers that were
   created after the backup, and look for each ID in `billing_customers`. Their events show up
   in `gombit billing events list` with the error `unknown_customer`.
5. [Expire every open payment page](#expire-open-payment-pages) that is newer than the backup,
   **also those of customers that the database knows**, or wait for 24 hours. Billing has
   forgotten these pages and would open a second one, and the customer could pay on both.
6. Billing cannot link a forgotten customer again. If they have a subscription, end and refund it
   in Stripe, and ask them to subscribe again. The email address that they entered at the
   checkout is in Stripe. Do this after step 5, so that nobody can subscribe meanwhile.
7. Run `gombit billing resume-sales`.

Step 6 is unpleasant. Point-in-time recovery makes it rare. Practise this once with test
mode before you go live.

Never run a copy of the production database together with the live key anywhere else. With
test settings the copy is harmless, because test mode is another namespace.

## Keep the tables small

Nothing is deleted automatically. `billing_inbox` grows with every event. An event that was
finished long ago is not needed any more: if it came again, it would only make Billing ask
Stripe once more. Keep at least 90 days, which is far longer than Stripe's retries. Times are
in microseconds, so get the cutoff with

```sh
echo "$(( ($(date +%s) - 90 * 86400) * 1000000 ))"
```

```sql
DELETE FROM billing_inbox WHERE state IN ('done', 'dead') AND completed_at < <cutoff>;
```

Keep everything else. `billing_audit`, `billing_activations` and `billing_sales_changes` are the evidence of who did
what, and `billing_operations` protects customers from a repeated request.

## Delete a user

**Deleting a user in your application does not end the subscription. Stripe keeps charging.**
So before your application deletes the user:

1. Stop the user from signing in, so that no new checkout can start. Expire an open payment
   page in Stripe, and then cancel every subscription of the customer.
2. Run `gombit billing reconcile --subject user:42`. It must end with `(ended)`. Any other
   reason means that there is still a subscription, or several, even though the plan is the
   default one. `(no_subscription)` is right only for somebody who never subscribed, and it is
   also the answer for a wrong ID.
3. If the user wants to be forgotten, delete the customer in Stripe, or ask Stripe to
   [redact](https://docs.stripe.com/privacy/redaction) it.

Billing's rows contain your user ID and Stripe's IDs, and no name, email or payment data.
Normally keep them. Never give the same user ID to somebody else, who would get the history,
and do not use an email address as the ID.

To erase the rows as well, look them up first. The namespace is `stripe/<account>/<mode>/<app>`,
as `gombit billing doctor` prints it:

```sql
SELECT s.id AS subject_id, c.customer_id
FROM billing_subjects s LEFT JOIN billing_customers c ON c.subject_id = s.id
WHERE s.namespace = '<namespace>' AND s.kind = '<kind>' AND s.external_id = '<id>';
```

Then run this in one transaction:

```sql
DELETE FROM billing_access WHERE subject_id = '<subject_id>';
DELETE FROM billing_subscriptions WHERE subject_id = '<subject_id>';
DELETE FROM billing_operations WHERE subject_id = '<subject_id>';
DELETE FROM billing_audit WHERE subject_id = '<subject_id>';
DELETE FROM billing_customers WHERE subject_id = '<subject_id>';
DELETE FROM billing_inbox WHERE namespace = '<namespace>' AND customer_id = '<customer_id>';
DELETE FROM billing_subjects WHERE id = '<subject_id>';
```

## Stop using Billing

`BILLING_PROVIDER=none` and removing the code both leave the subscriptions at Stripe alone:
customers would keep paying for the free plan. In this order:

1. Run `gombit billing suspend-sales`.
2. [Expire the open payment pages](#expire-open-payment-pages), or wait for 24 hours.
3. Cancel every subscription in Stripe, now or at the end of its period.
4. When the last one has ended, look in Stripe once more for subscriptions that are not
   canceled. Only then delete the webhook endpoint and the key, and remove Billing.

Keep the tables for as long as you have to keep records.

## Without Gombit

| Command | `billing.Service` |
| --- | --- |
| `activate`, `deactivate` | `Activate`, `Deactivate` |
| `suspend-sales`, `resume-sales` | `SuspendSales`, `ResumeSales` |
| `doctor` | `CheckActivation`, `Sales`, `Health`; `gormstore.Store.CheckSchema`; `CheckSetup` for `--online` |
| `reconcile --subject`, `--all` | `Reconcile`, `ReconcileAll` |
| `subjects` | `SubjectProblems` |
| `events list`, `retry` | `Events`, `RetryEvent` |
| `operations list`, `inspect`, `release` | `Operations`, `Operation`, `Release` |
