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
## Public hostname and Cloudflare Tunnel

forge listens on loopback (`services.forge.addr`, default `127.0.0.1:8080`)
and opens no port. Set the public hostname so forge knows the name users see:

```nix
services.forge = {
  enable = true;
  publicHostname = "git.example.com";
};
```

The value is exported as `FORGE_PUBLIC_HOSTNAME`. It must be a bare hostname,
with no scheme, port, or path.

To route that hostname through a Cloudflare Tunnel, add an ingress rule to the
tunnel's configuration (cloudflared `config.yml`, or the ingress settings in
the Zero Trust dashboard). The rule points the hostname at the loopback
address, and the catch-all rule must come last:

```yaml
ingress:
  - hostname: git.example.com
    service: http://127.0.0.1:8080
  - service: http_status:404
```

The tunnel terminates TLS, so forge serves plain HTTP behind it.
## Collaborators

The repo owner can always push. The owner can give other users push access:

- `GET /api/repos/:name/members` lists the users with push access (no token).
- `POST /api/repos/:name/members` with `{"user":"bob"}` adds a member (owner only).
- `DELETE /api/repos/:name/members/:user` removes one (owner only).

Members can push over git HTTP and cannot change membership. Anyone else who
pushes gets `403`. Clone and fetch stay anonymous.
