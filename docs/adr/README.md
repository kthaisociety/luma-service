# Architecture decision records

An ADR records a decision about **one part** of the code: what was decided, why, and what it costs. For
conventions that apply to the whole project, see [`../pcr/`](../pcr/).

- One file per decision, numbered: `NNNN-short-title.md`. Never renumber or delete one; a decision that
  changes gets a new ADR, and the old one's status becomes `Superseded by NNNN`.
- Status: `Proposed` (open, still to decide), `Accepted`, or `Superseded by NNNN`.
- Keep them short: Context, Decision, Consequences.

## Index

- [0001](0001-answers-as-string-lists.md) Registration answers are lists of strings
- [0002](0002-community-tier-from-env.md) The Community tier is set by environment
- [0003](0003-tag-writes.md) Tag writes: one tag on given users, behind a second secret and a switch
- [0004](0004-staging-mock-luma.md) Staging runs against an in-process mock of Luma
- [0006](0006-community-subscriptions.md) The website registers newsletter subscribers in the Community tier
