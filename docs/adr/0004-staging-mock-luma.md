# 0004. Staging runs against an in-process mock of Luma

Status: Proposed

## Context
Staging needs a Luma calendar it may write tags to, so it can't use the real one. A separate test
calendar needs its own Luma Plus subscription, which we don't expect to get. Orbit's demographics and tag
sync have to be testable on staging all the same.

## Decision
- **The switch:** `LUMA_UPSTREAM=mock` swaps the real Luma API for `internal/lumamock`, a stateful
  imitation of the endpoints this service uses: calendar, events, tiers, contacts (with tier and status
  filters), contact tags, apply and unapply.
  - It speaks Luma's wire format and cursor pagination, so the real client, its retries and every handler
    run unchanged.
  - Apply and unapply change the mock's state, so the next read sees them.
- **No network:** the mock is never served on a port. The client's requests go to it through an
  in-process `http.RoundTripper`, so mock mode can't reach Luma, and a real `LUMA_API_KEY` isn't used even
  if one is set.
  - The service's own API, secrets, write secret and `LUMA_TAG_WRITES_ENABLED` switch are unchanged.
- **The data:** a deterministic synthetic seed, made up (Test Member NN, example.com), held in memory and
  reset on every start: 27 people, 24 of them approved Community members (tier
  `calmemtier-mock-community`).
  - It uses the real questions, options and tag catalog, and covers correct, wrong and missing tags,
    unmanaged tags, missing registration data, and pending, declined and other-tier memberships.
  - Luma's API doesn't expose newsletter subscription, so neither does the mock.
- **Fail closed:**
  - `APP_ENV` is local, staging or production; unset means production.
  - Mock mode is refused in production, and only serves its own tier.
  - Real mode (the default) still requires `LUMA_API_KEY` and `LUMA_COMMUNITY_TIER_ID`.

## Consequences
- Staging exercises the whole path, Orbit to luma-service to "Luma", including writes, on data that
  belongs to nobody. Writes vanish on restart, so a redeploy resets staging.
- Staging can't catch differences between the mock and the real API. The mock follows the live response
  format (answers carry both `value` and `answer`) and Luma's published spec. Production's first runs are
  dry-runs for this reason.
- `LUMA_API_KEY` stays a declared secret for every environment; staging's value is an unused placeholder.
