# Compatibility

| Billing | Go | Gombit | stripe-go, Stripe API | PostgreSQL | MySQL | SQLite |
| --- | --- | --- | --- | --- | --- | --- |
| v0.1.0 (unreleased) | 1.26.10 or later, 1.27 | v0.12.0 | v87.3.0, `2026-12-16.endive` | 15 to 19 | 8.4, 9.7 | 3 |

CI runs the whole test suite with the oldest and the newest versions of this table, and with
PostgreSQL 16, MySQL 8.4 and the Go version of `go.mod`. What is in between is not tested.
MariaDB is not supported.

## Pinned versions

Versions chosen in BIL-00 on 2026-12-31, and Gombit in BIL-06 on 2027-01-01.

| Component | Version | Enters `go.mod` in | Evidence |
| --- | --- | --- | --- |
| Go | `go 1.26.10`, `toolchain go1.26.12` | BIL-01 | Gombit v0.12.0 declares `go 1.26.10`; 1.26.12 is the newest 1.26 patch |
| Gombit | v0.12.0 | BIL-06, `integration/gombit` and the example | latest release (2027-01-01) |
| stripe-go | v87.3.0 | BIL-03 | latest stable release (2026-12-17); newer tags are alpha or beta |
| Stripe API | `2026-12-16.endive` | BIL-03 | the version stripe-go v87.3.0 pins (`api_version.go`) |
| GORM | v1.31.2 | BIL-02 | the version Gombit v0.12.0 resolves to |
| GORM drivers | sqlite v1.6.0, postgres v1.6.3, mysql v1.6.0 | BIL-02, tests only | no package of the library imports them |
| atlas-provider-gorm | v0.6.1 | BIL-02, `internal/atlas` only | the version Gombit v0.12.0 uses |
| stripe-mock | v0.208.0 | BIL-03, tests only | the image digest is in `scripts/test-integration.sh`; serves API `2026-12-16.endive` |

SQLite is the one in go-sqlite3 v1.14.55. MySQL is tested with and without `clientFoundRows`.
CI generates and compares migrations with Atlas Community v1.3.0.

On 2027-01-01 `gombit db makemigrations`, `db migrate` and `db check` of Gombit v0.12.0
worked with all models of the example on SQLite, PostgreSQL 16 and MySQL 8.4. CI repeats
`db migrate` and `db check` for SQLite. The frontend of the example is built with Node.js 24.

Earlier Gombit versions are not tested.

Updating stripe-go: update stripe-mock too, save the objects in
`provider/stripe/testdata` from it again, and recheck
[references/stripe.md](references/stripe.md). The currency table in
`provider/stripe/currency.go` comes from Stripe's documentation, not from the SDK.

Updating Gombit: change the version in both `go.mod` files, run `make test-example`, and
generate the contract and the client again as the example's README says. Look for changes
of `framework.WithRawBodyPaths`, the lifecycle hooks and the SQLite pool.
