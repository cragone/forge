# forge threat model

Working document for the security hardening in issue #17. Values marked
"owner default" were set by the owner and should be reviewed before a wider
rollout.

## Assets
- Repository contents, including private repos.
- Access tokens. Only their SHA-256 hashes are stored.
- Passwords for forge's own login. Only salted PBKDF2-SHA256 hashes are stored.
- The audit log.
- The host the server runs on (the repos directory and the database).

## Actors
- Anonymous clients: can clone and browse public repos.
- Token holders: can push to repos they own or are members of, and create repos.
- Network attackers: can send arbitrary requests to the public hostname.
- Browsers behind the login gate: reach forge only through the configured login provider (or a forge token).
- The service user on the box: runs the CLI admin commands and has database access.

## Trust boundaries
- HTTP request to the Go server. Input is validated at the boundary: names
  (`nameRe`), refs (`refRe`), paths (`cleanPath`), object names (hex only).
- Go server to `git` subprocesses. Arguments are passed directly, never
  through a shell. Diffs run with external diff and textconv disabled.
- Go server to Postgres, through gorm and goose.
- Go server to the front-door auth service, for the web login gate.
- The local edge relay (127.0.0.1). It is the only source whose
  `X-Forwarded-For` is trusted.

## Controls in place
- Private repos answer 404 to anyone who is not the owner or a member.
- Token attempts: at most 20 failed attempts per client address in 15 minutes
  (owner default). After that, requests that present a token from that
  address get 429 until the window ends. The address is the TCP peer address,
  except that a connection from 127.0.0.1 uses the last `X-Forwarded-For`
  entry (the relay's view of the client).
- Tokens: several per user, each with a label, an optional expiry and a
  revocation time. Disabling a user stops all their tokens at once. Admin
  operations are CLI-only, run as the service user, with no HTTP API.
- forge's own login (`-auth forge`, off by default): the gate is always on.
  Only the exact login paths and the UI's static files are open. Failed
  sign-ins have their own limit, 20 per client address in 15 minutes, and at
  most 4 password checks run at once. Unknown, disabled and passwordless users
  get the same answer as a wrong password, after the same hashing work.
  An admin sets passwords by CLI only, and such a password is temporary: it
  opens no session, only the change to a new one. A change needs the current
  password, under the same limits. Every change ends the user's sessions.
- Browser sessions last 365 days by default with forge's own login, and 12 hours
  with an external one (`-session-ttl`). Signing out, a password change and
  disabling the user end them early.
- API request bodies are capped at 1 MiB.
- Git request bodies are capped at 100 MiB (owner default). The same value is
  set as `receive.maxInputSize`, so git refuses an oversized pack too.
- A push has 10 minutes to send its pack and get an answer (owner default).
  Per-request deadlines end a stalled upload.
- Audit log (`audit_events`): repo creation and deletion, and each push
  (`POST git-receive-pack`) with its HTTP status. Each entry holds the user
  name, repo, status and client address. It never holds tokens or emails.
  Events are kept for 90 days (owner default). Owners can read their repo's
  events at `GET /api/repos/:name/audit`. No one else can.

- Runner reports (`POST /api/repos/:name/report`) are the one API route outside
  the login gate. A per-repo report key, stored as a hash, opens it and nothing
  else. Failed keys count against the token attempt limit, each key is limited
  to 60 reports a minute, and a report link must be http or https.
- Push endpoints come from the browser, so they get the webhook address checks.
  Messages are encrypted to the browser. Notifications for a private repo stop
  when the user loses access to it.
- Pull request review writes (comments, threads, viewed marks) accept a forge
  token or a browser session with its CSRF token. A line comment names a file
  and a commit: the path must be clean, the commit hex, and both are passed to
  git as arguments. File diffs run only for a path git lists as changed.
- Merging also accepts a browser session with its CSRF token, with the same
  owner-or-member check as a token. The page sends the head commit it showed,
  and nothing is merged if the branch has moved.

## Known gaps
- A stolen session cookie works until the session ends, which is up to a year
  by default with forge's own login. Users cannot list their sessions.
- forge's own login has no second factor, and limits failures by address, not
  by account. Guessing one account from many addresses is not slowed.
- Git clone and fetch responses are not size-limited. Only request bodies are.
- `X-Forwarded-For` is trusted only from 127.0.0.1. Any other proxy setup
  would need a change here.
- The request logger uses gin's `ClientIP`, which trusts forwarded headers
  from any peer. Log lines may show a client address that a caller set.
