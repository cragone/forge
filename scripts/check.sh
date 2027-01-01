#!/usr/bin/env bash
# Run every check locally. This repo does not use GitHub Actions.
set -euo pipefail

cd "$(dirname "$0")/.."

NIX=(nix --extra-experimental-features 'nix-command flakes')

echo "== gofmt"
unformatted="$(git ls-files -z "*.go" | xargs -0 gofmt -l)"
if [ -n "$unformatted" ]; then
  echo "not gofmt-clean:"
  echo "$unformatted"
  exit 1
fi

echo "== go vet"
go vet ./...

echo "== go test (with a throwaway Postgres for the integration tests)"
if [ -z "${FORGE_TEST_DSN:-}" ]; then
  pgdir="$(mktemp -d)"
  pgbin="$("${NIX[@]}" build nixpkgs#postgresql_17.out --no-link --print-out-paths)/bin"
  stop_pg() {
    "$pgbin/pg_ctl" -D "$pgdir/data" -m fast stop >/dev/null 2>&1 || true
    rm -rf "$pgdir"
  }
  trap stop_pg EXIT
  "$pgbin/initdb" -D "$pgdir/data" -U forge --auth=trust >/dev/null
  "$pgbin/pg_ctl" -D "$pgdir/data" -o "-k $pgdir -p 54329 -c listen_addresses=''" \
    -l "$pgdir/log" -w start >/dev/null
  "$pgbin/createdb" -h "$pgdir" -p 54329 -U forge forge
  export FORGE_TEST_DSN="postgres://forge@/forge?host=$pgdir&port=54329&sslmode=disable"
fi
go test -count=1 ./...

echo "== node tests (diff logic)"
"${NIX[@]}" shell nixpkgs#nodejs --command node --test web/src/diff/*.test.js

echo "== nix build"
"${NIX[@]}" build .#default --no-link

echo "== nix flake check (includes the NixOS VM test)"
"${NIX[@]}" flake check

echo "all checks passed"
