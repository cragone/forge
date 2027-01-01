# forge webhooks: design

Status: proposal. Nothing here is built yet. Owner approval needed on the
open questions at the end.

forge replaces GitHub, so it is the source of events. Other tools (CI,
builders, deploy runners, chat bots) subscribe to forge. Nothing in this design
talks to GitHub or copies GitHub's payload shapes.

## Goals

A third party can track, by machine, what happens in a repo:

- which branches are pushed, created, deleted, and merged;
- which files and directories each push or merge changed;
- repo and member changes.

They can do it three ways, all with the same event shape:

1. **Push**: forge POSTs signed JSON to their URL (outbound webhooks).
2. **Pull**: they poll an ordered event feed with a cursor. No public
   endpoint needed. This is also the recovery path after downtime.
3. **CLI**: every function below is a `forge` subcommand with `--json`.

## Event envelope (schema version 1)

Every delivery, feed item and CLI output is this object. Schema:
`schemas/envelope.schema.json`.

```json
{
  "schema_version": 1,
  "id": "0b0c8a3e-6c2f-4d0e-9d57-1f6f6e0a7a11",
  "type": "push",
  "created_at": "2026-12-26T10:15:00Z",
  "seq": 42,
  "repo": { "name": "demo", "private": false, "default_branch": "main",
            "url": "https://git.example.com/demo.git" },
  "actor": { "name": "alice" },
  "text": "alice pushed 2 commits to main in demo",
  "data": { }
}
```

- `id`: unique per event. The same on every retry and redelivery. Consumers
  de-duplicate on it.
- `seq`: per-repo, strictly increasing, gap-free. A gap means a missed event.
- `text`: one-line summary for chat tools.
- New fields may be added within a version. Consumers must ignore unknown
  fields. Removing or retyping a field bumps `schema_version`, and forge
  delivers both versions side by side for one release before dropping the old.

## Event types

| type | when | data schema |
|---|---|---|
| `ping` | a hook is created or pinged | `ping.schema.json` |
| `push` | each accepted ref update (branch or tag) | `push.schema.json` |
| `branch.created`, `branch.deleted` | a branch ref appears or goes | `ref-change.schema.json` |
| `branch.merged` | a push brought another branch's tip into the pushed branch | `branch-merged.schema.json` |
| `tag.created`, `tag.deleted` | a tag ref appears or goes | `ref-change.schema.json` |
| `repo.created`, `repo.updated`, `repo.deleted` | repo lifecycle | `repo-event.schema.json` |
| `member.added`, `member.removed` | membership changes | `member.schema.json` |
| `pull_request.opened`, `.updated`, `.closed`, `.merged` | pull request lifecycle; `.updated` only when the head commit changes | `pull-request.schema.json` |
| `issue.opened`, `issue.closed` | issue lifecycle (not pull requests) | `issue.schema.json` |
| `status.success`, `status.failure` | a runner reports a result ([notifications](../notifications.md)) | `status.schema.json` |
| `card.due_soon`, `card.overdue` | a card's date is near or has passed | `card.schema.json` |
| `secret.updated`, `secret.deleted` | a repo secret is set or rotated, or deleted (name only, never the value) | `secret-event.schema.json` |

A push that creates a branch emits `push` then `branch.created`, same `seq`
order, in one transaction. Deleted refs emit `push` (with `deleted: true`)
then `branch.deleted`.

`repo.deleted` is not emitted yet: deleting a repo removes its event rows, so it
needs a retained outbox first. Reopening a pull request or issue emits no event.
`status.*` comes from runner reports
and is not tied to a commit unless the report names one.

### Changed files and directories

`push` and `branch.merged` carry `files` (status plus path, renames with
`old_path`) and `directories` (every directory containing a change, parents
included, root as `"."`).

- For an update: the diff `before..after` (`git diff --name-status -M`, with
  external diff and textconv off, as the read API already does).
- For a new branch: the diff from the merge base with the default branch.
- `files` is capped at 1000 and `commits` at 50. `*_truncated` says so.
  `directories` is always complete. Fetch the full list from
  `compare_url` (`GET /api/repos/:name/compare?base=&head=`, new).

### What "merged" means

forge has no pull requests yet, so a merge is detected from history. After a
push updates branch `R` from `O` to `N`, for every other branch `B` with tip
`T`: if `T` is an ancestor of `N` and not an ancestor of `O`, emit
`branch.merged` (`branch: B`, `into: R`). `merge_type` is `fast_forward` when
`T == N`, else `merge_commit`.

Limits, stated plainly: squash and rebase merges leave no ancestry and are not
detected. At most 200 branches are checked per push. When pull requests are
built, `pull_request.merged` is the exact signal and `branch.merged` stays.

## How forge sees pushes

`gitAccess` only sees the HTTP status of `git-receive-pack`, not which refs
changed. Parsing the request body is unreliable, because git can accept some
refs and reject others.

Proposal: a forge-managed `post-receive` hook, set with
`GIT_CONFIG_KEY_n=core.hooksPath` in the CGI environment next to the existing
`http.receivepack` keys. The hook execs the forge binary with fixed arguments.
It reads `old new ref` lines from stdin, validates each against `refRe` and
the sha pattern, and writes events to the outbox. The pusher's name is passed
by forge through the CGI environment, never taken from the client. User input
never reaches a shell.

## Outbound delivery

### Request

```
POST <hook url>
Content-Type: application/json
User-Agent: forge-webhooks/1
X-Forge-Event: push
X-Forge-Delivery: <delivery id>          # unique per attempt series
X-Forge-Event-Id: <event id>             # idempotency key, stable
X-Forge-Attempt: 1
X-Forge-Signature-256: t=1766744100,v1=<hex hmac>
```

Body: the envelope, compact JSON. `Idempotency-Key` is also sent with the event
id, for tools that look for it.

### Signature

`v1 = hex(HMAC-SHA256(secret, "<t>." + raw_body))`. `t` is Unix seconds at
signing time, re-signed on every attempt.

Receiver rules:

1. Parse `t` and `v1` from the header.
2. Reject if `|now - t| > 300` seconds (stale or replayed).
3. Recompute over the **raw** bytes. Compare in constant time.
4. Reject on any mismatch. Respond `401`.
5. De-duplicate on `X-Forge-Event-Id`. A valid signature does not stop a
   replay inside the 5 minute window. Idempotency does.

A hand-signed example, for testing a receiver:

```sh
SECRET='<WEBHOOK_SECRET>'
BODY='{"schema_version":1,"id":"0b0c8a3e-6c2f-4d0e-9d57-1f6f6e0a7a11","type":"ping","created_at":"2026-12-26T10:15:00Z","seq":1,"repo":{"name":"demo","private":false,"default_branch":"main","url":"https://git.example.com/demo.git"},"actor":{"name":"alice"},"text":"ping","data":{"webhook_id":1}}'
T=$(date +%s)
SIG=$(printf '%s.%s' "$T" "$BODY" | openssl dgst -sha256 -hmac "$SECRET" -hex | sed 's/^.* //')
curl -sS -X POST https://ci.example.com/hooks/forge \
  -H 'Content-Type: application/json' \
  -H 'X-Forge-Event: ping' \
  -H 'X-Forge-Event-Id: 0b0c8a3e-6c2f-4d0e-9d57-1f6f6e0a7a11' \
  -H "X-Forge-Signature-256: t=$T,v1=$SIG" \
  --data-binary "$BODY"
```

`forge webhook verify` does the same check offline (see CLI).

### Spool, then acknowledge

The receiver should write the event to disk or a queue and answer `202`
before doing any build work. forge waits 10 seconds for a response and does
not read the body.

### Response codes and retries

| response | forge does |
|---|---|
| `2xx` | success, done |
| `3xx` | not followed, counts as failure |
| `408`, `425`, `429`, `5xx`, timeout, connection error | retry |
| `410` | disable the hook, no retry |
| other `4xx` | failure, retry (a receiver bug may be fixed) |

Backoff between attempts, with up to 20% jitter: 10s, 30s, 2m, 10m, 30m, 1h,
3h, 6h. Eight attempts, about 11 hours, then the delivery is `failed`.
`Retry-After` (seconds) on `429` or `503` is honoured up to 1 hour. A hook
with 50 consecutive failed deliveries and no success for 7 days is disabled
and a `webhook.disabled` audit event is written.

Ordering: deliveries to one hook run one at a time in `seq` order. A failing
event blocks later ones for that hook up to its retries, then is marked failed
and the queue moves on. Consumers use `seq` to spot the gap and fetch the
feed.

### Delivery log

Every attempt is stored: time, attempt number, status code, duration, error
text, first 1 KiB of the response body. Kept 30 days. Request bodies are
rebuilt from the event, not stored twice. Secrets never appear in logs.

### Network safety (SSRF)

forge resolves the hook host and dials the resolved IP itself. By default it
refuses loopback, link-local, private and metadata ranges, checked after
redirects (there are none) and after DNS. Operators allow specific networks
with `FORGE_WEBHOOK_ALLOWED_NETS` (CIDRs), for a CI on the same box or LAN.
Only `https` is accepted unless the target is in that allow-list. Hook URLs
may not contain credentials.

### Secrets

Each hook has its own random secret (32 bytes, base64url), shown once at
create and on rotate. forge must be able to sign, so it cannot store only a
hash. See open question 1. Rotation keeps the old secret valid for 24 hours;
deliveries during that time carry two signatures,
`v1=<new>,v1=<old>`, and receivers accept either.

## Pull feed (no public endpoint)

`GET /api/repos/:name/events?after=<seq>&limit=100&type=push,branch.merged`

- Auth: any token that can read the repo (private repos answer `404` to
  others, like the rest of the API).
- Response: `schemas/event-feed.schema.json`. Ordered by `seq`.
- `?wait=30` long-polls up to 30 seconds for new events.
- If `after < oldest_seq - 1`, events were pruned: resync from the repo and
  start at `oldest_seq`. Events are kept 30 days.

Recovery after downtime: read `last_seq` you stored, call the feed with
`after=last_seq`. Webhook retries cover short outages. The feed covers long
ones. Both give the same ids, so a consumer de-duplicates safely.

## Management API

All need a token, and the caller must own the repo or be an admin. Private
repos answer `404` to others. Bodies are capped at 1 MiB like the rest of
`/api`. Errors are `{"error": "..."}`.

| method and path | purpose | success |
|---|---|---|
| `GET /api/repos/:name/webhooks` | list (no secrets) | 200 |
| `POST /api/repos/:name/webhooks` | create, returns the secret once | 201 |
| `GET /api/repos/:name/webhooks/:id` | show | 200 |
| `PATCH /api/repos/:name/webhooks/:id` | change url, events, filters, active | 200 |
| `DELETE /api/repos/:name/webhooks/:id` | delete | 204 |
| `POST /api/repos/:name/webhooks/:id/ping` | send a `ping` | 202 |
| `POST /api/repos/:name/webhooks/:id/rotate-secret` | new secret, shown once | 200 |
| `GET /api/repos/:name/webhooks/:id/deliveries` | delivery log, newest first | 200 |
| `POST /api/repos/:name/webhooks/:id/deliveries/:did/redeliver` | resend the same event id | 202 |
| `GET /api/repos/:name/events` | pull feed | 200 |
| `GET /api/repos/:name/compare?base=&head=` | files and commits between refs | 200 |

Create and update bodies: `schemas/webhook-config.schema.json`. Limits: 20
hooks per repo. Validation at the boundary: `url` parsed and checked as above,
event names from the fixed list, globs are `path.Match` style, capped in
count and length, never passed to a shell.

Filters: `branches` applies to `push`, `branch.*`. `paths` applies to `push`
and `branch.merged`: delivered only if a changed file matches. Filtering
happens at delivery time, but `seq` is still per repo, so a filtered hook sees
gaps. Receivers that use filters should treat gaps as normal and use the feed
(with the same filters) only to recover.

## Control: reporting back and triggering

forge stays out of running builds. CI reports results back through a native
status API, in its own issue (`status.*` is reserved). Sketch:

- `POST /api/repos/:name/statuses/:sha` with `{context, state, url,
  description}`, token auth, writers only. State is one of `pending`,
  `success`, `failure`, `error`.
- Emits `status.updated`, so other tools can follow the result.

Triggering builds is the receiver's job: it gets `push`, decides, and runs
its own pipeline. forge needs no deploy or restart endpoints.

## CLI

The style guide requires a CLI equal to the API. Today forge has only
admin flags that talk to the database directly. A remote client is needed
first (open question 3). Commands, all with `--json`, tokens from
`FORGE_TOKEN` or the config file, never an argument:

```
forge webhook list <repo>
forge webhook create <repo> --url URL --events push,branch.merged [--branch GLOB] [--path GLOB]
forge webhook show|delete|ping|rotate-secret <repo> <id>
forge webhook update <repo> <id> [--url ..] [--events ..] [--active=false]
forge webhook deliveries <repo> <id> [--status failed]
forge webhook redeliver <repo> <id> <delivery-id>
forge webhook verify --secret-env FORGE_WEBHOOK_SECRET --header H --body-file F
forge events <repo> [--after SEQ] [--type T] [--follow]
forge compare <repo> BASE HEAD
```

`forge events --follow` prints one JSON envelope per line. Piped into a
script, it is a working pipeline with no public endpoint:

```sh
forge events demo --type push --follow --json | while read -r ev; do
  # run a build for the pushed sha
done
```

## Bring your own pipeline

1. Run a small receiver on your own host. It checks the signature, appends the
   raw body to a spool directory, and answers `202`.
2. Create the hook: `forge webhook create demo --url https://ci.example.com/hooks/forge --events push`.
   Store the secret in your receiver's environment.
3. A runner loop reads the spool, de-duplicates on event id, skips events
   whose `seq` is older than the newest one already built for that branch,
   fetches `after`, runs your build, and reports the state with the status
   API once it exists.
4. On start, call `forge events demo --after <last_seq>` to catch up.

## UI

A repo Settings tab lists hooks, shows delivery logs with a redeliver button,
and rotates secrets. Built from `web/src/ui/` pieces, no new packages. Each
action maps to a CLI command above.

## Storage

One migration, five tables:

- `webhooks` (repo_id, url, events, branches, paths, active, secret fields,
  failure counters)
- `repo_events` (repo_id, seq, id, type, payload, created_at; unique on
  repo_id and seq). `seq` is taken inside the transaction with a per-repo
  counter row lock.
- `webhook_deliveries` (webhook_id, event_id, state, attempt, next_attempt_at,
  last status and error). A worker claims rows with `FOR UPDATE SKIP LOCKED`,
  so it is safe to run several forge processes.
- `webhook_attempts` (delivery log).
- Retention: a loop like `auditRetentionLoop` prunes events and logs at 30
  days.

Delivery is an outbox: the event row and delivery rows commit together, so a
crash never loses an event. A worker sends after commit.

## Audit and threat model additions

- Audit events: `webhook.create`, `webhook.update`, `webhook.delete`,
  `webhook.rotate`, `webhook.disabled`. Never the secret or URL query string.
- Threat model: add SSRF, secret storage, replay, and event content on private
  repos (a hook on a private repo sends file paths and commit subjects to its
  URL, so only the owner may add one).

## Implementation plan (separate issues and PRs)

1. Event outbox, `repo_events`, post-receive hook, feed and compare API.
2. Webhook management API, signing, delivery worker, retries, logs, SSRF.
3. Remote CLI client and `forge webhook` / `forge events` commands.
4. UI settings tab.
5. `branch.merged` detection.
6. Status API.

Tests per PR: signature valid, wrong secret, tampered body, stale timestamp,
replay (duplicate id); every event validated against its schema; retry and
backoff with a fake clock; SSRF refusals; filters; ordering and gaps.

## Open questions

1. **Secret storage.** Signing needs the raw secret. Options: encrypt it with
   AES-GCM under a key from `FORGE_WEBHOOK_KEY_FILE` (stdlib only,
   recommended), or store plain in Postgres. Which?
2. **Who may add hooks.** Repo owner only (recommended), or members too?
3. **Remote CLI.** Add a `forge` client in this binary behind subcommands
   (recommended), or a separate `cmd/forge`? The existing flags stay.
4. **Retention.** 30 days for events and logs, and 20 hooks per repo are my
   defaults. Change them?
5. **Allow-list default.** Empty (all private ranges blocked), as proposed?
