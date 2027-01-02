# Releasing

A version is released when every line below is done for the same commit. Write the date, the
commit and who did it next to each one in the release notes.

1. `make check` passes, and so does the check "Required" of the CI workflow.
2. The workflow "Stripe sandbox" passes, or `scripts/test-sandbox.sh --setup` on your machine.
3. `scripts/test-sandbox.sh --interactive` passes: somebody has paid, switched and canceled on
   Stripe's own pages.
4. The [restore procedure](operations.md#restore-a-backup) was followed once, with test mode.
5. Every row of [Stripe facts](references/stripe.md) was checked for the pinned version, and
   [compatibility](compatibility.md) is right.
6. In [CHANGELOG.md](../CHANGELOG.md), "Unreleased" has become the version. It says whether a
   migration, an activation or another webhook endpoint is needed.
7. The decisions in `docs/adr/` are accepted.

Then tag the commit as `v0.1.0` and push the tag. Go modules cannot be replaced after that: a
mistake needs a new version. The example is a module of its own and is not released.

## State of v0.1.0

On 2027-01-01, points 2, 3, 4 and 7 were open. Private vulnerability reporting was off in the
settings of the GitHub repository, and [SECURITY.md](../SECURITY.md) needs it.

### What the first sandbox run has to settle

These are assumptions about Stripe that stripe-mock cannot confirm:

- a restricted key with exactly the permissions in the README is enough, also for reading the
  account and the payment method configuration;
- after a payment, the subscription has the card as its payment method;
- whether customers can remove their last card in the Portal, and what the subscription looks
  like then;
- what the lines of a paid invoice look like for a first payment, a renewal and a switch: the
  price, the period, and a parent that names the subscription (S32). Billing grants nothing if it
  does not recognize them, so a mistake here would take the plan from paying customers.
  `TestSandboxRenewal` and `TestSandboxSwitch` check it;
- that Stripe charges a renewal within the three hours of the [grace](adr/008-proof-of-payment.md),
  and that the invoice is not `attempted` before;
- that writing an invoice off makes the subscription `active` again (S31);
- whether canceling in the Portal sets `cancel_at` or `cancel_at_period_end`;
- the state after a switch whose payment fails, and after one in the hour before a renewal is
  charged;
- whether the credit for a period that nobody has paid for can settle a later invoice, which
  Billing would take for a payment. `TestSandboxCarriedCredit` fails if it can, and
  [ADR-008](adr/008-proof-of-payment.md#open-question-credit-for-time-that-nobody-has-paid-for)
  says what follows from that;
- what Stripe lists for a deleted customer;
- whether an account with [Managed Payments](https://docs.stripe.com/payments/managed-payments/set-up)
  uses them for a Checkout session that does not mention them. Then Billing has to turn them off.
