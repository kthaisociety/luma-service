# Community subscription API (for the website backend)

The website backend calls this to register a newsletter subscriber in KTHAIS's Luma **Community**
tier, with their registration answers. Only the website backend calls it; never call it from browser
JavaScript. Machine-readable version: [`community-subscription.openapi.yaml`](community-subscription.openapi.yaml).
Design and reasons: [ADR 0006](../adr/0006-community-subscriptions.md).

```
website frontend → website backend → luma-service → Luma
```

## Endpoint

`POST /v1/community/subscribe`

- **Base URL:** luma-service on `dokploy-network`, e.g. `http://<luma-service app>:8000`. It isn't public.
- **Content-Type:** `application/json`; at most 16 KiB.
- **Authentication:** `X-Service-Subscribe-Secret: <secret>`.
  - The secret is the website backend's own, in OpenBao per environment. Keep it server-side.
  - It works on this endpoint only, and the other luma-service secrets don't work here.
- **Off by default:** the endpoint is switched off until `LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED=true`
  (403 `subscriptions_disabled` until then).

## Request

```json
{
  "first_name": "Jane",
  "last_name": "Doe",
  "email": "jane@example.com",
  "newsletter_consent": true,
  "answers": [
    {"question_id": "9wix9hco", "values": ["Female"]},
    {"question_id": "2ariqd6m", "values": ["KTH Royal Institute of Technology"]},
    {"question_id": "3sktiffj", "values": ["2028"]},
    {"question_id": "imcjrjsp", "values": ["Master's Programme, Machine Learning"]},
    {"question_id": "gnkczeuz", "values": ["Machine Learning", "Cybersecurity & AI Safety Engineering"]}
  ]
}
```

| Field | Type | Rules |
|---|---|---|
| `first_name`, `last_name` | string | required; 1–100 characters after trimming; no control characters. Checked but **not sent to Luma** (see limitations) |
| `email` | string | required; trimmed and lowercased; at most 254 characters; must match Luma's email pattern. You must have verified that the person owns it |
| `newsletter_consent` | boolean | required, must be `true`. You record the consent (time, wording); this is only a guard |
| `answers` | array | at most 50; one per question |
| `answers[].question_id` | string | a question of the Community tier; no repeats |
| `answers[].values` | string[] | always a list. One value for single-choice and text questions, one or more for multiple-choice. No empty or repeated values |

- **No other fields:** any other field, at any level, is a 400. This includes any tier ID: the tier is
  always the configured Community tier.
- **Answers are checked against the tier's questions as they are in Luma right now:**
  - every required question must be answered;
  - a select value must be one of the question's options **exactly**, with the same case, spacing and
    punctuation. Nothing is corrected or mapped.
  - Only `select` and text-like questions (`text`, `url`, social handles) can be answered. If the tier
    gains a required question of another type, registrations stop with 503 until this service supports
    it.

### Getting the questions and options

Build the form from the live schema rather than copying options. With the read secret (ask the platform
team; it isn't the subscribe secret), the response contains only the tier definitions, with no member
data:

```sh
curl -s -H "X-Service-Secret: $LUMA_SERVICE_SECRET" http://<luma-service>/v1/tiers \
  | jq '.tiers[] | select(.id == "<LUMA_COMMUNITY_TIER_ID>")
        | {id, require_approval, questions: [.questions[] | {id, label, type, required, multiple, options}]}' \
  > community-questions.json
```

Re-export when Growth changes the form in Luma. An answer with a removed option starts failing with 422.

## Responses

Every response is JSON. Errors are `{"error": "<code>", "message": "…"}`, and only messages for 400 and
422 are meant to be shown to the person.

| HTTP | Body `status` / `error` | Meaning | What to do |
|---|---|---|---|
| 200 | `registered` | Luma created the membership and it reads back as an approved Community member with exactly the answers sent (`answers_saved: true`) | done |
| 200 | `already_registered` | already an approved Community member; nothing was written and their answers weren't changed (`answers_saved: false`) | done |
| 202 | `pending` | a Community membership waits for approval or payment. `answers_saved` says whether it holds the answers sent (false when it existed already) | done; don't retry |
| 202 | `unconfirmed` | Luma accepted the add, but the service couldn't read back a Community membership with these answers: Luma's contacts list leaves the person out (e.g. someone who once unsubscribed), the read-back failed, or the answers differ | **don't retry automatically**: a repeat may add again. Flag it; a person checks in Luma |
| 400 | `invalid_request` | bad JSON, unknown field, wrong Content-Type, too large, bad name or email, no consent | fix the request; don't retry as-is |
| 401 | `unauthorized` | missing or wrong `X-Service-Subscribe-Secret` | check configuration |
| 403 | `subscriptions_disabled` | switched off in this environment | don't retry until it's switched on |
| 409 | `membership_conflict` | the email is in another tier (e.g. a KTHAIS team member), or its Community membership was declined. Nothing changed | don't retry; handle by hand if needed |
| 422 | `invalid_answers` | an answer doesn't fit the tier; `question_id` names the question | fix the answer; re-export the schema |
| 502 | `luma_request_failed` | Luma failed or refused a request | retry later with backoff |
| 502 | `outcome_unknown` | the membership request may or may not have taken effect (timeout, Luma 5xx, or Luma said yes but the person reads back in another tier) and a check couldn't tell. Has `"retry": "manual"` and no `Retry-After` | **don't retry automatically**: a repeat may add again. Flag it for a person to check in Luma |
| 503 | `temporarily_unavailable` | Luma is rate limiting, another request for the same email is running, or the Community tier can't take registrations. Has `Retry-After` (seconds) | retry after `Retry-After` |

Success bodies are `{"status", "answers_saved", "membership_status"}`:
- `answers_saved` is true only when a read-back showed exactly the answers sent;
- `membership_status` is Luma's own status (`approved`, `pending`, `approved-pending-payment`), present
  when known.

Example: `{"status": "registered", "answers_saved": true, "membership_status": "approved"}`.

Example 422:

```json
{"error": "invalid_answers", "message": "invalid answer to \"Expected graduation year\": not one of the options", "question_id": "3sktiffj"}
```

## Retries and idempotency

- **Same-email requests:** requests for the same email are serialized across every luma-service
  instance, and each checks Luma before writing. Luma has no idempotency key, so this check is the only
  protection.
- **That check can't see everyone:** Luma's contacts list leaves some people out (e.g. ones who
  unsubscribed). For them a repeat sends a second add, and what Luma does with it hasn't been verified.
- **Retry automatically only these:**
  - `503 temporarily_unavailable`, after `Retry-After`. Nothing was written.
  - `502 luma_request_failed`, with backoff. It happens before or instead of an add Luma refused.
- **Never retry automatically:** `outcome_unknown` and `unconfirmed`. Mark the subscriber for a person
  to check in Luma.
- **Never retry unchanged:** 400, 401, 403, 409 or 422.
- **Repeats after success are harmless:** a repeat after `registered`, `already_registered` or `pending`
  answers `already_registered` or `pending` without writing, as long as the person stays visible to
  Luma's contacts list.
- **Keep your own state:** you own the durable delivery. Store the subscriber and their consent first,
  then call this, and keep retrying from your own queue. luma-service keeps nothing.
- **Rate limit:** each registration costs up to 4 Luma requests from a budget of 200 a minute, shared
  with other KTHAIS services. Send registrations one at a time, not in bursts.

## Membership is not a newsletter subscription

A `registered` response means **a Community membership exists in Luma**. It doesn't confirm that the
person receives KTHAIS newsletters:
- Luma's API has no way to read whether a contact is subscribed to the calendar's emails.
- This service never re-subscribes someone who opted out.

Show the person "you're signed up" based on your own record, not as proof of Luma delivery.

## Known Luma limitations

- **No names:** Luma's add-member endpoint doesn't accept names. Contacts created this way show
  whatever name Luma already has for that email, or none. The names you send are validated only.
- **Answers on repeats:** a repeat for an existing member doesn't update their answers
  (`answers_saved: false`).
- **Other tiers:** a KTHAIS team member (Members tier) whom Luma's contacts list shows is refused with
  409 and nothing changes. One it doesn't show can't be detected beforehand; what Luma's add does to
  them is unverified, which is one reason production stays off until tested.
- **Contacts Luma leaves out:** the contacts list leaves out some people (e.g. unsubscribed members).
  For them, the service can't confirm the result: `unconfirmed`, or `outcome_unknown` after a failure.
- **Not yet tested against real Luma:** the following have only been tested against the staging mock.
  Production stays off until a controlled test has checked them.
  - what Luma does when the email already belongs to the Community tier or another tier;
  - what happens to people who unsubscribed;
  - whether membership subscribes someone to newsletters.

## Website backend responsibilities

1. Verify email ownership (e.g. a confirmation link) before calling.
2. Record explicit newsletter consent: what was agreed to and when.
3. Store the subscriber, call this endpoint, and retry from durable storage as above.
4. Keep the subscribe secret server-side only, in OpenBao. Never log it.
5. Don't log answers or emails from luma-service responses; responses don't echo them anyway.

## Staging

Staging's luma-service runs against an in-process mock of Luma (`LUMA_UPSTREAM=mock`), so nothing reaches
real Luma.
- **The mock:** it serves production's Community questionnaire (`GET /v1/tiers`): the same question IDs,
  settings and every option in Luma's order, e.g. all 245 programmes and Södertörn University. Members
  you register appear in `/v1/community/members` until the next deploy resets it.
  - Options must match exactly, as in production: no case, whitespace or dash differences (`–` isn't
    `-`).
  - Build the form from `/v1/tiers`, not from a copy, so it follows Luma when options change.
- **Example data:** use made-up people with `example.com` emails.
- **Existing seeded emails:** `member01@example.com` is already a Community member, so you get
  `already_registered`. `member25@example.com` is in the Members tier, so you get 409.
- **Setup:** staging needs `LUMA_SERVICE_SUBSCRIBE_SECRET` (in OpenBao) and
  `LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED=true`, set by the platform team in `deployments`.
