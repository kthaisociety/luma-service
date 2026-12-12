# luma-service

The one KTHAIS service that talks to the [Luma API](https://docs.luma.com). Other services call it instead
of holding their own Luma keys. It reads, and writes only tags and Community memberships, each behind its
own secret and switch.

## API

Everything under `/v1` needs the header `X-Service-Secret: <LUMA_SERVICE_SECRET>`.

| Route | Returns |
|---|---|
| `GET /health` | `{"service":"luma-service","status":"healthy"}`, or 503 if the database is unreachable. No secret needed. |
| `GET /v1/calendar` | the calendar the API key belongs to |
| `GET /v1/events?after=&before=` | `{"events":[…]}`; `after`/`before` optional, RFC 3339 |
| `GET /v1/tiers` | `{"tiers":[…]}`, each with `require_approval` and its registration questions (`required`, `options`, `multiple`) |
| `GET /v1/community/members` | `{"tier_id":"…","members":[…]}`: the Community tier's approved members, their answers and their Luma `tags` (`[{"id","name"}]`, `[]` when none, unmodified) |
| `GET /v1/contact-tags` | `{"tags":[{"id","name"}]}`: the calendar's tag definitions, every page |
| `POST /v1/contact-tags/apply`, `POST /v1/contact-tags/unapply` | body `{"tag_id":"…","user_ids":[1–100 IDs]}` → `{"changed":n,"skipped":n}`. Also needs `X-Service-Write-Secret`, and `LUMA_TAG_WRITES_ENABLED=true` (otherwise 403). 503 when Luma still rate limits after retries ([ADR 0003](docs/adr/0003-tag-writes.md)) |

`POST /v1/community/subscribe` is the exception: it isn't under the read secret. It needs only
`X-Service-Subscribe-Secret` and `LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED=true`, and adds a newsletter
subscriber to the Community tier with their answers, checked against the tier's questions. That secret
opens no other route. `outcome_unknown` and `unconfirmed` mustn't be retried automatically. Contract for the website team: [`docs/api/community-subscription.md`](docs/api/community-subscription.md)
([ADR 0006](docs/adr/0006-community-subscriptions.md)).

Luma failures return 502 with no detail; the detail is in the log.

## Running locally

Needs Go 1.26 and Docker.

```sh
docker compose up -d          # Postgres on 127.0.0.1:5434
cp .env.example .env          # then fill in LUMA_API_KEY, LUMA_COMMUNITY_TIER_ID, LUMA_SERVICE_SECRET
go run ./cmd/api
curl -H "X-Service-Secret: $(grep ^LUMA_SERVICE_SECRET .env | cut -d= -f2-)" localhost:8001/v1/tiers
```

Tests: `make test` (`go vet ./...` and `go test -race ./...`; database tests need `docker compose up -d`). They never call the real Luma API.

The schema is SQL files in `internal/database/migrations/`, applied by the server at startup
([PCR 0006](docs/pcr/0006-sql-migrations.md)).

## Configuration

All from env ([PCR 0001](docs/pcr/0001-config-from-env.md)); see `.env.example`.

| Variable | Secret | |
|---|---|---|
| `DATABASE_URL` | yes | Postgres connection string |
| `LUMA_API_KEY` | yes | Luma calendar API key; required with `LUMA_UPSTREAM=real`, unused with `mock` |
| `APP_ENV` | no | `local`, `staging` or `production`; unset is `production` |
| `LUMA_UPSTREAM` | no | `real` (default) or `mock`: the in-process synthetic calendar, for staging ([ADR 0004](docs/adr/0004-staging-mock-luma.md)); refused in production. Mock mode needs no `LUMA_API_KEY`, and its tier is `calmemtier-mock-community` |
| `LUMA_SERVICE_SECRET` | yes | every caller sends it as `X-Service-Secret` |
| `LUMA_SERVICE_WRITE_SECRET` | yes | only callers allowed to change Luma (orbit) send it as `X-Service-Write-Secret`; must differ from the above; empty refuses every write |
| `LUMA_TAG_WRITES_ENABLED` | no | `true` switches the tag write endpoints on; default `false` |
| `LUMA_SERVICE_SUBSCRIBE_SECRET` | yes | only the website backend sends it, as `X-Service-Subscribe-Secret`; must differ from both secrets above; empty refuses every subscription |
| `LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED` | no | `true` switches `POST /v1/community/subscribe` on (needs the secret above); default `false`. Keep it off in production until the real-Luma checks in ADR 0006 are done |
| `LUMA_COMMUNITY_TIER_ID` | no | the Community tier |
| `HOST`, `PORT` | no | default all interfaces, `8000` |

## Delivery

Like every KTHAIS app ([infrastructure/docs/app-delivery.md](https://github.com/kthaisociety/infrastructure/blob/main/docs/app-delivery.md)):
PRs need a Conventional Commit title; every merge to `main` builds `ghcr.io/kthaisociety/luma-service:sha-<7>`
and deploys it to staging; merging the release PR releases `X.Y.Z` for production.

## Docs

- [`CONTEXT.md`](CONTEXT.md): vocabulary
- [`docs/adr/`](docs/adr/): decisions about one part of the code
- [`docs/pcr/`](docs/pcr/): conventions for the whole project
