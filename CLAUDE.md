# devlets-relay

The `devlets` desktop CLI (Go, MIT): it reads Claude Code and Codex usage, encrypts each reading and sends it to the Devlets phone app through the relay mailbox at `api.getdevlets.com`. The app, backend and website live in the private `devlets` repo, usually cloned next to this one as `../devlets` (on the owner's machine, `..\..\Web\devlets-web` holds its `main`).

## Security status

Security status for every Devlets surface, this CLI included, lives in the `devlets` repo at `docs/release/security-checklist.md` (its "Relay CLI" column and the open S-items marked Relay). Before touching tokens, the key K, the config files, the mailbox client, the release workflow or dependencies, read it. When you fix something, update that file in the same piece of work (`devlets` CLAUDE.md rule R11), and add newly found gaps there as open S-items.

## Rules

- Never push, tag or publish a release without the owner asking.
- Never put a token, the key or a box id in an error message or log.
- The gate before a commit: `go vet ./...`, `go test ./...`, `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` (CI runs the same).
- Keep `toolchain` in `go.mod` on the latest Go patch release: the release workflow builds with it, so a stale toolchain ships its standard-library bugs in every binary.
