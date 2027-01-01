# Gombit SaaS platform — cross-repository integration roadmap

**Status:** Proposed · **Date:** 2026-12-31  
**Companion:** `gombit-billing-TDD.md` (normative proposed v0.1 billing contract), `gombit-billing-claude-prompts.md` (implementation handoff)  
**Objective:** convert a product description into a maintainable, exportable SaaS with validated subscription tiers, secure access policies, a hosted payment flow and a deployable application.

## 1. Product architecture and target workflow

```mermaid
flowchart TD
  H[Human: product requirements and approval] --> AI[Cloud AI authoring client]
  AI -->|validated commands; opaque revisions| F[Forge authoring API]
  F --> R[Immutable ProjectSpec revision]
  R --> K[Forge deterministic compiler]
  K --> S[Ordinary Gombit app source]
  S --> G[Gombit runtime, contract and migrations]
  S --> B[MIT Billing library + Stripe adapter]
  S --> E[Source export / self-host]
  S -->|app contract + migrations + source| C[Cloud existing build/deploy API]
  C --> P[Isolated test preview]
  P -->|merchant config + checks + explicit approval| L[Production environment]
  L -->|hosted checkout, portal + signed webhooks| X[Merchant Stripe account]
```

The same generated code can run elsewhere. AI is a bounded authoring client, not a second compiler or an autonomous payment/infrastructure authority. Cloud's runtime still consumes ordinary Gombit source/artifacts, never runs a ProjectSpec. The target "everything ready" means ready **after** approved merchant onboarding, secrets, domain, deployment and business/legal configuration — no claim that a prompt can open a merchant account or establish compliance.

### Verified baseline (2026-12-31)

| Product | Current verified foundation | Proposed addition |
|---|---|---|
| [Gombit](https://github.com/gombit-dev/gombit) — MIT | v0.11/pre-1.0 main; Gin/Huma/GORM; cookie auth/CSRF, admin, Atlas, jobs, typed TS client, app contract; exact raw-body webhook option; app transactions | Integration example and contract/security regression tests; neutral host requirements only if real gap; ownership/query safety primitives only if demonstrated missing |
| [Billing](https://github.com/gombit-dev/gombit-billing) — MIT | Repository and MIT LICENSE found; implementation not verified | Standalone billing domain, local durable state, Stripe adapter, example |
| [Forge](https://github.com/gombit-dev/gombit-forge) — AGPL-3.0 | ProjectSpec v1, stable IDs/canonical JSON, compiler, generated vs user-owned source separation; revisioned authoring API; control-plane tenancy; existing async source export + Cloud integration | Declarative SaaS spec, private data ownership gate, billing policy/codegen, editor/validation, tenant-safe deployed example |
| Gombit Cloud — proprietary per Forge ADR-005 | Forge has existing cloudclient/buildworker/cloudbuild and deploy UI integration. Cloud repository not accessible during review | Verify actual environment/secret/contract APIs, add activation workflow, test/live isolation and bounded AI authoring orchestration |

Important correction: Forge's existing organization tenancy protects **Forge projects**, not the end-user data of generated applications. Gombit's AGENTS.md says general multi-tenancy is not shipped; ProjectSpec ResourceBehavior examined has CRUD/search/filter/aggregate flags, no verified private ownership/billing rules. Billing a user is not equivalent to tenant isolation.

### Ownership and licenses (non-negotiable)

- MIT Gombit: general framework primitives, deploy/host contract, migrations, auth/admin/HTTP.
- MIT Billing: domain, Stripe integration, entitlements, persistence. It cannot import Forge or Cloud.
- AGPL Forge: editor, compiler, canonical specification, project revisions, source export. Explicitly review generator-emitted code/templates and apply MIT-compatible license as appropriate, with proper copyright/rightsholder consent and preserved notices. Merely running a generator does not determine output licensing; do not assert AGPL-free generated source until the actual emitted material and its terms are audited.
- Proprietary Cloud: runtime/build/secrets/domain/deploy and AI authoring client. Use existing HTTP API / neutral permissively licensed protocol; do not import or link AGPL Forge implementation into Cloud. Preserve source-offer and applicable notices when hosting modified Forge; do not assume service separation alone resolves every license question. Legal review before commercial launch where rights/combined-work questions arise.
- Generated application: user's chosen license subject to actual template/dependency notices; no Forge runtime or Cloud entitlement dependency required. Cloud's own platform charges and merchants' app subscriptions are separate billing subjects, credentials, accounting and access systems.

## 2. Phases and hard gates

| Phase | Primary repo | Depends on | Release evidence |
|---|---|---|---|
| P0 | Billing | Existing license; TDD review | BIL-00 scope and ADR confirmed |
| P1 | Billing | P0 | BIL-01..07: standalone two-tier app, real Stripe test mode, 3 DBs, no Forge/Cloud |
| P2 | Gombit + Forge | P1 for final billing integration; ownership spike may start earlier | Minimal Gombit integration verified, private resource scope enforced; ordinary app contract remains valid |
| P3 | Forge | P1+P2 | Deterministic generated SaaS with Free/Pro, secure backend gating, migration/TS drift, source export/end-to-end |
| P4 | Cloud + Forge | P3 | Test preview and explicitly activated production deployment with isolated secrets, durable webhook routing and recovery |
| P5 | Cloud AI + Forge authoring API | P4 | Prompt→approved structured changes→revision→build→preview→approval→prod; same export; negative security/cost tests |

Do not promise AI-first SaaS generation before P3/P4. Existing Forge Cloud deployment bugs must be triaged against their live issue tracker and real integration tests before piling new workflows on them. Do not silently open tickets, change milestones or push code: IDs below are proposed issue titles, not created GitHub issues. Respect each repo AGENTS.md and one reviewable issue/PR per logical step.

## 3. Gombit core work

### [BILLING-BASE-0] Prove existing public composition points (P1/P2)

**Goal:** determine whether Gombit core actually needs changes. Billing should be an external opt-in library, not a new mandatory dependency.

Verified existing methods in `framework/app.go`: `App.DB()`, `App.Tx()`, `App.API()`, `App.Router()`, `OnStart`, `OnStop`, `WithRawBodyPaths(paths ...string)` (exact paths preserved through sanitizer, also exempted from cookie CSRF). Existing `database/migrations/models.json` registry, Atlas diff/run/check, and app CLI extension are integration seams. Gombit Jobs is available but first Billing release uses a SQL inbox poller, not a required Redis queue or unshipped scheduler.

Tasks:
- Run real opt-in integration fixture against the released toolchain. Test actual Gombit raw-body + auth stack and custom API prefix; normal CSRF still applies to Checkout/Portal; never exempt a browser route.
- Ensure the external package's GORM concrete types are resolvable by Atlas Program Mode and tracked in existing schema registry. Use existing public APIs to add external model types; don't invent module discovery via imports or runtime reflection.
- Typed Huma browser routes use D10 envelope, existing auth and generated TS; external handler docs/contract generation correct; raw webhook intentionally not browser-client API.
- Check lifecycle registration and bounded shutdown in web and worker invocations if applicable. Validate config/schema once without calling provider in build or liveness.
- Publish integration guide/reference fixture and link Billing from ecosystem docs. Baseline Gombit app must not import Stripe/Billing or require payment config.
- If package/example works with no core change, close this as proof/docs; don't make `App.Billing()`, `gombit billing`, root payment configuration, generic plugin loader, or extension marketplace mandatory.

**AC:** normal non-billing scaffold unchanged; real sample builds embedded, applies versioned migrations, passes db check/contract/client drift, authenticates user and verifies signed raw webhook while CSRF remains on other endpoints. If problems exist, create narrowly scoped issues after reproducing against current Gombit and link test evidence.

### [BILLING-BASE-1] Safe scoped resource operations (conditional prerequisite to Forge SaaS)

**Goal:** reusable query and authorization primitives that ordinary apps can consume; no hidden assumption that Gombit already enforces SaaS ownership.

Tasks:
- Audit public auth principal and resource/query APIs (list/get/create/update/delete, batch/search/sort/filter/aggregate, related records, file/direct-upload operations, custom hooks, admin); identify gaps with concrete cross-user reproductions.
- For v0.1, explicit application-owned user subject and row scoping. If existing public GORM/database APIs allow safe scoping, Forge generates application-specific scope predicates and uses them consistently; Gombit primitives remain unchanged. If ordinary applications need a missing typed authorization/scoped query helper, add it upstream as a separate focused epic/ADR and test it on all supported DBs. Do not bootstrap a generic multitenancy/RBAC framework here.
- Ownership predicates apply before lookup/list/aggregation/relationship expansion; never filter after SQL fetch or trust owner_id from request. Create derives immutable owner, update cannot reassign it, FK references must belong to same owner, uniqueness intended per owner. Validate field names and scopes; avoid mass assignment.
- Raw hooks and admin are alternate capabilities; generated public mutation path checks tenant + feature and does not offer unguarded mutation via generic end-user admin. Admin is operator-only with scoped/read-only behavior as needed. Do not describe app as safely multitenant if resources can bypass scope.

**AC:** tests with users A/B: IDs guessed, filtering/search/aggregates, relation reads/writes, direct CRUD and extension paths all isolated; no count/data leaks; cross-owner reference denied; server-owned owner cannot be client-set. Rerun existing public-resource behavior. No billing dependency in Gombit core.

### [BILLING-BASE-2] Neutral runtime requirements manifest (conditional P4)

**Goal:** deployment tooling can validate required runtime inputs without parsing arbitrary code or introducing provider-specific Gombit fields.

Existing `gombit contract app` declares build command/artifact, probes, DB, migrations, and (for matching release) process/Redis requirements from configuration. Do not assume it already declares third-party secret requirements.

- **First try existing Cloud environment/secret API and documented env templates.** For a single merchant integration, manual configuration and activation are sufficient.
- Only if automated onboarding needs discovery, design an additive, versioned MIT-owned manifest or optional contract section for explicitly declared runtime environment requirements (stable key, secret vs config, required environment, safe purpose, optional endpoint path). Proposed shape, not current schema:
  ```json
  {"version":1,"configuration":[
    {"key":"BILLING_STRIPE_SECRET_KEY","kind":"secret","required":true},
    {"key":"BILLING_STRIPE_WEBHOOK_SECRET","kind":"secret","required":true},
    {"key":"BILLING_PRICE_PRO_MONTHLY","kind":"config","required":true}
  ],"callbacks":[{"method":"POST","path":"/api/v1/billing/webhook/stripe"}]}
  ```
- Inspect actual Gombit/Cloud schema negotiation; unknown shape fails explicitly or is safely forward-compatible per existing contract. Values never projected, never infer from code, never introduce a Stripe-specific root contract. Contract projection must use application's pinned Gombit release and declared inputs; do not read actual secret values into generated manifest.
- Existing migration safety manifests, web health and process/Redis declarations remain authoritative; no parallel deploy manifest. Initial Billing poller does not require a worker or Redis; app's other job needs still declared and respected.

**AC:** old apps deploy unchanged; manifest deterministic, validated, secret names only; Cloud validates presence at runtime without retrieving/disclosing values in AI/build logs; mismatched schema handled explicitly; hand-written and Forge-generated apps both supported.

## 4. Forge work (AGPL)

### [SAAS-FORGE-1] Spec + semantic model (P2/P3)

**Files/areas verified:** `internal/spec/spec.go` (ProjectSpec currently v1), validator/canonical JSON/ID lifecycle in `internal/spec`, `internal/compiler/graph`, root/compiler, controlplane project/revision. Before edit read ADR-001, ADR-004, ADR-005 and DESIGN.md; confirm actual paths and conventions.

- Add optional SaaS/Billing configuration and explicit private resource ownership/access policy in canonical ProjectSpec. Keep non-SaaS specs semantically and byte-stable where feasible. Determine additive version strategy via ADR-001 and existing compatibility tests; if spec version bump needed, implement explicit migration/read compatibility and preserve lineage.
- Server-mint stable IDs for plans, offers, entitlement definitions and policy bindings; frozen runtime keys distinct from label. Reject duplicate keys/references, default not free, negative amounts, invalid/colliding provider env key names, orphan policy, unsupported price type, unsupported team billing, ambiguous owner relationships; accumulate stable typed diagnostics with offending ID. Do not permit arbitrary provider IDs or secret values inside spec.
- Distinguish spec validity (schema), ABI compatibility (extension references and plan keys), build health, and activation health (external config). Plan/offer removal with potential historical subscriptions becomes archive/deprecation, never deletion of history or automatic migration teardown. Change existing plan rules/prices requires explicit operator review; existing offer price/key is immutable, new offer is a new ID.
- Model access/billing separately: private scope per selected resource; feature gate declarations per operation with stable feature reference. Auth required for all private resources. For broad public vs owner semantics annotate explicitly. No globally paid middleware that treats every paid user as authorized. No generic arbitrary numeric quota editor on initial release; typed limits displayed only if safely enforced by generated operation, otherwise unsupported with diagnostic. No tenant-less "SaaS" export claim.
- Add pure validation tests, canonical golden fixtures, unknown/disallowed versions, label renames, stable ID/tombstone behavior, compatibility transitions and older spec import.

Illustrative slice of proposed ProjectSpec (not wire/API truth):
```json
{
  "saas": {
    "subject": {"kind":"user"},
    "billing": {
      "provider":"stripe",
      "default_plan_id":"plan_free_id",
      "features":[{"id":"feat_export_id","key":"export","label":"Export"}],
      "plans":[
        {"id":"plan_free_id","key":"free","label":"Free","feature_ids":[]},
        {"id":"plan_pro_id","key":"pro","label":"Pro","feature_ids":["feat_export_id"]}
      ],
      "offers":[{"id":"offer_monthly_id","key":"pro-monthly-usd-v1",
        "plan_id":"plan_pro_id","amount_minor":1900,"currency":"USD","interval":"month",
        "price_ref":"BILLING_PRICE_PRO_MONTHLY"}]
    }
  }
}
```
Private ownership/gates attached to stable resource and operation IDs in their existing model; schema design to be validated against graph and extension ABI.

**AC:** same spec produces identical canonical JSON/hash/output; old projects continue; editor cannot persist invalid or incompatible mutations; no secret values; stable IDs and safe offer evolution.

### [SAAS-FORGE-2] Private resource ownership/codegen (P2/P3)

- Build user-scoped application resource behavior before advertising multi-user SaaS. Treat existing controlplane org tenancy as unrelated. Use Gombit public primitives and application composition, not a new auth system.
- Compiler resolved graph links owner scope to resource IDs; generator emits server-derived ownership, scoped queries and relation validation for all operations. Explicit policies cover list/get/create/update/delete, aggregate/search/filter, relation expansions, dashboard queries, extension hooks, admin and any other exposed path. Unsupported operations refuse generation or are disabled rather than leak data.
- Migration plan adding ownership to existing app with populated/global rows must fail closed: no arbitrary backfill ownership, require explicit reviewed migration/mapping and safety gate; new SaaS greenfield first.
- Keep generated files exclusively under `internal/forge_generated/**` and its frontend generated tree; extensions under `internal/extensions/**` are user-owned. Never modify extension code to bypass policies or repair ABI. No partial file ownership. User-supplied extension code needs review; expose safe scoped service contexts, not trust a malicious custom handler.
- E2E real Postgres (Forge managed hosting), other declared export DB drivers only if tested. A/B scenario across all exposed paths must pass. Explicitly audit operator/admin surface.

**AC:** Forge compiler generated app demonstrates private-data isolation without Stripe or SaaS enabled; no regressions to non-private legacy specs; permission enforcement independent of paid access.

### [SAAS-FORGE-3] Billing generation (P3, after BIL-07 + -1/-2)

- Add optional billing generation stage consuming MIT Billing released public contracts. Generate validated catalog and config key references, composition adapter invocation, model list and application route wiring, access-check calls, typed billing UI; never copy provider logic, state machine, auth, migration engine or handler protocol.
- Inject exact raw-body path at App construction. Model registry includes Billing concrete types through existing platform/migration assembly (`compiler.MigrationModels`, `internal/gombit` adapter and `ApplyPlatformModels` verified per Forge AGENTS); verify real toolchain. Migrations authored by Gombit/Atlas, never Forge SQL DSL; include actual safety manifest and historical offer/schema retention.
- Register operations with Huma and generate client from emitted OpenAPI using existing Gombit toolchain. Pin both runtime and Billing releases; avoid hidden replacements, ensure dependency version matrix and deterministic generated tree. Billing off => no imported Billing, provider config, migrations, routes or price screens.
- Compose feature checks at backend authorization boundary and keep actor/subject ownership separate. Generate UI affordance, never reliance on client gates. For first release choose one Boolean gated operation e.g. export; if numeric caps included, generate dedicated transactionally enforced mutation and test all paths (separate -6).
- Export no AGPL runtime. Review actual emitted template licensing and include required notices, supply appropriately licensed templates explicitly; test dependency graph has no Forge imports. Keep source export with no live keys or unredacted build artifacts.
- No network to Stripe during compile/export/build; price references env-specific. Local mock/Test provider may be explicit development mode, never a silent production fallback.

**AC:** canonical Free/Pro spec compiles deterministically; app migrates, db check passes, OpenAPI/TS client drift passes, build embeds, no Forge runtime; authenticated users see only own data; Free denied paid feature, verified test-mode checkout upgrades, portal cancel/downgrade enforced; self-host independently.

### [SAAS-FORGE-4] Authoring API and editor SaaS panel (P3)

- Add revisioned commands for SaaS enablement, tier creation/label/feature rules, offer add/archive and operation access policy. Changes use established authoring API pattern: server-mint IDs, validate graph, classify ABI/risk, append immutable revision with parent revision/hash, audit. Optimistic concurrency preconditions; stale edits refuse/return conflict.
- Add Plans editor (name, Free default, entitlements, offers interval/currency/amount, feature-gate binding to resource/action), price page and signed-in billing management generation, upgrade/pending/cancel state UX. Do not request card fields or Stripe secret in editor; merchant setup deep links or Cloud-owned secret UI. Keep build and activation state separate.
- Control plane's own schema may not need Billing tables: ProjectSpec is persisted as canonical JSON revision; no merchant customer/subscription copies or duplicated Cloud secrets/deploy models. Actual controlplane migrations only if a new authoring metadata table is demonstrably needed.
- Preview test-state diagnostics, explicit change diff for price/policy, deleting/removing paid features and enabling auth/ownership. No destructive plan deletion by AI. Update editor TS via contract generator, tests for concurrent edits and expected 409 compatibility behavior.
- Respect current `controlplane/web` editor, existing Deploy tab and cloudclient protocols instead of adding parallel Cloud model.

**AC:** author configures plans through editor with no code, actionable typed errors, revision freeze and export; no cross-project access, no credentials in revision/audit, editor generated app matches spec.

### [SAAS-FORGE-5] End-to-end gate + export (P3)

- Extend existing `TestM0EndToEnd` pattern with a SaaS test; real Gombit/Atlas/Postgres/Node. Test fixture uses fake/scripted provider in deterministic CI; separate Stripe test-mode smoke via reference app or gated manual lane. Run current no-skip toolchain lane (`make e2e`), web tests/contract drift, race/vet and production build. Pin exact supported Billing/Gombit versions.
- Validate `ProjectSpec` → immutable revision → generated source → Atlas migration → typed client → build → real CRUD/feature isolation → hosted flow → entitlement update. No Forge dependency, no secrets in bundle/repo, no Cloud service required for export.
- Pin golden output across compiler reload except existing known scaffold nondeterministic migrations naming; review baseline separately, require deterministic compiler artifacts, normalized reproducibility boundary as documented by Forge. Don't "fix" unrelated scaffold behavior by ignoring changes.

**AC:** automated non-skipped E2E and test-mode proof; green non-SaaS regression; support docs for self-hosted merchant setup and deployment.

### [SAAS-FORGE-6] Optional transactional resource quotas (post initial Boolean release)

- Define precisely supported resource-count policy (not storage/AI tokens/usage billing) with limit key tied to private ownership scope and create/delete paths. Counter/reservation in same DB transaction as domain write, serializable or atomic conditional semantics, rollback safe. Handle deletes, import/bulk, extension writes, migrations/backfill, admin; reject unsupported mutation paths instead of promising enforcement.
- Downgrade above cap preserves records, blocks growth. Numeric limits never silently presented as enforced unless codegen proves full coverage. Multi-instance concurrency test on PostgreSQL, export drivers as supported.
- Leave usage pricing, overages and generalized meter system for a separate release.

**AC:** parallel creates at cap cannot overshoot, failed mutation releases reservation, data survives downgrade, bypasses denied.

## 5. Cloud work (proprietary; implementation details unverified)

**Caveat:** This section specifies outcomes and boundaries, not invented endpoint names or claims about already shipped APIs. Open Cloud's real AGENTS/RFC, inspect runtime/environment/secret/build APIs and existing contracts, find gaps; read Forge ADR-005 and inspect existing cloudclient before altering interfaces. Keep Cloud deployable from any handwritten Gombit app.

### [SAAS-CLOUD-1] Runtime configuration and activation (P4)

- Use existing Cloud per-application environment configuration and secret injection; add only missing neutral capability discovered in BASE-2. Separate build and runtime secret planes. Stripe keys, webhook signing secrets, Merchant account/mode, price IDs, portal config and trusted base URL are explicit per environment. Separate test/live accounts/credentials and DBs; production must refuse test-mode config unless environment is explicitly nonproduction. Test key never used with prod DB; no secret copied to previews. Environment-scoped access/RBAC and audit, redaction, rotation.
- Merchant owns Stripe account and subscriptions; BYO secret provisioning through secure UI with least privilege appropriate to required APIs. No shared Gombit merchant account, Connect, payouts, or platform revenue cut. Secret references only to Forge and AI; never raw values in prompt, revision, build, migration, command args, artifact, source export, or log.
- Activation wizard: guide merchant to configure products/Prices and Portal in provider dashboard; enter mapping and webhook signing secret after environment gets stable HTTPS URL; run explicit online `billing doctor` equivalent using verified app action/command contract if available (no secret echo); validate account/mode, price amount/currency/interval/status, Portal config, callback route/proxy raw body, allowed origin and required runtime schema.
- No automatic Stripe catalogue modification/live charge/webhook endpoint creation initially. If later implementing managed API provisioning, require explicit read vs write capability, user preview/cost/approval and audited idempotent recovery; not required for SaaS MVP.
- User confirms legal/business terms, contact, pricing, tests and production setup; avoid claiming automatic compliance. Billing-enabled production deploy can enter "awaiting merchant setup" instead of accepting payments; free app may run with billing disabled/degraded if explicitly chosen. No fail-open paid access.
- Cloud own service billing remains a separate product using independent merchant/account and data.

**AC:** wrong/missing mode, mismatched account/price, broken webhook/config block activation with safe diagnostics. Two apps/preview envs cannot access each other's DB/keys. Valid configuration enables test flow; no secrets leaked through build/export/log.

### [SAAS-CLOUD-2] Durable deploy and operational proof (P4)

- Use existing Cloud build queue, immutable artifact, managed Postgres, migration safety gates, health, TLS/domain routing, logs and rollback. Confirm exact app contract and toolchain projection. Billing schema migrated before web startup; no production AutoMigrate. Webhook route stable across rollout and preserves raw bytes/signature; no redirects/body transformations or auth proxy affecting endpoint; exact path.
- Initial app-scoped SQL inbox poller processes durable rows in existing web processes; no mandatory Redis or new Cloud scheduler. Rolling deploy/restarts/replicas safe by leases; deploy health probes remain normal, billing diagnostics separate. If another app feature requests a worker, obey app contract exactly (including Redis config). Warn/fail if billing process cannot drain within shutdown budget.
- Configure alerting from application metrics/diagnostics: inbox lag, dead letters, stale projections, invalid signature spikes, misconfiguration; avoid sensitive IDs in labels. Provide operator-run reconciliation/replay access with audit. Backup and restore test; after restore reconcile against correct environment/merchant before activation. Billing status/operations visibility from app, Cloud doesn't become subscription DB. Cloud rollback doesn't roll back charges/subscriptions.
- End-to-end: ordinary app and Forge output with same contract supported, built in test preview, correct env injection, test-mode checkout + valid signed event (real sandbox or controlled fixture), kill/restart during processing, promote only on approval, verify stable webhook and policy. Production callback/secret checks and release rollback documented. Preview network egress bounded; public TLS route for sandbox callback when needed.

**AC:** no duplicate charges/events on deployment interruption; configuration is isolated, migrations safe, signed callbacks survive modern ingress; Cloud can deploy exported app directly without Forge metadata.

### [SAAS-CLOUD-3] AI authoring workflow (P5)

**Principle:** Cloud AI surface submits constrained authoring commands to Forge, not arbitrary shell or uncontrolled code generation. Keep runtime build/deploy pipeline unaware of ProjectSpec. Forge remains canonical source and sole compiler.

Proposed workflow:
1. User describes product. Assistant elicits only decisions material to implementation: resources/relationships, public vs private data, user or organization ownership (only supported subject kinds), actions, tier labels/prices/currency/interval, feature gates, and target environment.
2. Forge exposes versioned authoring command schema/capability list and safe revision summaries via established HTTP API (new contract if not present, not AGPL code imports). Model emits an inspectable draft operation list against observed revision, using only supported commands/IDs. Server mints identity, validates semantic/ABI and business constraints, canonicalizes. Cloud AI must not infer or write canonical spec directly, patch generated code, or invent unsupported primitives.
3. Deterministic validation returns actionable errors and diff; AI may propose bounded corrections, never bypass denial. Human approves plan and prices/policy, especially destructive schema changes. Apply approved command batch atomically if supported, otherwise implement an explicit Forge transactional batch endpoint with expected revision; no partly applied silent changes. Record revision hash, operation ID, actor, model/provider, approvals, risk class; not raw secrets.
4. Freeze revision → Forge compiles/exports through existing async flow → Cloud builds immutable source/artifact with normal migration gate → isolated test preview (fake or Stripe sandbox). Run deterministic smoke/test results before presenting preview. Build errors returned as bounded, redacted data, not agent instructions; retry budget, time/cost caps and cancellation.
5. Human reviews UI, ownership/privacy, plan changes and source diff; confirms merchant config via secure flow and explicit approval of production artifact/revision + environment + cost/price settings. Deployment is idempotent and uses existing workflow; price/catalog/provider changes require separate explicit permission. Human can export without Cloud.
6. Post-launch operation: manage revisions/rollouts, not an agent that autonomously bills, refunds, changes prices, escalates privileges or reads secrets. AI diagnoses redacted events and proposes reviewed changes.

State machine (names proposed; can map to current workflow):
```text
draft → needs_input → validated → awaiting_authoring_approval
      → approved_revision → compiling/building → preview_ready
      → awaiting_merchant_setup → awaiting_production_approval
      → deploying → deployed
Failures: validation_failed / build_failed / activation_failed / deploy_failed / cancelled
```
Persist immutable action/approval hash, actor, target environment, revision and artifact ID. Any changed price, entitlement, source, target, cost or revision invalidates relevant approval. Explicit cancellation, replay-safe workflow IDs, status polling, and optimistic concurrency. No LLM retry loop without budget or scope; never turn a blocked permission/tool action into alternate commands.

### [SAAS-CLOUD-4] Agent security and evaluations (P5, required before production automation)

- AI tool allowlist: read safe spec summary/capability, propose validated authoring changes, request user approval, enqueue test build/preview, inspect redacted build/test status, request approved deployment. No broad GitHub/cloud admin token, Stripe secret retrieval/write API, payment action, public arbitrary shell, or privileged infrastructure changes. Use per-project scoped service principals and short-lived authorization; server enforces permissions regardless of model text.
- Treat imported content, prompt, issue text, build logs, app source and provider metadata as untrusted. No instruction execution from those artifacts; validate schema, reject arbitrary URLs/instructions, cap resources. Secrets inaccessible to agent and builds; generated app code could still exfiltrate runtime keys, so isolate runtimes, inspect diffs/dependencies, restrict egress and require explicit trusted artifact approval before injection of live secrets; do not claim prompt filtering makes code safe.
- Keep build sandboxes disposable/nonprivileged, no cross-project volumes/credentials, scoped network egress and dependency provenance. Preview can use only sandbox credentials and isolated test DB, no prod mutations. Rate limits/quotas per project/org, cancellation and bounded token/time/cost; audit every side-effectful operation.
- Evals before launch: supported requests generate valid spec; unsupported logic honestly refused/marked custom; adversarial owner bypass, raw secret request, malicious log prompt injection, cross-project resource ID, plan price spoof, unauthorized live deploy, changed revision after approval, malicious generated-code exfiltration attempt, duplicate build/deploy, max retry/cost, missing config/migration gate. Negative actions must be blocked by deterministic policy, not just test model behavior.
- Product metric: rate of approved specifications reaching functional test-preview, migration/build pass rate, time to deploy, billing activation pass, and authorization/secret leakage incidents; do not optimize only for code-generation/token speed.

**AC:** agent cannot activate live commerce or deploy arbitrary changed artifact without real user authorization; malicious tests blocked; deterministic build/export remains available with AI off; no hidden requirement for Cloud to generate or run app.

## 6. One vertical-slice acceptance journey (P1 → P5)

1. Independently implement the reference paid app in Billing examples; use actual Stripe test mode, no card data in app.
2. Create a Forge project specifying a private Projects resource and Free / Pro, Pro-only export.
3. Validate, freeze, compile, migrate, test cross-user scoping and feature denial, export GitHub/source without secrets.
4. Deploy exported source directly to Cloud in test preview, provision test runtime env, stable HTTPS callback, run doctor; prove Cloud accepts app without Forge.
5. Complete Stripe sandbox Checkout, observe signed inbox event, local Pro state after reconciliation, authorized export; cancel via Portal, exercise expiry/renewal/failure policy.
6. Deliver duplicate/out-of-order event, restart processor between receipt/process, verify no extra subscriptions/charge and paid state converges. Try user B's IDs and admin bypass; refuse.
7. Verify build/rollout/rollback migration guards, confirm secret isolation and export/self-host with independent config.
8. Use AI entrypoint to produce the same approved canonical spec via commands; compare deterministic generated result with manual authoring. Live deployment only after human approval of specific artifact/config and merchant readiness.

## 7. Suggested issue backlog (draft; do not create automatically)

| Repository | Issue IDs | Dependency order |
|---|---|---|
| Billing | BIL-00..07 | TDD §10 |
| Gombit | BILLING-BASE-0, -1, -2 | -0 integration spike; -1 only on demonstrated scope gap; -2 only on real host manifest need |
| Forge | SAAS-FORGE-1..6 | -1 and -2 → -3 → -4/-5; -6 after proven Boolean slice |
| Cloud | SAAS-CLOUD-1..4 | -1 → -2 → -3 with -4 security gate before live |

Suggested epics, subject to current repository issue conventions: Billing v0.1; Forge SaaS (ownership + monetization authoring); Cloud merchant activation; Cloud AI SaaS workflow. Don't label unrelated framework work as billing or introduce new milestones contrary to repository conventions. Create separate blockers if ownership, provider activation, or deployment reliability lack primitives.

## 8. Not on the critical path

- A multi-provider abstraction with dozens of operations.
- Full multitenancy stack for all Gombit apps, paid teams/seats, SAML, feature marketplace.
- General analytics platform, billing ledger, AI custom financial/proration logic.
- A second Forge-style compiler in Cloud or a second deployment runner in Forge.
- New Gombit plugin or scheduler merely to make Billing "first class."
- Automated payouts, business incorporation, tax compliance, or platform payment processor.
- Forced Cloud lock-in, generated application license restrictions.
- Generic quantitative quotas/usage billing until a real business case demands them.

## 9. Decisions explicitly proposed, not user-confirmed

- Stripe first, cards/automatic collection, fixed recurring prices; assume merchants use their own Stripe accounts.
- Generator initially user-scoped, Boolean entitlements only; custom organization subject in handwritten apps, general teams later.
- SQL inbox/lifecycle poller (not Redis mandatory), conservative delinquency/freshness policy.
- AI authoring orchestration resides in Cloud-facing product, commands executed by Forge; Cloud runtime remains provider-agnostic.
- Initial merchant catalog setup manual plus validated configuration; no automated live Stripe writes.
- Generated template licensing and any additional permission/contract interfaces require repo audit/approval.

## 10. Primary references

- [Gombit AGENTS](https://github.com/gombit-dev/gombit/blob/main/AGENTS.md), [framework app](https://github.com/gombit-dev/gombit/blob/main/framework/app.go), [migration docs](https://github.com/gombit-dev/gombit/blob/main/docs/migrations.md), [application contract](https://github.com/gombit-dev/gombit/blob/main/docs/app-contract.md), [jobs](https://github.com/gombit-dev/gombit/blob/main/docs/jobs.md).
- [Forge AGENTS](https://github.com/gombit-dev/gombit-forge/blob/main/AGENTS.md), [spec](https://github.com/gombit-dev/gombit-forge/blob/main/internal/spec/spec.go), [ADR-001](https://github.com/gombit-dev/gombit-forge/blob/main/docs/ADR-001.md) (read before implementation), [ADR-004](https://github.com/gombit-dev/gombit-forge/blob/main/docs/ADR-004.md), [ADR-005](https://github.com/gombit-dev/gombit-forge/blob/main/docs/ADR-005.md).
- [Billing MIT license](https://github.com/gombit-dev/gombit-billing/blob/main/LICENSE).
- Provider references and test criteria in Billing TDD §15.
- Cloud RFC/source: inaccessible for this draft; Forge ADR-005 is the verified boundary, not proof of current Cloud implementation.
