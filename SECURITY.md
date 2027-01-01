# Security policy

## Report a vulnerability

**Please do not open a public issue.** Use GitHub's
[private report](https://github.com/gombit-dev/gombit-billing/security/advisories/new).

Say which version or commit it is, what an attacker gets, and how to reproduce it. Never
include real Stripe keys, webhook secrets or customer data. If you have found a leaked key,
revoke it in Stripe first.

## What counts

Above all: paid access without a payment, two subscriptions for one customer, one user who
reaches another's billing, a webhook that is accepted without a valid signature, and a secret
or personal data in a log, an error or an answer. The example application counts too, because
people copy it.

[docs/security.md](docs/security.md) lists what Billing protects against, what it leaves to
you, and which tests show it.

## Supported versions

Billing is before 1.0. Fixes go into the latest release only.
