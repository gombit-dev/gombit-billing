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

On 2027-01-01, points 2, 3, 4 and 7 were open, and the CI workflow had never run on GitHub.
