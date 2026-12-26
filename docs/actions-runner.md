# Actions runner: design

Status: proposal. Design only, no code. Read with `docs/webhooks/README.md`,
which defines the event envelope, signing, delivery and retries. This document
does not repeat them.

## Decision

forge runs no jobs. It has no runner, no job queue, no workflow files, no
secrets for builds, and no isolation layer. forge is the source of events
and the place results are recorded. Anything that builds, tests or deploys
runs on machines the user owns.

- forge emits signed webhook events about what happens in a repo.
- A user's own runner, on their own machine, receives those events and runs
  whatever they want: builds, tests, deploys.
- The runner reports its result back to forge through the status API (see
  webhooks doc, "Control"). forge only stores and shows that result.

This is the "bring your own runner" model. It keeps forge out of the CI
business, and it means no untrusted code runs on the forge host.

No GitHub Actions format is used anywhere here: no workflow YAML, no `uses:`,
no `.github/` paths, no matrix or expression language. forge does not define a
pipeline at all.

## Trigger model

A runner subscribes to events with a hook (`forge webhook create`, see the
webhooks doc). What triggers a run is a choice the subscriber makes from
these events:

| trigger | event type | filters |
|---|---|---|
| push to a branch | `push` | `branches`, `paths` |
| branch created, deleted, or merged | `branch.created`, `branch.deleted`, `branch.merged` | `branches`, `paths` (merged) |
| tag created or deleted | `tag.created`, `tag.deleted` | none |
| pull request opened, updated, closed, merged | `pull_request.*` (reserved) | open question 2 |
| issue opened, closed | `issue.*` (reserved) | none |

Path filters are the glob filters already in the webhooks design (`paths`,
`branches`). A "manual run" is not an event in forge. A user who wants one
runs their own runner command, or calls `forge events --after` and replays
what they need. forge does not add a trigger endpoint.

Each push produces one `push` event per ref, with `files` and `directories`
for path matching. A runner that needs the full file list reads
`compare_url`.

## Event catalogue

The runner depends on the catalogue as written in the webhooks doc. This
design adds no new event type for the runner itself. The `pull_request.*` and
`issue.*` names are reserved there and must be defined in their own issues.
Until they are, a runner gets push, branch, tag, repo and member events only.

Events that a runner needs and that are not yet defined:

- `pull_request.opened`, `.updated`, `.closed`, `.merged`. Needed for PR
  checks. Their data schema and the `head` and `base` shape must be settled
  before the PR issue closes (open question 2).
- `issue.opened`, `issue.closed`. Needed for issue automation only. Not
  required for any run in this design.

## Delivery and retries

Unchanged from the webhooks design. Signed `POST` with `X-Forge-Signature-256`,
retries on `5xx`, `408`, `425`, `429`, and timeouts, backoff up to eight
attempts, ordering by `seq` per hook, and the pull feed as recovery:

```sh
forge events demo --after "$LAST_SEQ" --json
```

A runner must be idempotent on `X-Forge-Event-Id`. Duplicate deliveries are
expected.

## Results and status

A runner reports each result with the status API from the webhooks design:

`POST /api/repos/:name/statuses/:sha` with `{context, state, url, description}`,
where `state` is `pending`, `success`, `failure` or `error`. It needs a token
that can write to the repo. The call emits `status.updated`, so other runners
and the UI can follow the result.

The status API is its own issue, and it is required before a runner can show
results on a commit. Until it exists, runners report to their own systems.

The UI shows statuses per commit, next to branches and PRs. The CLI shows
them with `forge status list REPO SHA [--json]`. This command belongs to the
status API issue, not to this design.

## Security

- Secrets: none in forge for runs. A runner keeps its own credentials on its
  own machine. forge stores only the webhook secret (see webhooks open
  question 1).
- Untrusted code: forge never runs code from a push or PR. A runner must
  treat PR events from outside the owner as untrusted and must not run them
  with credentials that can deploy. Enforcing that is the runner's job. forge
  supplies the author in the event, and does nothing more.
- Private repos: a hook on a private repo sends file paths and commit
  subjects to its URL. Only the owner may create one (webhooks open
  question 2).
- Network: the hook target goes through the SSRF rules in the webhooks design.
  A runner on the LAN needs an explicit `FORGE_WEBHOOK_ALLOWED_NETS` entry.
- Tokens: a runner that reads the pull feed or posts statuses uses a forge
  token, passed through an environment variable or a config file, never as
  an argument.

## CLI

No `forge run` commands. The CLI surface is the one the webhooks design
already defines (`forge webhook ...`, `forge events`, `forge compare`), plus
the status command once the status API exists. Every command has `--json` and
returns non-zero on failure. CLI parity with the UI applies to each.

## Implementation issues

None are opened by this design. The owner decided the scope: forge is
webhooks-only. Work follows the webhooks plan. The status API and the
`pull_request.*` and `issue.*` event definitions are the two follow-ups this
design depends on.

## Open questions

1. **Runner identity and token scope.** A runner reads the feed and posts
   statuses. Use an ordinary user token, or a new token type limited to
   read-events and write-status on named repos?
2. **Pull request event shape.** Which fields go in `pull_request.*` (head and
   base refs, shas, author, draft state, labels)? Is `pull_request.updated`
   fired on each push to the PR branch, or only on a new head sha?
3. **Status ownership.** Should `status.updated` be the only way to see
   results, or should forge also show the runner's `url` on the PR page?
4. **Manual runs.** Is there any forge-side trigger for a rerun? The current
   design says no. Do owners want a "redeliver" button in the UI that replays
   a push event to one hook?
5. **Fork and outside PRs.** Does forge flag events from authors who are not
   repo members, so a runner can skip them without parsing author rules
   itself?
6. **Retention of status history.** Statuses per commit: keep forever, or with
   the 30 day event retention?
