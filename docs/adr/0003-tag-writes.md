# 0003. Tag writes: one tag on given users, behind a second secret and a switch

Status: Proposed

## Context
growth-portal keeps the Community's managed Luma tags in line with members' registration answers. The
taxonomy and the decision about which tag goes on whom are growth-portal's. This service holds the Luma
key, so the writes have to go through it (PCR 0003). A wrong write changes real members' tags, so writing
must be harder than reading.

## Decision
- `GET /v1/contact-tags` lists the calendar's tag definitions.
- `POST /v1/contact-tags/apply` and `/unapply` take `{tag_id, user_ids}` (1–100 IDs, duplicates dropped)
  and call Luma's endpoints of the same name.
  - Tags are addressed by ID, never by name, so a renamed tag can't be matched by accident.
  - The service does no taxonomy or prefix logic, and creates or deletes no tag definitions.
- **Writes need both `X-Service-Secret` and `X-Service-Write-Secret`.**
  - The write secret is its own value (`LUMA_SERVICE_WRITE_SECRET`, which must differ from the read
    secret), held only by growth-portal.
  - An empty write secret refuses every write.
- **`LUMA_TAG_WRITES_ENABLED`**, `false` by default, switches writes on. While off, writes answer 403
  whatever the secrets.
- **Rate limits:** the Luma client retries 429 and 503, at most 4 attempts in all. It waits Luma's
  `Retry-After`, or backs off starting at 2 seconds, and never more than 30 seconds per wait. It stops
  when the caller gives up.
  - Retrying is safe: Luma refuses these before doing anything, and applying or unapplying twice changes
    nothing more.
  - Still limited after that, the endpoint answers 503 with `Retry-After`, so the caller can tell it apart
    from a failure (502).

## Consequences
- Turning writes on in an environment is a reviewed config change in `deployments`, plus a secret in
  OpenBao.
- Staging must use a test calendar's key: with the switch on, staging writes to whatever calendar its key
  belongs to.
- Nothing here creates tag definitions. A caller that needs a missing one fails until it's created in
  Luma.
