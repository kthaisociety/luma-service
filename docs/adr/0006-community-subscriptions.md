# 0006. The website registers newsletter subscribers in the Community tier

Status: Proposed

## Context
People sign up for the KTHAIS newsletter on the website, answering the Community tier's questions.
Getting them into Luma means a Community membership with those answers. The flow is website frontend
→ website backend → luma-service → Luma. The website backend owns the subscriber record, the email
verification, the consent and any retrying. This service holds the Luma key (PCR 0003) and must never
read the website's database.

Luma's documented API (`public-api.luma.com/openapi.json`, read 2026-12-10) gives the following.
- **`POST /v1/memberships/members/add`** takes `email`, `membership_tier_id`, `registration_answers` and
  `skip_payment`, and answers `{membership_id, status}`. The status is `approved`, `pending`,
  `approved-pending-payment` or `declined`.
  - It takes no names. `contacts/import` takes a name, but "will not set the name of a user once it has
    already been set".
  - Only a 200 is documented, with no idempotency key and no stated behaviour for an email that already
    has a membership.
  - The answer write format differs from what the read side returns. A single-choice `select` or a text
    answer is a string. A multiple-choice `select` is a list with `"multiple": true`.
- **`GET /v1/calendars/contacts/list?query=`** searches names and emails. A contact has one `membership`:
  its tier and status.
  - It leaves out some people, e.g. unsubscribed Community members. Not being listed proves nothing.
- **No subscription status:** nothing in the API returns whether a contact receives the calendar's
  newsletters. Only the `calendar.person.subscribed`/`unsubscribed` webhooks mention it.
- **Rate limit:** 200 requests a minute. A 429 blocks for a minute and carries `Retry-After`.

## Decision
- **The route:** `POST /v1/community/subscribe`, registered outside the `/v1` read group.
  - **Credentials:** it needs `X-Service-Subscribe-Secret`, which equals `LUMA_SERVICE_SUBSCRIBE_SECRET`
    and is compared in constant time.
    - It must differ from the read and tag-write secrets.
    - It opens nothing else, and they don't open it.
  - **Switch:** `LUMA_COMMUNITY_SUBSCRIPTIONS_ENABLED`, `false` by default, independent of
    `LUMA_TAG_WRITES_ENABLED`. Switching it on without the secret fails at boot.
- **The tier** is always `LUMA_COMMUNITY_TIER_ID`. A body with any field not in the contract, a tier ID
  among them, is a 400.
  - The tier must be free: `skip_payment` is never sent, so a paid tier is refused.
  - An approval requirement isn't bypassed; the member is then reported `pending`.
- **Validation, before anything is written,** against the tier's questions as `ListTiers` returns them
  on every request. No list of options is copied here.
  - **The body:** names 1–100 characters (checked, not sent), Luma's own email pattern, lowercased and
    trimmed, `newsletter_consent: true`, at most 16 KiB.
  - **Answers:**
    - no unknown or repeated questions, and every required question answered;
    - no empty or repeated values;
    - exactly one value for a single choice;
    - options matched exactly, with no trimming or case folding.
  - **Question types:** only `select` and the text-like types are written. Answering any other type is
    a 422, and a required question of another type makes the tier unusable (503).
- **Registration** runs in four steps:
  1. **Look up** the email.
     - Already in the Community tier: `already_registered` or `pending`, with nothing written; declined
       is 409.
     - In another tier: 409. A contact has one membership, so adding could move them.
  2. **Add**, never retried. This is its own code path, not the read client's retry loop:
     - a 429 is 503 with Retry-After, as Luma refused it;
     - a transport failure, a 5xx or a 2xx without `membership_id` and `status` may have worked.
  3. **Reconcile** an ambiguous add by looking the email up again, with its own 15-second budget so a
     timed-out add can still be checked.
     - In the Community tier with exactly the submitted answers: reported from that status.
     - Otherwise: `outcome_unknown` (502, `"retry": "manual"`, no `Retry-After`).
       - Repeating isn't proven safe: the lookup before an add can't see every contact, so a repeat may
         add again.
       - A person checks Luma instead.
  4. **Read back** after a clear answer.
     - `registered` only when the contact then reads back as an approved Community member holding
       exactly the submitted answers (`answers_saved: true`).
     - Not visible, read-back failed, or other answers: `unconfirmed` (202). It's not safe to repeat
       either, for the same reason.
     - In another tier: `outcome_unknown`.
     - `already_registered` and an existing `pending` membership never claim the answers were saved:
       nothing was written.
- **Concurrency:** steps 1–4 run under a transaction-level Postgres advisory lock, keyed by a SHA-256
  hash of the normalized email.
  - **Bounds:** it waits at most 10 seconds (503 when busy), and the whole locked registration has a
    60-second deadline.
  - **Connection:** each registration holds one pooled database connection while it runs, so concurrent
    registrations hold one each.
  - **Across instances and crashes:** it holds across replicas. When the context ends, or an instance
    crashes, the transaction rolls back and the lock is released.
  - **Commit failures:** the transaction writes nothing, so a failed commit never overrides what the
    registration did.
  - **Nothing stored:** there's no migration. Luma and the website backend are the records.
  - **What it can't prevent:** the lock only keeps simultaneous requests apart. It can't stop a later
    repeat from adding again for a contact the lookup can't see.
- **No personal data out:** errors and logs carry no names, emails or answers. The lookup's errors drop
  the URL (it holds the email) and Luma's bodies.

## Consequences
- **Consent:** a membership isn't a newsletter subscription. The API can't show whether the person
  receives newsletters, so no response claims it. Nothing here re-subscribes someone who opted out.
- **Names:** they're validated but never reach Luma. Members added this way have the name Luma already
  has, or none.
- **Guarantees that rely on Luma:**
  - **Visible contacts are never written to:** a member of another tier, e.g. the Members tier, whom
    the contacts list shows gets 409 with nothing written.
  - **Hidden contacts depend on Luma:** for one the list doesn't show (e.g. who unsubscribed), the
    service can't know there's a membership. Whether Luma's add then refuses, ignores or moves them is
    unverified.
  - **Membership changes are limited to the add:** the service never calls `update-status`, `remove` or
    `skip_payment`.
- **Email matching:** the lookup searches with `query`, then keeps only a contact whose email is exactly
  the normalized address (ASCII case only).
  - Partial matches, longer addresses, names and Unicode lookalikes are dropped.
  - Two exact matches is an error.
- **The mock's questionnaire:** staging serves production's Community questionnaire from an embedded
  export, `internal/lumamock/data/community-tier-questions.json`: question IDs, labels, settings and all
  options in Luma's order.
  - The mock refuses to start if the file loses a question ID or has a non-select question.
  - Options it gained (Södertörn University) get tag definitions appended last, so no tag ID moves.
- **Unverified upstream behaviour**, to test on a real calendar before production. Production stays
  switched off until then.
  - whether a repeated add for a Community member changes anything, its answers included;
  - what an add does to a member of another tier who isn't on the contacts list;
  - whether `contacts/list?query=` finds a contact by their full email;
  - whether an add re-subscribes someone who unsubscribed;
  - the error statuses Luma actually uses.
- **Cost:** each registration is 3–4 Luma requests (tiers, lookup, add, read-back) against the 200 a
  minute shared with every other caller.
- **Mock:** staging's `members/add` follows the spec's request format, and checks answers against
  production's questionnaire (ADR 0004). Its handling of existing memberships is its own and no evidence
  of Luma's.
- **Before production is switched on:** check that production's `GET /v1/tiers` still has the five
  question IDs the mock uses (`9wix9hco`, `2ariqd6m`, `3sktiffj`, `imcjrjsp`, `gnkczeuz`), with the same
  required and multiple settings.
  - The mock's file is a copy taken on 2026-12-10. Production never reads it: there, validation reads
    Luma's live questions on every request. A stale copy would only make staging disagree with
    production.
