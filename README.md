# forge

A self-hosted git server with a JSON API, built on Go, Postgres, and NixOS.

See `nix/module.nix` for deployment.

## Host setup

The NixOS module is the whole host setup. It creates the forge user, the
Postgres role and database, the systemd units, the webhook key, and the
optional SSH and backup services. A host config only imports the module and
sets options:

```nix
# In the host's flake, with forge as an input:
#   inputs.forge.url = "git+https://git.example.com/forge.git";
{ inputs, ... }:
{
  imports = [ inputs.forge.nixosModules.default ];

  services.forge = {
    enable = true;
    publicHostname = "git.example.com";
    backup.enable = true;
    ssh.enable = true;
  };
}
```

Options that matter most:

- `authMode`, `publicHostname`, `authValidateURL`, `authCookies`, `authLoginURL`,
  `authIdentityHeader`: see the sections below.
- `webhookKeyFile` (default `/var/lib/forge/webhook.key`): the file that seals
  webhook signing secrets. Its path is exported as `FORGE_WEBHOOK_KEY_FILE`.
- `webhookKeyGenerate` (default `true`): when the file is missing, the module
  creates it once, before forge starts. It holds 32 random bytes, base64
  encoded, is owned by the forge user, and has mode 0400. The key is written
  to the file only and never printed. An existing file is never changed. With
  `false`, the file must already exist, or forge fails to start.

Back up the webhook key file with the database. Without it, the stored webhook
secrets cannot be opened.

## Operations

- `GET /healthz` returns `200 {"status":"ok"}` when the database answers a
  ping and `503` otherwise. It needs no token.
- Logs are JSON lines on stderr (`log/slog`), one line per request.
- Backups (NixOS: `services.forge.backup.enable = true;`) run nightly at
  `services.forge.backup.calendar` (default 03:00). Each run writes
  `<directory>/<UTC timestamp>/` containing `database.dump` (pg_dump custom
  format) and `repos.tar.gz`. The newest `services.forge.backup.keep` sets
  (default 14) are kept.

### Restore

Run these on the NixOS host as root. Stop forge first so nothing writes during
the restore.

```sh
BK=/var/backup/forge/20261225T030000Z   # the set to restore
systemctl stop forge

# Database: replace the forge schema contents from the dump.
runuser -u forge -- pg_restore -h /run/postgresql -U forge -d forge \
  --clean --if-exists "$BK/database.dump"

# Repositories: replace the repos directory from the tarball.
rm -rf /var/lib/forge/repos
tar -C /var/lib/forge -xzf "$BK/repos.tar.gz"
chown -R forge:forge /var/lib/forge/repos

systemctl start forge
curl -s http://127.0.0.1:8080/healthz
```

Adjust the paths and the listen address if you changed `dataDir`, `directory`,
or `addr`. Restore a set as a unit: the database dump and the repos tarball
come from the same run.
## Public hostname and the edge relay

forge listens on loopback (`services.forge.addr`, default `127.0.0.1:8080`)
and opens no port. The edge relay is the only public edge. An edge relay on
the same host dials out to the edge, and a route in the relay's own config
sends the public hostname to the relay. Set the
hostname so forge knows the name users see:

```nix
services.forge = {
  enable = true;
  publicHostname = "git.example.com";
};
```

The value is exported as `FORGE_PUBLIC_HOSTNAME`. It must be a bare hostname,
with no scheme, port, or path. It is used for clone URLs and login redirects.

## Login gate

`services.forge.authMode` (`FORGE_AUTH_MODE`, or the `-auth` flag) picks who
checks logins:

- `external` (default): a provider you run, described here. With no
  `authValidateURL` there is no gate.
- `forge`: forge's own user names and passwords. See
  [forge's own login](#forges-own-login).

With `external`, all of forge sits behind a pluggable login. Any provider that offers a
forward-auth endpoint works (200 for a valid session, 401 otherwise):

```nix
services.forge = {
  authValidateURL = "https://auth.example.com/auth/validate";
  authCookies = [ "session" ];                 # sent to the validate URL, nothing else
  authLoginURL = "https://auth.example.com/";  # optional
};
```

- `200`: the request continues.
- `401`, or no cookie: browsers are redirected to the login page with
  `?rd=<the requested URL on publicHostname>`. API and git callers get `401`.
- Any other answer, or no answer: `503`. The gate fails closed.
- A request with a forge token (`Authorization: Bearer`, or the git password)
  passes the gate if the token is valid, so the CLI and git keep working. An
  invalid token gets `401`.

Only `/healthz` is outside the gate. Anonymous clone and anonymous API reads
are therefore off while the gate is on. Set `authValidateURL = null;` only for
local testing. The gate requires `publicHostname`.

### Browser sign-in through the gate

A browser signs in once, at the login gate. No token is typed. The gate's
validate response must name the provider's stable user id in a response header,
set with `authIdentityHeader` (`FORGE_AUTH_IDENTITY_HEADER`). forge then needs
an admin to link that id to a forge user, once:

```
forge identity link <identity> <user> [--json]
forge identity unlink <identity> [--json]
forge identity list [--json]
```

These run on the server with `FORGE_DSN` set, like the other admin commands.
An identity with no link gets `403` in the browser. Tokens still work for the
CLI, git and the API.

To use another provider in Go instead, implement the `Authenticator`
interface in `auth.go` and set `server.authn`. An allowed `Verdict` carries
`Identity`, the provider's opaque id for the login. Any provider that fills it
in can be linked with `forge identity link`. Session code never looks inside it.

### forge's own login

With `authMode = "forge"`, forge needs no external provider:

```nix
services.forge = {
  enable = true;
  publicHostname = "git.example.com";
  authMode = "forge";
};
```

Create users and set passwords on the server with `FORGE_DSN` set, like the
other admin commands. There is no sign-up page, and a forgotten password needs
an admin to set a new one.

```
forge -create-user alice
forge password set alice --generate [--json]   # prints a random password once
forge password set alice [--json] < file       # first line of stdin, 12 to 256 bytes
forge password clear alice [--json]
```

- A password set by an admin is temporary. It opens no session: at first
  sign-in the user has to choose a new one.
- Users change their password in the UI ("Change password"), or with
  `forge password change <user>`, which uses `FORGE_URL` and reads the current
  and the new password from stdin, one per line.
- Setting, clearing or changing a password ends that user's sessions.
  Access tokens and SSH keys keep working.
- Everything except the login page, `/healthz` and runner reports needs a
  session or a forge token. Anonymous clone and API reads are off. Tokens and
  SSH keys work as before.
- The other `auth*` options are ignored.
- Serve forge over HTTPS. The session cookie is `Secure`, so browsers drop it
  on plain HTTP (most make an exception for `localhost`).
- Switching an existing server keeps its users, tokens and identity links.
  Users need a password before they can sign in through the browser.

### How long a login lasts

`services.forge.sessionTTL` (`FORGE_SESSION_TTL`, or the `-session-ttl` flag)
sets how long a browser stays signed in, for example `"90d"` or `"12h"`. It can
be 5 minutes to 400 days, the longest browsers allow. The default is 365 days
with forge's own login, and 12 hours with an external one. A change applies to
new sign-ins.

The CLI and git use access tokens, which last until revoked. Give one an expiry
with `-token-expires` when you issue it.

## Collaborators

The repo owner can always push. The owner can give other users push access:

- `GET /api/repos/:name/members` lists the users with push access (no token).
- `POST /api/repos/:name/members` with `{"user":"bob"}` adds a member (owner only).
- `DELETE /api/repos/:name/members/:user` removes one (owner only).

Members can push over git HTTP and cannot change membership. Anyone else who
pushes gets `403`. Clone and fetch stay anonymous.

## Runner embeds

A repo can list external pages, such as a CI runner's run list, on its
Runners tab. Each one is shown in an iframe. forge only stores the title and
the URL. It never fetches the page, calls it, or receives anything from it.

- The embed allow-list is a database table, not an environment variable. It
  starts empty, which turns embeds off. An embed URL must be https and its
  origin must be on the list. Any other origin is refused when the embed is
  created. The UI's Content-Security-Policy `frame-src` is built from the same
  list. A change takes effect within about 10 seconds, with no restart.
- Manage the list on the server, as the forge user, with the admin commands.
  They take no HTTP API and no token, and they work like the other admin flags:

  ```sh
  forge -embed-origin-add https://runner.example.com [--json]
  forge -embed-origin-remove https://runner.example.com [--json]
  forge -embed-origin-list [--json]
  ```

  Each exits 0 on success, 1 on failure (for example a duplicate add, or an
  origin that is not on the list), and 2 on bad flags. With `--json`, the
  answer is a JSON object or array on stdout, and a failure is `{"error": "..."}`.
  An origin is a bare https origin: no path, query, or user info.
- The owner adds and removes embeds. Anyone who can read the repo can list them.
  - `GET /api/repos/:name/embeds`
  - `POST /api/repos/:name/embeds` with `{"title": "...", "url": "https://..."}` (owner only)
  - `DELETE /api/repos/:name/embeds/:id` (owner only)
- CLI: `forge embed list|add|remove` (see `forge embed` in `main.go`).

The frame uses `sandbox="allow-scripts allow-same-origin"`. The page is
cross-origin to forge, so `allow-same-origin` only gives it its own origin
back, with its own cookies and storage. Forms, popups and top navigation are
not allowed.

The page's own server decides whether it may be framed. It must allow forge's
origin, for example with `frame-ancestors https://git.example.com` in its
Content-Security-Policy. forge cannot set headers on another server.

## Notifications

forge installs as an app and pushes notifications for runner results, card
deadlines and repo activity. See [docs/notifications.md](docs/notifications.md).

## Identity and palette

forge's mark is a hammer striking an anvil, drawn in ASCII for the CLI banner
(`forge` with no arguments) and as an SVG favicon (`assets/favicon.svg`,
embedded in the binary and served at `/favicon.svg` and `/favicon.ico`).

The palette has three colors. Use these, and nothing else, for the mark and
for any identity element in the UI:

| name  | hex       | use                              |
|-------|-----------|----------------------------------|
| iron  | `#1c1c1e` | background, text on light        |
| ash   | `#f2efe9` | hammer and light strokes         |
| ember | `#e8602c` | anvil and sparks, the one accent |

The CLI banner is monochrome text, so it needs no color. The mark stays
readable at 16px: keep the shapes large and the contrast high.

## Reviewing pull requests

Every comment on a pull request belongs to a thread, and every thread can be
resolved. A thread is about the whole pull request, or about lines of a file.
Line threads follow their lines as the branch gets new commits. When the lines
themselves change, the thread is kept and shown as outdated, with the text it
was written on.

```
forge pr files <repo> <number>
forge pr diff <repo> <number> --path FILE [--ignore-whitespace]
forge pr comment <repo> <number> --path FILE --line N --body TEXT
forge pr threads <repo> <number> --unresolved
forge pr reply <repo> <number> <thread> --body TEXT
forge pr resolve <repo> <number> <thread>
forge pr viewed <repo> <number> FILE
forge pr merge <repo> <number> [--strategy merge|squash|ff-only] [--head SHA]
```

The pull request author, the thread's starter and repo members can resolve a
thread. A viewed mark clears when the file changes.

On the pull request page, press a line number and drag to comment on a range.
On a phone, tap a line, tap another for a range, then Comment. Press `?` for
the keyboard shortcuts. Unsent text is kept in the browser until you send it.
A link can point at a thread (`#t=ID`) or a line (`#l=new:LINE:PATH`).
