# Changelog

All notable changes are listed here, in the format of
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Before 1.0, a minor version can
change the API. Each version says whether it needs a migration, a new activation or another
webhook endpoint.

## [Unreleased]

The first version, planned as v0.1.0. It has not been used with real customers.

### Added

- A strict catalog of plans and offers, and server-side checks of features and limits.
- Hosted Stripe Checkout and Portal, for one monthly or yearly card subscription per customer.
- A verified webhook and reconciliation, which decide from Stripe's current state.
- A store for SQLite, PostgreSQL and MySQL through GORM, with ten tables.
- Paid plans only for what a paid invoice covers, with a grace of three hours while Stripe charges
  a renewal.
- A way to stop all new sales at once, whatever version of the application is running.
- The Gombit integration with routes, background work and the commands `gombit billing …`.
- An example application, and guides for [operations](docs/operations.md) and
  [security](docs/security.md).

### Not included

Trials, promotion codes, seats, usage-based prices, one-time purchases, several subscriptions
per customer, delayed payment methods, taxes beyond what Stripe does by itself, and providers
other than Stripe.
