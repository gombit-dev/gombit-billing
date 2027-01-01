# Gombit Billing — technical design document

**Status:** Proposed for implementation · **Date:** 2026-12-31  
**Repository:** `github.com/gombit-dev/gombit-billing` · **License:** MIT (existing)  
**Initial release target:** v0.1.0, Stripe-backed subscription SaaS  
**Companion:** `gombit-saas-integration-roadmap.md` and `gombit-billing-claude-prompts.md`

## 1. Executive decision

Make monetization an opt-in, reusable application capability. Billing owns subscription state, payment-provider integration and entitlement decisions. Gombit supplies the application framework; Forge compiles declared tiers and access rules into ordinary applications; Cloud deploys and operates those applications. An exported app is as functional as a hosted app and never calls Forge or Cloud to authorize an end user.

**Do not build a payment processor, general billing ledger, generic plugin marketplace or a new SaaS framework.** Start with Stripe Checkout + Billing Portal + recurring card subscriptions. Build a real SaaS against the library before expanding provider scope or AI integration.

### Evidence and assumptions

Inspected the accessible Gombit and Forge default branches on 2026-12-31. Gombit README identifies v0.11/pre-1.0; its main `go.mod` declares Go 1.26.10. Forge has an existing canonical JSON `ProjectSpec`, compiler and async Cloud integration; its root module declares Go 1.26.0. The newly created Billing repository already has an MIT LICENSE. No existing Billing implementation was verified. Cloud source was not accessible; Cloud proposals must be checked against its actual RFC/APIs. Source links are in §15. All API names below are proposed unless explicitly identified as existing.

## 2. Goals, non-goals and first release

### v0.1 must ship

- One merchant Stripe account per deployment/environment; bring your own Stripe account (BYO). No platform custody, Connect, revenue sharing or Cloud billing dependency.
- One billing subject (user or application-defined organization) with at most one current recurring subscription; one free default plan plus multiple paid tiers, monthly and/or annual fixed prices. Free requires no Stripe customer.
- Explicit stable plan, offer and entitlement keys; environment-local provider mappings; currency amounts as integer minor units and ISO currency codes. No arbitrary provider price IDs accepted from a browser.
- Hosted Checkout, configured hosted Portal, cancellation at period end through Portal; plan switching through Portal only after its configuration/allowed prices are validated. No custom card entry form.
- SQL-backed customer linkage, subscription projection, request idempotency, verified webhook inbox, fenced reconciliation, retry/replay, operational visibility and bounded staleness policy.
- Server-side Boolean feature authorization; typed numeric limit lookup (not automatic enforcement or metered charging). A real example demonstrates a transactional resource-count limit; generic quota mechanics are not in v0.1.
- Standalone Go API, GORM persistence, Stripe adapter, documented Gombit composition helper, migrations, sample app, local test mode and CI. No Stripe calls at build or migration time.
- Explicitly documented payment and entitlement state behavior, including failure and cancellation.

### Later, not disguised as v0.1 requirements

Additional providers (Paddle/Mercado Pago candidate), one-time purchases, trials, promotions, usage metering, credits, seats, invoicing APIs, tax/VAT automation beyond provider configuration, multi-currency pricing for one offer, multiple subscriptions per subject, enterprise negotiation, Connect/marketplace payouts, direct payment methods, generic quota counters, plan grandfathering with independently versioned entitlements, cross-provider migration. Do not implement abstractions for all of these now.

### Acceptance product

A minimal project manager: Free (3 projects), Pro (100 projects + export), annual Pro option. A user signs up, owns only their projects, starts Checkout in test mode, receives access only after verified/reconciled subscription state, uses Export, switches/cancels via Portal, and loses paid access per policy. Failed payment, race, replay, restart and expired access tests must pass. The same app works independently of Forge/Cloud.

## 3. Boundaries and dependency graph

```mermaid
flowchart LR
  A[Application / generated SaaS] --> B[Billing service]
  A --> G[Gombit application primitives]
  B --> S[Repository / transactions]
  B --> P[Small Provider port]
  S --> D[GORM SQL store]
  P --> T[Stripe adapter]
  A --> I[Optional Gombit composition adapter]
  I --> G
  I --> B
  F[Forge authoring and compiler] -->|generates ordinary app| A
  C[Cloud build and deploy] -->|operates compiled app| A
  T --> X[Stripe account]
  X -->|signed webhook| A
```

Billing's domain package imports neither Gombit, Gin, Huma, Forge nor Stripe SDK. Proposed repository structure:

```text
billing/                  public service, domain, catalog, policy, ports
billingtest/              fake provider + reusable contract fixtures
store/gormstore/          exported SQL models, repository, transactions
provider/stripe/          concrete SDK wrapper, signature verification
integration/gombit/       opt-in route/lifecycle/command composition
examples/gombit-saas/     reference app (isolated module if needed)
docs/                    design, install, security, operations, compatibility
.github/workflows/        unit, race, cross-DB, sandbox test lane
```

Use one Go module initially; keep adapter import dependencies out of the domain and make Gombit optional at the package level. Introduce a separate adapter module only if real module/upgrading friction justifies it. Pin versions; the actual released framework version and stripe-go major are selected and verified during BIL-00 (do not guess from main). Never import Billing from Gombit core, never import Forge into an app or Cloud. No global Stripe API key, package-level mutable singleton or request-derived provider credentials.

### Ownership

| Concern | Authority |
|---|---|
| Who is authenticated / allowed to manage a billing subject | Application (Gombit auth + app authorization) |
| Subject is user or organization | Application (explicit resolver); Billing stores opaque subject key |
| Plan rules and published catalog | Application's validated catalog |
| Provider price, payment, subscription state | Stripe |
| Local effective entitlements | Billing projection + catalog policy |
| Persistence, migration, HTTP contract | GORM models + Gombit Atlas/Huma contracts in Gombit apps |
| Deployments, merchant runtime secrets | Operator / Cloud |
| Forge editing and revision lineage | Forge |
| Cloud's own platform subscription | Separate business/account; never mixed with merchant application subscriptions |

## 4. Domain and configuration

### 4.1 Stable identities

- SubjectRef = `{Kind, ID}`; bounded immutable ID, e.g. `user:42`, `org:UUID`. Resolver derives it server-side from a verified principal and app membership. Never email as identity. Billing is not an identity store and does not supply organization membership or data isolation.
- Separate actor from subject (owner/admin may manage; member may use features). Each server request resolves a subject and checks capability. User-based v0.1 generated SaaS; organization billing is explicitly supplied by a handwritten app until tenancy is proven.
- PlanKey (e.g. `pro`) and FeatureKey (e.g. `export`) immutable across relabels. OfferKey (e.g. `pro-monthly-usd-v1`) immutable mapping to one plan, amount, interval, currency. Never recycle retired IDs. Provider namespace = merchant account + live/test mode + deployment/application identity. Freeze it once state exists.
- Free is a locally assigned tier, not a zero-dollar Stripe subscription. One effective plan per subject. Plans may be archived; historical paid offers remain resolvable. Offer change/new price = new key and new binding; do not mutate historical meaning. Changing entitlements on a plan affects existing customers under v0.1 policy; require explicit approval in Forge, document this to the operator. No implicit grandfathering.

### 4.2 Declarative catalog example (illustrative, not a new Gombit root config DSL)

Forge emits a validated, application-owned catalog (Go or canonical JSON embedded in the binary); the same format can be used in hand-written apps. Provider bindings are supplied separately at runtime. Use a strict decoder if JSON; reject unknown fields, duplicate keys, invalid references, empty IDs, non-ISO-supported currency, negative/overflow amounts and nonsensical intervals, duplicate binding IDs, and more than one free default. Validate provider-specific currency amounts and recurrence via adapter during explicit activation. Initial cards-only, automatic-collection subset.

```json
{
  "version": 1,
  "default_plan": "free",
  "plans": [
    {"key":"free","label":"Free","features":[],"limits":{"projects":3}},
    {"key":"pro","label":"Pro","features":["export"],"limits":{"projects":100}}
  ],
  "offers": [
    {"key":"pro-monthly-usd-v1","plan":"pro","amount_minor":1900,
     "currency":"USD","interval":"month","price_ref":"BILLING_PRICE_PRO_MONTHLY"},
    {"key":"pro-annual-usd-v1","plan":"pro","amount_minor":19000,
     "currency":"USD","interval":"year","price_ref":"BILLING_PRICE_PRO_ANNUAL"}
  ]
}
```

```dotenv
BILLING_PROVIDER=stripe
BILLING_MODE=test
BILLING_PROVIDER_ACCOUNT_ID=acct_...      # expected account, not a secret
BILLING_STRIPE_SECRET_KEY=                 # secret, server only
BILLING_STRIPE_WEBHOOK_SECRET=             # secret, server only
BILLING_STRIPE_PORTAL_CONFIGURATION_ID=    # environment-scoped reference
BILLING_PRICE_PRO_MONTHLY=                 # price ID in the selected environment
BILLING_PRICE_PRO_ANNUAL=
BILLING_PUBLIC_BASE_URL=https://app.example
```

Names are proposed, not existing environment variables. No secrets in catalog, revisions, code, source upload, `VITE_*`, logs, OpenAPI, job payloads or CLI output. Startup validates local config and schema without making provider API a health probe; explicit operator validation retrieves account, mode, exact price amount/currency/interval/type/active status and Portal settings. Keep verified mapping/activation state bound to catalog hash and environment; if mismatch, block new paid actions and surface diagnostics, do not grant unknown prices or erase legitimate reconciled historical subscriptions. Do not automatically create Stripe products, alter catalog, or register webhooks with real credentials during compilation. Price/portal activation is an explicit operational step. Any merchant/mode/key binding change invalidates the prior activation until the new account identity is verified; credential rotation for the same verified account is distinguished from an attempted account/mode migration (unsupported). Archived offers may refer to inactive historical prices for reconciliation, but must not be purchasable.

### 4.3 Proposed public service API

Prefer idiomatic small Go interfaces, context first, documented classified errors (`ErrForbidden`, `ErrInvalidCatalog`, `ErrUnknownOffer`, `ErrConflict`, `ErrUnavailable`, `ErrEntitlementDenied`, `ErrUnconfigured`). Example contract, not a demand to preserve exact names:

```go
type SubjectRef struct { Kind, ID string }
type CheckoutRequest struct {
    Subject SubjectRef
    OfferKey string
    RequestKey string // stable client action key; actor authorized by caller
}
type Entitlements struct {
    PlanKey string
    Features map[string]bool
    Limits map[string]int64
    Status SubscriptionStatus
    ValidUntil time.Time
}
type Billing interface {
    Checkout(context.Context, CheckoutRequest) (CheckoutSession, error)
    Portal(context.Context, SubjectRef) (PortalSession, error)
    Entitlements(context.Context, SubjectRef) (Entitlements, error)
    Reconcile(context.Context, SubjectRef) error
}
```

Constructor binds catalog, provider, store, clock, policy, trusted return URL builder, logger/metrics hooks. Define concrete Service, accept minimal interfaces at consuming edge; no need for a large public interface if concrete API is simpler. `HasFeature` false for unknown keys. Limits: omitted = not granted (not unlimited); zero = none; explicit separate unlimited representation can wait. Return immutable/copy-safe snapshot values. A DB error is not "free" and must not grant access — return unavailable; ordinary no-subscription is free. Expose status and access decision separately; do not present stale state as fresh. Feature checks are server-side for all relevant paths.

Provider port only reflects v0.1 needs: create/recover customer and checkout session with operation IDs, retrieve session/customer/subscriptions and list current subscriptions of mapped customer, create portal session, verify/decode event references, validate provider configuration and offers. Separate normalization from HTTP signature validation. No Stripe SDK types in domain DTOs, no catch-all "charge" or union of every provider. Test provider is a deterministic fake with scripted failures, not a plausible payment simulator.

## 5. SQL persistence and invariants

Use GORM models with public stable names and explicit table names. Export `gormstore.Models()` plus documented concrete model types for Atlas model registry (verify named paths via example), no runtime AutoMigrate in production. All writes include namespace + subject or trusted inbox identity. UTC; bounded text lengths; indexes and uniqueness enforced by DB, not application-only checks. No card data, provider request dumps or full webhook bodies retained by default.

| Table (proposed) | Purpose / important constraints |
|---|---|
| billing_subjects | Subject identity, namespace, synchronization lease owner/epoch/deadline; unique (namespace, kind, subject_id). |
| billing_customers | Link subject to provider customer; unique namespace+subject and namespace+provider_customer_id. Never reassign across subjects. |
| billing_offers | Verified offer→provider price binding and catalog/config hash, active/archived status; unique namespace+offer_key and namespace+price_id. Retain historical mapping. |
| billing_subscriptions | Auditable normalized projection per provider subscription; unique namespace+provider_subscription_id; subject FK, price/offer, status, period end, cancellation flag, last confirmed at; retain terminal rows. |
| billing_access | One authoritative effective projection per subject; plan, state reason, valid_until, generation; unique subject FK. Recompute atomically with subscription projection; effective plan resolved against catalog. |
| billing_operations | Durable customer/checkout intent with stable operation ID, action key, canonical request fingerprint, state and provider IDs, lease/fence, created/updated times, last error class; unique namespace+subject+kind+request_key. Enforce single open checkout using portable subject-owned slot or conditional claim, not a partial unique index. |
| billing_inbox | Verified normalized event reference, external event ID/type, mode, customer/subscription/session IDs as applicable, status, attempts, next_attempt_at, lease epoch and deadline, safe error class, received/completed timestamps; unique namespace+event_id. |
| billing_audit | Append-only safe transitions/operator actions, reason, actor ID or system, correlation ID, occurred_at. Do not store raw secrets or payment data; scope retrieval. |

Exact model count can be reduced if constraints remain clear. Avoid unbounded JSON columns or vendor-specific SQL; verify SQLite/Postgres/MySQL. Use composite namespace FKs or equivalent DB-enforced scoping with globally unique local surrogate IDs. Do not cascade-delete billing history silently when user/account is deleted: retire linkage and define explicit operator retention/deletion workflow. Retain dedupe tombstones at least longer than provider replay window and documented manual replay support; initial retention proposed 90 days for event identities, minimize event metadata and log data. Expiry is independent of deleting audit evidence.

### Migration discipline

Gombit's Atlas migrations and `database/migrations/models.json` are authoritative for Gombit apps. Add Billing concrete models to the app composition/model list and migration registry; run `gombit db plan`, `gombit db makemigrations`, `gombit db migrate`, `gombit db check` using pinned toolchain as appropriate; commit SQL, checksum and registry. Billing standalone users may generate their own migration using the same models; do not ship competing migration DSL. Demonstrate additive initial and version-upgrade migrations in CI. Removing a billing feature does not drop or forget historical tables automatically. Never roll back a provider charge, remote subscription or webhook by rolling back a code deployment; backward-compatible schema window during rollout.

## 6. Critical flows

### 6.1 Checkout: durable intent, then network

1. Authenticate actor and authorize management of resolved subject. Validate canonical offer, environment and trusted success/cancel URLs from server config; ignore caller-provided prices, amounts, customer IDs, absolute redirect URL, and metadata.
2. In a short DB transaction, take subject operation slot using atomic conditional update/unique constraints. Persist request key + fingerprint and operation ID before remote side effects. Same key/same intent reuses operation; different input conflicts; another open checkout returns resume/conflict. Already subscribed subjects go to Portal, not a second Checkout.
3. If no customer link, persist a customer-create intent before calling provider. Use operation-derived idempotency key and app-generated correlation metadata; after successful result attach customer atomically to exact verified subject. Retry ambiguous outcomes with same key within its provider-supported window. Similar for Checkout session creation. No provider calls inside DB transaction.
4. Call Stripe in subscription mode with a validated recurring Price and exact customer, fixed card-only collection policy, allowlisted metadata and original operation ID. Persist session reference/state before returning hosted URL. Use bounded network timeouts and backoff; never retry a new key on ambiguous prior result. A response lost after provider success is recovered/reused; operation leases/fences prevent stale workers finalizing after ownership changed.
5. If provider idempotency retention may have expired, reconcile by stored provider object IDs, known linked customer and unique operation correlation; ambiguous/multiple matches require operator repair, never blind recreation. Refuse conflicting customer links or adoption merely by email/metadata.
6. Redirect to hosted URL. Success/cancel pages are display-only and poll local status; they never grant access. Session expiry is reconciled before slot is released. If more than one eligible subscription is discovered, quarantine paid decision, alert, block further Checkout and require repair; do not cancel a customer automatically.

### 6.2 Signed webhook -> durable inbox -> current provider state

```mermaid
sequenceDiagram
  participant S as Stripe
  participant H as Web endpoint
  participant D as SQL inbox
  participant W as Billing processor
  participant P as Stripe API
  S->>H: POST signed raw bytes
  H->>H: limit body, verify signature/mode
  H->>D: insert normalized event reference in transaction
  D-->>H: commit or duplicate
  H-->>S: 2xx only after commit
  W->>D: claim event + per-subject fence
  W->>P: retrieve current customer/subscriptions
  P-->>W: canonical current state
  W->>D: conditional atomic projection + event done
```

- Use official stripe-go signature verifier, bounded raw body (initial 1 MiB, configurable conservative bound), signing secret rotation with current/previous configured secret during transition, timestamp tolerance (SDK default or explicit documented safe value), constant-time SDK verification, expected test/live mode and account context. For account-level events the account field may be absent: bind the signing-secret/endpoint to the verified expected merchant, check any supplied account field, and use only that account's configured API client; do not accept Connect contexts or infer merchant from arbitrary metadata. Pin API/event version and fixture format; choose supported stable v1 snapshot delivery for initial implementation after verifying SDK compatibility, not preview API. Treat payload as a notification/reference, not entitlement evidence. A single-instance test key cannot authenticate live callbacks. Reject wrong namespace or malformed supported event before mutating; unrelated valid event types may safely acknowledge without enqueueing.
- Suggested trigger events (validate exact event names and fields against pinned Stripe docs): checkout session completed/expired/async success/failure (if applicable); customer subscription created/updated/deleted/paused/resumed; invoice paid/payment_failed. Only subscribe to actually consumed events. Never grant on invoice or session event by itself. Handle unknown schema or missing association by retry/quarantine; do not manufacture a link from arbitrary external metadata.
- Verify first, durably insert with uniqueness on external event ID, return 2xx after successful commit or deduplicated existing row; return retryable 5xx when persistence fails. Do not call Stripe or run business projection inline. Invalid signature/oversized body => appropriate 4xx, no row. Never acknowledge a potentially relevant event solely because queue dispatch failed.
- Durable DB inbox itself is work queue and source of truth. A bounded poller in app process (initially lifecycle-managed in web; if both web/worker hooks run, correctness is lease-safe) handles due events and periodic reconciliation. No mandatory Redis, Gombit jobs, scheduler or double-write to external queue. Optional wake-up/Jobs integration later must not be correctness-critical. Never rely on an in-memory timer alone for durable work; next-attempt/due are persisted, restart resumes.
- Portable claim via conditional UPDATE/CAS with DB-comparable UTC deadline, incremented monotonically increasing epoch, bounded lease and owner. Do not hold a DB lock over network. Fence every finalize/retry by lease owner+epoch, and acquire a per-subject sync fence before retrieving current provider state; refresh/extend leases or abandon if elapsed. A worker whose lease expired cannot commit projection even if no new owner claimed it. Reconciliation, webhook processing and manual replay share the same subject serialization path. Do not use event timestamps or lexical IDs as total ordering or accept a stale event snapshot as authority.
- Resolve known customer/operation/subscription relationships, fetch current provider state (including relevant terminal status or authoritative absence of known subscription); subscriptions are enumerated completely when necessary to detect duplicates. A transport failure, partial list, unknown price, invalid mode or unexpected account is not "no subscriptions." Signed old events cause current-state refresh, not rollback. Unknown linkage may race customer/checkout persistence: retry until reconciled; quarantine persistent unmapped events/operator-visible reason without granting anything.
- Apply projection, effective access state, audit (only on transition), event completion in one transaction after checking both fences. On lease loss return safely, event remains retryable. Duplicate event IDs and distinct events referring to same state must not double-apply. Retry transient failures with bounded exponential backoff+jitter (respect rate limits); cap attempts then dead-letter/quarantine. No infinite poison loops. Replay via audited CLI reruns current authoritative fetch, not stale payload.

### 6.3 Access policy (normative v0.1)

The policy is deliberately conservative. Stripe's payment lifecycle remains in Stripe; local state is a bounded cache, not a ledger. For automatic card recurring subscriptions only, current status + eligible offer + supported provider configuration establishes paid access; provider-specific normalization must prove those conditions, never assume that a browser callback or every `active` object is valid. If unsure, deny paid access and alert.

| Provider/local condition | Effective access |
|---|---|
| No subscription / valid terminal cancellation | Default free |
| Confirmed eligible active, known price, unexpired snapshot | Mapped paid plan |
| Active and cancel_at_period_end | Keep mapped plan until confirmed period/expiry; then free |
| incomplete, incomplete_expired, past_due, unpaid, canceled, paused | Free; expose recovery/Portal where applicable |
| trialing (trials not supported v0.1) | Free + explicit unsupported state; never silently grant |
| unknown price, multiple active candidates, wrong namespace, unexpected billing type | Free + quarantine; block new checkout until repaired |
| provider timeout / API outage | Preserve last confirmed valid projection only until its existing expiration; no new paid grant; report stale/unavailable |
| local DB error | Unavailable/fail closed; not silently Free |

Default `valid_until = min(confirmed relevant period end, last confirmed at + 24h)` for paid access. Check on every read without relying on an expiry webhook or scheduled job. No grace for delinquency in v0.1; a stale active snapshot can persist until bounded expiry if webhook/reconciliation fails — disclose this tradeoff. Reconcile all current/pending subjects periodically (proposed every 6h with stable jitter, earlier around expiration and pending operations) and on demand; scale/rate-limit per merchant, backlog alarms and retry budget. Period end must come from correct pinned API object/line; test renewal, end-of-period cancellation and clock boundaries. Stripe outage must not erase a known good snapshot or render unauthenticated access possible.

### 6.4 Portal and tier changes

Authenticated billing manager resolves an existing linked customer; create short-lived Portal session with fixed trusted return URL. No arbitrary customer, subscription, price or redirect from browser. Explicit Portal configuration permits only the published price set, supported switching/proration behavior, and end-of-period cancellation (document fixed policy; use provider UI to confirm switch cost). Validate configuration before Go Live, otherwise disable switching or portal activation and surface problem.  No direct plan-update endpoints for initial release. Entitlements follow reconciled provider truth, including upgrades/downgrades; a forged return redirect changes nothing. No custom proration math, seat updates, refunds or tax calculations.

## 7. Integration API and authorization

Proposed Gombit routes under configured API prefix (default /api/v1); use Huma typed contracts and existing D10 envelope for browser endpoints. Return only safe catalog and status DTOs. Webhook raw Gin endpoint is the deliberate exception to body schema and browser authentication; document it separately.

| Route | Actor | Purpose |
|---|---|---|
| GET /billing/plans | Public or authenticated, app policy | Safe catalog for price page; no provider secrets |
| GET /billing/status | Authenticated authorized subject member | Local effective tier/features/limits, state, freshness |
| POST /billing/checkout | Authorized billing manager | Offer key + idempotency key only; hosted URL |
| POST /billing/portal | Authorized billing manager | Hosted portal URL for linked customer |
| POST /billing/webhook/stripe | Provider signature | Raw signed bytes, durable receipt, no user auth |

Use exact `framework.WithRawBodyPaths(prefix + "/billing/webhook/stripe")` at App construction; source confirms it bypasses sanitizer and exempts exact path from cookie CSRF. No wildcard or global disable. Keep CSRF, auth and normal sanitization on browser mutations; custom router must replicate guarantees or be unsupported initially. Apply rate limits on checkout/portal and webhook size; use trusted proxy settings, HTTPS, fixed return origin, no open redirects. Verify route middleware under cookie mode, JWT if supported in standalone sample, embedded SPA fallback, and configured API prefixes.

Thin adapter composes `app.DB()`, `app.API()`, `app.Router()`, `app.OnStart` / `OnStop`; existing `App.Tx` is available in app code. It must not require modifying Gombit core or new global `App.Billing()`. Browser auth resolver is provided by application; typed route registration uses existing auth/permissions APIs verified in current code. Poller starts after DB schema readiness, stops with cancellation and a bounded drain. Health: local schema/config invalid prevents activation; temporary provider outage is billing-degraded, not /readyz crash-loop. Register a health/status diagnostic rather than exposing private metadata publicly. Standalone net/http/domain tests should work without Gombit runtime.

Application-level authorization is separate from plan access, e.g. secure export requires BOTH membership/ownership AND HasFeature("export"). A paid user may not read another user's data. UI hides disabled actions but never enforces permissions by itself. Feature checks must cover all relevant alternative routes/extension surfaces, jobs, download links, and server-side writes. Generic Gombit admin is an operator surface: never register billing tables for broad CRUD; payment state/customer binding/offer mapping/audit are read-only through purpose-built, scoped operational views; no direct state overrides through admin.

### Numeric caps: not a TOCTOU check

`Limit("projects")` is a numeric policy lookup, not a quota enforcement promise. Reference project manager mutation uses a transaction with a subject-scoped atomic counter/guard and domain insert in the same transaction, enforcing current entitlement (transactionally re-evaluate projection or serialize it with mutation); rollback releases reservation, all creates/deletes/bulk/import paths use the same guard. SQLite write contention and Postgres/MySQL row locking/conditional updates tested explicitly. On downgrade with existing count above cap, preserve existing data and allow delete/read per product policy; deny growth until below cap. Unknown limit denies a guarded action rather than treating it as unlimited. Forge v0.1 may expose Boolean gates only; generate numeric resource quotas only after transactional enforcement and bypass tests are implemented (roadmap separate task). No usage metering or provider charges based on this counter.

## 8. Operational design

- Operator CLI commands (register through app's documented command mechanism if needed): `billing doctor` (local + explicit online config/offer/Portal checks; redacted), `billing reconcile --subject <kind:id>`, `billing events list [--state]`, `billing events retry <event-id>` and `billing operations inspect <id>`. Exact names ergonomic; scope access to operators, audit replay and configuration activation; no unsafe "mark paid" command.
- Structured log safe fields: correlation ID, internal subject hash or appropriate opaque identifier, transition/code, event ID, operation ID; avoid PII/customer email and full URLs. Low-cardinality metrics: incoming/invalid/duplicate, pending age/backlog, processing retries/dead-letter, reconciliation lag, checkout outcomes, projection staleness, lease loss; never provider/customer/tenant IDs as metric labels. Use trace context where available, bounded network latency/timeouts. Document alarms: backlog age > target, dead letters > 0, activation failure, stale paid projection, duplicate subscription quarantine.
- Webhook retries are not the only safety net: periodic pulls converge missed events. DB backups and tested restore; on restore revalidate environment/merchant and reconcile before enabling checkout. Keep dedupe and audit retention explicit. Rotate keys and endpoint secrets without leaking in diagnostics.
- Server restart while processing, DB failover, duplicate events, provider 429/5xx, timeouts and two instances are expected. Do not guarantee exactly-once delivery; ensure idempotent effects and fenced convergence. Use injected clock, deterministic fault tests and randomized event-order tests.
- No raw card numbers, CVC, bank details or provider secrets; provider-hosted UI reduces exposure but does not certify regulatory/PCI compliance. Operators remain responsible for tax, terms, privacy/retention and provider onboarding. No claims that the software alone makes a business compliant.

## 9. Test strategy (test-first)

Implement a reusable fake provider and store contract suite first. Unit tests use fake clock and scripted transport; no sleep-based races. All state transitions and error classes get tests. Integration tests run against real DBs and actual pinned Gombit route stack. Separate optional Stripe sandbox end-to-end job with explicit test secrets; ordinary PR CI never requires real credentials. Live-mode tests forbidden.

| Scenario | Required assertion |
|---|---|
| Catalog malformed, duplicate IDs, archived offer, mismatched provider price | Reject before remote side effect, stable diagnostics |
| New user, no provider customer | Free, no Stripe call |
| Checkout request replay: same key/fingerprint | Same operation/session, one logical remote checkout |
| Same key different offer; parallel clicks/different keys | Conflict or resume; one open slot, zero second subscription creation |
| Crash after provider creates customer/session before local persist | Retry/reconcile existing remote object, no blind duplicate |
| Provider idempotency window expired + ambiguous result | No new write; operator-visible conflict/quarantine |
| Invalid/spoofed/malformed/wrong-mode/oversize webhook | No state mutation, no receipt for invalid event |
| Valid signature through sanitizer + cookie middleware | Raw exact bytes verified; other browser POSTs still CSRF-protected |
| DB unavailable during webhook | 5xx, no acknowledgement; retry converges |
| Duplicate deliveries + distinct IDs same state | One inbox row per ID, idempotent projection/audit |
| Out-of-order event and concurrent reconciles | Authoritative fetch + subject fence, stale worker cannot overwrite |
| Crash immediately after receipt or after claim | Persisted work resumes after lease expiration |
| Crash after projection+completion | Both commit atomically; no half-updated entitlement |
| Provider timeout/429/5xx, pagination incomplete | Retry; never interpret as absent, bounded last valid access |
| Unknown customer/price/namespace, >1 eligible sub | No paid grant; alert, no cross-subject reassignment |
| Every status / scheduled cancellation / renewal | Policy table, exact expiry/time boundaries, no redirect grants |
| User A attempts B checkout/portal/status/export | Denied regardless of paid plan, scoped DB/handlers |
| Quota concurrency cap and rollback | Max enforced across concurrent operations; no leaked reservation |
| Database matrix & migration | SQLite/Postgres/MySQL: uniqueness, lease CAS, rollback, drift and upgrade |
| Hosted app lifecycle and shutdown | No lost messages, bounded stop, no goroutine leaks; no Redis requirement |
| Free-only/no billing app | No Stripe secret/provider/store/processor requirement or behavioral regression |
| Observability / secret scans | No secrets, PII payloads or high cardinal labels, safe diagnostics |

### Quality gates

```sh
go fmt ./...
go vet ./...
go test ./... -count=1
go test -race ./...
# repo-defined required DB matrix (Docker/service containers)
# real Gombit example: migrate, db check, contract/client drift, build --embed, boot
# separate explicit Stripe sandbox/test-mode smoke and manual integration sign-off
```

Add Makefile commands consistent with project conventions, CI no silent skips for mandatory integration tests, dependency vulnerability checks and release reproducibility checks. Test failure before fix; do not weaken assertions to ship. Coverage focus on state machine/concurrency/auth, not arbitrary percentage.

## 10. v0.1 delivery milestones

| ID | Work | Exit gate |
|---|---|---|
| BIL-00 | ADR/design baseline, license, repo conventions; choose Go and pinned SDK/framework versions; scope frozen | Documented source/decisions; no invented provider API |
| BIL-01 | Domain, strict catalog, status policy, clock/ports, fake provider | Unit policy/catalog table green; no SDK/Gombit domain imports |
| BIL-02 | GORM store, models, constraints, tx and lease/fence contract | 3-DB real conformance + migration fixture, race/fault gates |
| BIL-03 | Stripe adapter, config activation and hosted operations | Official SDK fixtures + scripted HTTP; ambiguous idempotency tested |
| BIL-04 | Durable Checkout/customer orchestration | Concurrent/replay/crash recovery tests, stable operation IDs |
| BIL-05 | Webhook verifier, inbox, processor/reconcile/policy | Signature, ordering, expiry, retry, crash and duplicate tests |
| BIL-06 | Gombit composition, typed routes, CLI and example | Real cookie auth/raw path/Atlas+TS contract; app runs without Forge |
| BIL-07 | Operational docs/security, CI matrix, one full Stripe test-mode flow | Manual and automated evidence; limitations explicit; signed-off v0.1 tag |

BIL-02 and adapter fixture work can run independently after BIL-01; integrate only after contracts stable. Do not start Forge generation until standalone example is passing. See roadmap for subsequent cross-repo phases.

## 11. Release and compatibility

MIT license remains in root. Commit stable public API docs, example, changelog, upgrade notes and compatibility matrix: Billing version × Gombit version × stripe-go/API version × DB driver. Use semantic versioning; pre-1.0 changes documented, don't hide breaking storage/catalog changes. Provider API version explicit, fixtures pinned; verify events before any version bump. For migrations use additive expand/contract and maintain backward reading during upgrade. Never drop tables when disabling billing; explicitly decommission/reconcile remote subscriptions and retention first.

Release gate: reference app goes through signup → Free → signed Stripe test Checkout → Pro access → Portal cancel/changes → policy downgrade → reconcile after restart, malicious tenant access blocked, stale/duplicate events verified, operational runbook works. No claim of production readiness before real merchant onboarding, TLS, backups, support and security review.

## 12. Rejected alternatives

- Billing built into Gombit core: payment SDK and domain coupled to non-SaaS apps.
- Stripe wrapper only: no durable state/entitlements or protection against duplicate/out-of-order delivery.
- Universal provider abstraction first: false common denominator; require second real provider before broadening.
- Remote Stripe API on every gated request: outage coupling, latency, costs/rate limits. Cache locally with a bounded validity policy.
- Queue-only acknowledgement, in-memory dedupe, cron-only webhooks: crash window and silent state loss.
- Automatic permission from purchased tier or frontend hiding: breaks tenant isolation.
- Generic arbitrary quantitative usage enforcement in v0.1: unsafe without transactional domain semantics.
- Generative AI writing billing, migrations and authorization each run: insecure and inconsistent.

## 13. Risks and open product decisions

| Risk / decision | Default in this proposal |
|---|---|
| Does active subscription mean access despite a missed failed invoice? | Conservative status policy, known eligible card/automatic price, bounded freshness; document residual window. |
| Merchant price/portal setup friction | Manual BYO sandbox/live setup + exact validation; provision automatically only later with explicit consent. |
| Multiple provider subscriptions due to external operator actions | Quarantine and repair; no automatic charge/refund/cancel. |
| Entitlement grandfathering | Current plan rules by explicit versioned app revision; historic offers mapped; no per-customer rule grandfathering yet. |
| User vs team billing | User generated default; custom subject resolver for teams; Forge org accounts later. |
| Quotas | Feature gates + limit lookup; transactional example; Forge quotas only after independent acceptance. |
| Scheduler dependencies | Lifecycle DB poller, safe across replicas; no Redis required. |
| Foreign key/model discoverability / dialect differences | Verify public GORM types, Atlas generated model registry, real DB matrix; adjust concrete models instead of weakening invariants. |
| Existing apps with globally visible data | Explicit private-resource ownership model and scoped endpoints; no automatic upgrade to safe multi-customer SaaS. |
| Secret exposure to arbitrary generated code | Review before live injection, app-level isolation, restricted build/runtime access; operational checks. |

## 14. Definition of done

For each milestone: tests reproduce risk before implementation; docs and code agree, no hidden skipped checks; errors classified and redacted; current repo instructions honored; changes reviewable; source/control plane independent from merchant credentials. Billing alone is useful for a human hand-written app. The full ecosystem proof is an exported SaaS whose billing remains functional with Forge and Cloud absent.

## 15. Sources checked / implementation references

Repository primary sources (default branch as read 2026-12-31; use actual pinned releases in implementation):

- Gombit [AGENTS.md](https://github.com/gombit-dev/gombit/blob/main/AGENTS.md), [README](https://github.com/gombit-dev/gombit/blob/main/README.md), [framework/app.go](https://github.com/gombit-dev/gombit/blob/main/framework/app.go) (verified App.DB, App.Tx, API, Router, WithRawBodyPaths, lifecycle hooks).
- [Gombit migrations](https://github.com/gombit-dev/gombit/blob/main/docs/migrations.md), [jobs](https://github.com/gombit-dev/gombit/blob/main/docs/jobs.md), [app contract](https://github.com/gombit-dev/gombit/blob/main/docs/app-contract.md). Existing contract declares worker/Redis when configured; do not require them for initial DB inbox poller.
- Forge [AGENTS.md](https://github.com/gombit-dev/gombit-forge/blob/main/AGENTS.md), [ProjectSpec](https://github.com/gombit-dev/gombit-forge/blob/main/internal/spec/spec.go), [ADR-004](https://github.com/gombit-dev/gombit-forge/blob/main/docs/ADR-004.md), [ADR-005](https://github.com/gombit-dev/gombit-forge/blob/main/docs/ADR-005.md). Forge Cloud/runtime and licensing boundary verified from ADR-005; private Cloud source not verified.
- [Billing LICENSE](https://github.com/gombit-dev/gombit-billing/blob/main/LICENSE) (MIT).

Provider primary sources (read 2026-12-31; recheck supported SDK and pinned event/API version at implementation):
- [Stripe webhooks](https://docs.stripe.com/webhooks) — raw-body verification, duplicates, asynchronous delivery/ordering and retries.
- [Subscription webhook guide](https://docs.stripe.com/billing/subscriptions/webhooks), [subscription lifecycle](https://docs.stripe.com/billing/subscriptions/overview) — provider status semantics; the access policy here is intentionally an application choice.
- [Idempotent API requests](https://docs.stripe.com/api/idempotent_requests) — idempotency-key behavior and bounded retention; persistent local intents and recovery are still needed.
- [Hosted Checkout fulfillment](https://docs.stripe.com/checkout/fulfillment) and [customer portal](https://docs.stripe.com/customer-management) — hosted payment/management and asynchronous completion.

This TDD is a proposal, not an implemented system or legal/compliance assessment.
