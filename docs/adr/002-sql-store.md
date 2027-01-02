# ADR-002: SQL store, leases and fences

## Status

**Proposed**, 2027-01-01 (BIL-02). It implements TDD §5 and the storage side of
§6.1 and §6.2.

## Context

Several processes handle the same subject at once: web requests, webhook
processors and reconciliation. The store has to keep a slow one from overwriting a
newer result, on SQLite, PostgreSQL and MySQL, without holding a transaction open
while the provider is called.

## Decisions

**Claims are compare-and-set updates.** A subject, an operation and an inbox event
each have a lease owner, an epoch and a deadline. A worker reads the row, checks that
the deadline has passed, and claims it with one `UPDATE … WHERE lease_epoch = <as
read> AND lease_until = <as read>` that adds one to the epoch. Comparing both values
also covers a holder whose slower clock lets it finish in between. Every later write
of that worker checks owner, epoch and deadline in the same transaction as its
effects, and the deadline once more before the commit, because the transaction may
have waited for a lock. An expired lease fails even if nobody else claimed it. Leases are not renewed: a worker that runs out of
time gives up, and the work stays due.

**The fence comes before the fetch, and the store checks it.** `Apply` refuses an
observation that is older than the claim of its lease. A caller cannot fetch first
and claim afterwards.

**Applying ends the lease.** `Apply` writes subscriptions, access, the audit row,
the finished event and the end of the lease in one transaction. Applying twice with
one lease therefore fails.

**Every transaction starts with a write on the row that serializes it.** That is the
subject wherever a transaction changes one. SQLite then waits for the write lock up front instead of failing to upgrade a
read, MySQL's snapshot is taken after the lock, and subjects are locked before what belongs to them.

**No decision depends on a duplicate-key error or on the affected rows of an
insert.** A duplicate error aborts a PostgreSQL transaction, and MySQL reports
affected rows differently with `clientFoundRows`. Inserts use `ON CONFLICT DO
NOTHING` and then look for the row's own random ID. Updates whose row count matters
always change a value, because MySQL does not count a row that stays the same.

**One checkout per subject is a column, not an index.** `billing_subjects` names the
open checkout operation. Taking the slot, recording the operation and freeing the
slot are conditional updates in the same transaction as the operation itself.

**Times are integers: microseconds since 1970 in UTC, 0 for none.** Leases compare
times in SQL. Native types differ in precision (MySQL's default is one second), in
how they depend on DSN options (`parseTime`, `loc`), and in being text on SQLite.
Values are rounded down, which can only end access or a lease early. The cost is
that operators must convert them to read them.

**Identifiers are ASCII and compared byte by byte.** On MySQL the columns use
`ascii_bin`. Its default collation ignores case, which would merge subjects `a` and
`A`, or two Stripe IDs that differ in case.

**Rows carry their namespace, and foreign keys include it.** A child row cannot
refer to a subject of another merchant account, mode or application. `billing.New` refuses a
store whose namespace is not that of the bindings with `ErrNamespaceMismatch`. Nothing
cascades: deleting a subject with billing history fails.

**Migrations stay with the application.** `gormstore.Models()` lists the tables for
Atlas. The store never migrates. The SQL in `store/gormstore/testdata/migrations` is
what Atlas generates from these models. It is a test fixture: the tests run against
it, and CI fails if it no longer matches the models. The tests insert a row after the
initial migration and check that the later ones keep it. Until the first release the
migrations may be replaced; after it, they are only added.

**Columns are never NULL**, including primary keys, which SQLite would allow.

**The store reports unclassified database errors as `ErrUnavailable`**, without the
driver's message, which can repeat row values. The cause stays reachable with
`errors.As`.

## Differences from the TDD

- The request fingerprint is the offer key itself. It is the only thing a client
  chooses, so comparing it says the same as comparing a hash.
- Catalog hash and verification state are not on `billing_offers`. BIL-03 added
  `billing_activations` for them ([ADR-003](003-stripe-adapter-and-activation.md)).
- Hosted URLs are not stored. They act as credentials, and the provider returns them
  again when a checkout is resumed.
- Namespace accounts are limited to 64 characters, to fit composite indexes.

## Consequences

- A busy or deadlocked database gives `ErrUnavailable`. Callers retry; the store does
  not do so silently.
- Lease deadlines use application clocks. Skewed clocks can let another worker claim
  early. The epoch still stops the first one from writing.
- SQLite enforces foreign keys only if the application enables them.
- Operator actions came with BIL-06 ([ADR-006](006-gombit-integration.md)). Retention is
  still open.
