# forge

A self-hosted git server with a JSON API, built on Go, Postgres, and NixOS.

See `nix/module.nix` for deployment.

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
## Public hostname and the Super Matrix edge

forge listens on loopback (`services.forge.addr`, default `127.0.0.1:8080`)
and opens no port. Super Matrix is the only public edge. A Super Matrix relay
on the same host dials out to Super Matrix, and a route in
`supermatrix/supermatrix.yaml` sends the public hostname to the relay. Set the
hostname so forge knows the name users see:

```nix
services.forge = {
  enable = true;
  publicHostname = "git.example.com";
};
```

The value is exported as `FORGE_PUBLIC_HOSTNAME`. It must be a bare hostname,
with no scheme, port, or path. It is used for clone URLs and login redirects.

## Web login gate

The web UI is gated by charlesragone-auth, the single-user login. forge sends
the browser's `cr_session` cookie to `services.forge.authValidateURL`
(default `https://auth.charlesragone.com/auth/validate`):

- `200`: the request continues.
- `401`, or no cookie: the browser is redirected to the login page on the same
  origin, `…/?rd=<the requested URL on publicHostname>`.
- Any other answer, or no answer: `503`. The gate fails closed.

`/healthz`, `/api/...` and `/git/...` are not gated. They keep their own
auth (a forge token for writes). Set `authValidateURL = null;` only for local
testing, because the web UI is then open to anyone who can reach forge.
The gate requires `publicHostname`.
## Collaborators

The repo owner can always push. The owner can give other users push access:

- `GET /api/repos/:name/members` lists the users with push access (no token).
- `POST /api/repos/:name/members` with `{"user":"bob"}` adds a member (owner only).
- `DELETE /api/repos/:name/members/:user` removes one (owner only).

Members can push over git HTTP and cannot change membership. Anyone else who
pushes gets `403`. Clone and fetch stay anonymous.
