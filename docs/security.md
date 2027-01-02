# Security

What Billing protects against, what it does not, and what you have to do. To report a problem,
see [SECURITY.md](../SECURITY.md).

Nobody outside of the project has audited Billing. It has not handled real money.

## What is trusted

- **Stripe**, for the current state of a customer that Billing reads with its own key. Not the
  content of an event, which only says that something changed.
- **Your application**, which says who the user is and whose billing they manage.
- **Your database and its administrators.** Whoever can write to the tables can give themselves
  a plan until the next reconciliation.
- **Operators who can run `gombit billing`.** They can already read the database and the keys.
  The `--actor` in the audit trail is what they say about themselves. `reconcile --all` is not
  recorded, since it only makes Billing ask Stripe; the changes it finds are.

The browser is not trusted. Neither is anything that reaches the webhook without a signature.

## What Billing does

| Attack or accident | What happens | Shown by |
| --- | --- | --- |
| Open the success page without paying | nothing; only Stripe's state counts | `TestSubscriptionLife`, `TestEvent_IsOnlyAHint` |
| Send a price, an amount, a customer or a return address from the browser | 422; only an offer and a request key are accepted | `TestCheckout_RefusesWhatTheBrowserMayNotDecide` |
| Ask for another user's billing | the application's `SubjectFunc` decides, on every request | `TestUsersSeeOnlyTheirOwnBilling`, `TestSubjectFunc` |
| Use a paid plan to read another user's data | the export needs the owner **and** the plan | `TestSubscriptionLife` |
| Forged, old, changed or oversized webhook | 400 or 413, and nothing is stored | `TestWebhook_Signature`, `TestWebhook_Handler` |
| Event of another account or mode | 400, and nothing is stored | `TestWebhook_Content` |
| Events twice, late or in any order | the current state is read each time | `TestEvent_Duplicates`, `TestEvents_AnyOrderConverges` |
| Two clicks, two tabs, two servers | one checkout | `TestCheckout_ConcurrentRequests` |
| A crash or a lost answer at any point | what exists is looked for before anything is created again | `TestCheckout_CrashAnywhere`, `TestProcessEvents_CrashAnywhere`, `TestCheckout_LostResponses` |
| A slow worker finishes after a faster one | its result is refused | `TestSync_SlowWorkerCannotOverwrite`, `TestApply_StaleWorkerCannotOverwrite` |
| Unpaid, paused, trial, unknown price, several subscriptions | the default plan, and a reason | `TestEvaluate_Denies`, `TestSync_StrangeSubscriptions` |
| Active without a payment: an unpaid renewal or switch, an invoice that was written off | the plan only for what a paid invoice covers, and three hours for a renewal that is being charged | `TestEvaluate_Renewal`, `TestEvaluate_Switch`, `TestEvaluate_UncollectibleInvoice`, `TestRenewal_GraceEnds` |
| The store belongs to another account, mode or application | the application does not start | `TestNew_StoreOfAnotherNamespace` |
| Another version sells while sales are suspended | nothing is created, whatever its configuration | `TestSuspendSales_EveryConfiguration`, `TestStopped_CreatesNothing` |
| A payment on a page from before sales were stopped | the plan, also without a webhook | `TestStopped_PaidCheckoutIsFound` |
| The database does not answer | 503, and never a plan | `TestEntitlements_DatabaseError`, `TestUnavailable` |
| Stripe does not answer | the stored plan for at most 24 hours | `TestSync_OutageKeepsAccessUntilItEnds` |
| More requests at once than a limit allows | the limit holds | `TestLimit_HoldsUnderConcurrency` |
| Another site sends a request with the user's cookie | 403 without a CSRF token; only the webhook's exact path is exempt | `TestCSRF` |
| Errors and logs | no secrets, no messages of Stripe, no request bodies | `TestErrors_KeepTheCodeOnly`, `TestConfig_NeverPrintsTheKey`, `TestCommand_KeepsSecretsOutOfErrors` |
| A formula in an exported name | the example puts a quote in front of it | `TestSubscriptionLife` |

## What is stored

Your user ID, Stripe's IDs, the plan, the state and the times. No name, email, address, card or
event content. Checkout and Portal links work like a password, so they are not stored or logged.

Customers enter their cards at Stripe. That reduces what you are responsible for, but it
does not make your application compliant with PCI DSS or any law.

## What you have to do

- Check who may see and manage a team's billing in `SubjectFunc`. Check the owner of every
  record as well: a plan is not a permission.
- Check the plan on the server, in every place that leads to a paid feature: routes, jobs,
  downloads, imports. Hiding a button protects nothing.
- Use a restricted key with the permissions in the [README](../README.md#stripe), one per
  environment, in a secret store. Rotate it as the [operations guide](operations.md) says.
- Keep `GOMBIT_COOKIE_SECURE=true` and HTTPS in production, and set
  `GOMBIT_HTTP_TRUSTED_PROXIES`.
- Do not register Billing's tables in an admin interface. Use the commands.
- Look at code that can read the live key before you give it the key. That includes
  generated code.
- Build with the newest patch of Go. Billing also compiles with Go 1.26.10, but the HTTP
  package of that version has known vulnerabilities, fixed in 1.26.12. Run `govulncheck`.
- Turn on two-factor authentication in Stripe. Whoever controls the account can give anyone
  a subscription.

## Known limits

- Stripe charges about an hour after a period has started. A customer whose last period is paid
  keeps the plan for up to three hours meanwhile, without evidence of the new payment
  ([ADR-008](adr/008-proof-of-payment.md)).
- If webhooks fail, a cancellation at once or a pause is noticed within 6 hours, and within 24 if
  Stripe cannot be reached either. What was paid for does not last longer because of that.
- A refund or a dispute does not end a plan. End the subscription in Stripe.
- While sales are suspended, customers can still switch plans in the Portal if its configuration
  allows that.
- The limit of 10 checkouts and Portal visits a minute is not applied while the cache is down.
- Billing notices a change of the Portal settings in Stripe only at the next
  `doctor --online` or `activate`.
- After a restore, customers from after the backup have to be handled
  [by hand](operations.md#restore-a-backup).
