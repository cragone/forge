# forge: notes for Claude

## Goal
forge replaces GitHub. It is not a GitHub add-on or mirror.
- Do not build GitHub integrations into forge: no GitHub API clients, webhooks, OAuth against GitHub, GitHub Actions compatibility, or GitHub-specific URL and file formats.
- Features like pull requests, issues, and checks are built natively in forge when their issues come up.
- Using GitHub to host and review this repo's own development is a separate matter. It does not make GitHub a dependency of forge.

## Testing
- Tests run locally. Do not add GitHub Actions or any other hosted CI (no `.github/` workflows).
- Run `scripts/check.sh` before opening a PR. It runs gofmt, go vet, go test, nix build, and nix flake check, and stops on the first failure.
- For end-to-end checks, start a throwaway Postgres with `nix shell nixpkgs#postgresql_17` in a scratch directory. Stop the server and Postgres when you are done.

## Dependencies
- Follow `style-guide.md`. Backend modules are gin, gorm, goose, and gorm's Postgres driver. Frontend packages are limited to the list in the style guide.
- Build UI pieces in-house. Do not add a UI component library.
- Ask before adding any module or package.

## Workflow
- One issue per branch and PR. Branch from current `origin/main`.
- Do not merge PRs unless the owner says to. Do not push to `main`.
- Commit messages and PR descriptions follow the attribution lines in the session's instructions.

## Code
- Validate names, refs, and paths at the boundary. Never pass user input through a shell.
- Schema changes go through goose migrations in `migrations/`.
