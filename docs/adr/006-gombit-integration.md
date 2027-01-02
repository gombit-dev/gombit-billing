# ADR-006: Gombit integration and operator commands

## Status

**Proposed**, 2027-01-01 (BIL-06). It implements TDD §7 and the commands of §8 with
Gombit v0.12.0, and adds the operator actions that [ADR-004](004-durable-checkout.md) and
[ADR-005](005-webhooks-and-reconciliation.md) left out.

## Context

An application should get working billing from a few lines, without Gombit knowing about
Billing. The lines that are easy to forget are the dangerous ones: the path that must not
be sanitized, the check of who may manage a subscription, and the shutdown order.

## Decisions

**Composition is explicit.** `gombit.Open` reads the settings, `Billing.Option` goes into
`framework.New`, and `Billing.Mount` adds the routes, the webhook and the background work.
`Mount` fails if the option is missing or was made for another API prefix, if the
application has no authentication, or if it does not say whose billing a user works with.
Nothing is global, and nothing registers itself.

**`BILLING_PROVIDER` has no default.** It is `stripe` or `none`. A typo or a lost variable
stops the application instead of quietly giving everyone the default plan. `Open` names
every missing setting at once and never prints a value. It asks neither the database nor
Stripe, so an outage does not keep the application from starting.

**With `none` the routes stay.** Everyone has the default plan, no offer is listed, and
checkout and Portal answer 503. The API contract, and so the generated client, is the same
in every environment. The webhook is not mounted.

**The application maps a user to a subject.** `SubjectFunc` gets the signed-in user and
the action, `view` or `manage`, on every request. It is required, and `ByUser` covers the
simple case. Billing has no opinion about teams or roles.

**The browser sends an offer key and a request key, and nothing else.** Any other field is
a 422. Return addresses come from `BILLING_PUBLIC_BASE_URL` and paths in the code.

**The answer's code says what to do.** Gombit's error format stays as it is. A refused
checkout is a 409 with `checkout_open`, `checkout_closed`, `already_subscribed`,
`billing_review` or `conflict`. A missing feature is a 403 with `plan_required`. An
unknown state is a 503 and never the free plan. `gombit.Error` gives the application's own
handlers the same answers.

**A subject can start 10 checkouts or Portal visits a minute**, counted in the
application's cache. Without a working cache they are not limited, as with Gombit's own
limits: a customer can still pay while Redis is away.

**Limits are enforced with `EntitlementsTx`.** Gombit's SQLite pool has one connection, so
asking Billing inside a transaction would wait for itself. The application changes a
counter row first, which makes the user's other requests wait, and then compares. The
example shows it. Billing still counts nothing.

**Background work runs wherever the application runs**, in the web process and in
`worker`. Leases make that safe. When the application stops, Billing stores the result of
what it was doing before the database is closed, if the hook that closes the database was
added before `Mount`. A database problem or a missing activation is logged and does not
stop the start.

**Operators get `gombit billing …`, and no HTTP route.** Who can run it can already read
the database and the keys. Every change is recorded with an actor. No command grants
access: reconciling, retrying and releasing only make Billing ask Stripe again.

| Command | Does |
| --- | --- |
| `doctor [--online]` | checks settings, tables, activation and work that needs a look; fails if there is a problem |
| `activate`, `deactivate` | compares this configuration with Stripe and allows it to sell, or ends that |
| `suspend-sales`, `resume-sales` | stops all new sales, whatever the version and configuration ([ADR-007](007-operations.md)) |
| `reconcile --subject kind:id` | asks Stripe for a subject's current state |
| `subjects` | lists subjects that are quarantined, failing, lapsed or without a confirmed payment |
| `events list`, `events retry <id>` | shows events, and processes a dead one again |
| `operations list`, `inspect <id>`, `release <id>` | shows and ends quarantines |

**Releasing asks Stripe first.** A checkout is closed only if nothing the customer could
still pay for exists, so that there cannot be two subscriptions. A customer is looked up
by its operation: one is linked, none is created again, and several are refused until an
operator has deleted the others.

**One Go module.** Go leaves modules out that the imported packages do not need. An
application that uses Billing without Gombit links 7 modules, as before.

## Database

Nothing changes. Operator actions are rows in `billing_audit`.

## Consequences

- `framework.WithRouter` is not supported: Gombit applies the exemption for the webhook
  only to its own router.
- The routes accept Gombit's cookie or Bearer session, whichever the application uses. An
  application with its own sign-in calls `Service` from its own handlers.
- Gombit's command `contract app` does not know about Billing's settings.
- The list of models is written by hand in two places of a Gombit application. `doctor` and
  the start report a missing table or column, and the example has a test for its lists.
- The actor of a command is whatever the caller says. It is a note, not a proof.
