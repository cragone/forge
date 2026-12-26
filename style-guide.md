# forge style guide

## Dependencies

### Backend (Go)
- Approved modules: `github.com/gin-gonic/gin`, `gorm.io/gorm`, `gorm.io/driver/postgres`, `github.com/pressly/goose/v3`.
- Prefer the standard library. Check it before adding a module (for example `log/slog`, `net/http`, `crypto/*`).
- Any new module needs owner approval first. Changes to `go.mod` also need an updated `vendorHash` in `nix/package.nix`.

### Frontend (React)
The frontend keeps its dependency list short, because of the number of recent CVEs in the npm ecosystem.

Allowed packages:
- `react`, `react-dom`
- `vite` and `@vitejs/plugin-react` (build only)
- `tailwindcss` and its Vite plugin (build only)
- `daisyui` (Tailwind plugin, styling only)

Everything else is built in-house. Do not add UI component libraries (popups, modals, dropdowns, date pickers, toasts, icon sets, router, state stores, form libraries) without owner approval.

Rules that follow from this:
- **Build UI primitives once, in `web/src/ui/`.** Buttons, modals, popovers, toasts, inputs, tables and similar pieces live there. Each is a small, documented component with typed props.
- **Check `web/src/ui/` before writing new UI.** If a pattern exists, reuse it. If you need a variant, extend the component. Do not write a second modal in a feature folder.
- **New shared UI goes into `web/src/ui/`**, not into feature code, so every page uses the same behavior and accessibility rules.
- **Pin exact versions** in `package.json` (no `^` or `~`). Commit `package-lock.json`. Update dependencies in their own PR, with the advisory list in the description.
- **Run `npm audit`** before merging any PR that changes `package.json`.

### Nix
- Nix packaging must build from the committed lockfiles. No network fetches during the build beyond the declared inputs.

## Go code
- `gofmt` and `go vet` clean.
- Validate every name, ref, and path at the boundary (see `nameRe`, `refRe`, `cleanPath` in `server.go`). Never pass user input through a shell.
- Errors go back to the client as JSON `{"error": "..."}`. Do not return raw internal errors to clients.

## Schema
- All schema changes go through a goose migration under `migrations/`. Do not change tables by hand or with `AutoMigrate`.

## Commits and PRs
- One issue per PR. Use `Closes #N` only when the issue is fully done; otherwise `Part of #N`.
- Each PR says how it was verified.

## Frontend serving (absolute rule)
- **Never run a dev server where anyone else can reach it.** Vite (`npm run dev`, `vite`, `vite preview` on a LAN or public address) and any other dev or preview server must not bind to a non-loopback address. Do not add `--host`, `server.host: true`, or `0.0.0.0` to any config.
- Anything shared, deployed, or demoed is a production build (`npm run build`), embedded in the Go binary with `go:embed` and served by the Go server.
- Local development stays on `localhost`. Never expose it through a tunnel, relay, or port forward.

## CLI parity (absolute rule)
- **Every function in the UI must also be doable through forge's own CLI.** No UI-only features. If a button, form, or page does something, a `forge` subcommand does the same thing, and the API does too.
- The CLI is the primary tool for automated agents, so it must be scriptable: stable subcommands, `--json` output on every read, non-zero exit codes on failure, and no interactive prompts unless `--interactive` is passed.
- When a PR adds or changes UI behavior, it must add or change the matching CLI command in the same PR. A UI change without its CLI counterpart does not pass review.
- Tokens are passed through an environment variable or a config file, never as a command-line argument visible in `ps`.
