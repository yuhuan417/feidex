# AGENTS

This repository expects both human contributors and coding agents to follow a small set of explicit rules.

## Required Reading

Read these documents before making non-trivial changes:

- [DEVELOPER.md](/home/yuhuan/feidex/DEVELOPER.md)
- [docs/codex-app-server-state-machine-audit.md](/home/yuhuan/feidex/docs/codex-app-server-state-machine-audit.md)

## Hard Rules

- `DEVELOPER.md` is the default engineering contract for repository structure, build outputs, cache usage, and change boundaries.
- `docs/codex-app-server-state-machine-audit.md` is the protocol contract for Codex app-server behavior.
- If a change touches `internal/app`, `internal/codexrpc`, approvals, turn lifecycle, thread lifecycle, review flow, compaction, tool input, or server requests, you must explicitly check it against the state machine audit.
- Do not introduce behavior that contradicts the documented protocol state unless you also update the audit document and explain the reason.
- Feishu event subscriptions must always pair with a handler in code: never subscribe an event the code does not handle, and remove the subscription when its handler is removed. A no-op handler is not handling. See `docs/feishu-permissions.md`.
- The Feishu scopes and events a binary needs are self-contained in code (`internal/feishu/appconfig/requirements.go`, `internal/feishu/events.go`) and are auto-reconciled with the platform at startup; update those declarations alongside features and never rely on an external document as the runtime source of truth.
- Prefer shared helpers and existing abstractions over duplicating similar logic in multiple packages.
- Before committing, pushing, or releasing, run local checks aligned with `.github/workflows/go.yml`: verify `gofmt -l $(git ls-files '*.go')` is empty, run `./scripts/with_tmp_go_cache.sh go vet ./...`, run `staticcheck ./...` using staticcheck 2026.2.2 (or `go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...`; it requires Go >= 1.26), and run `./scripts/with_tmp_go_cache.sh go test -race -count=1 -shuffle=on ./...` (plus `GOOS=windows go build ./...` when touching OS-specific code). Do not push until these pass cleanly.

## Practical Expectation

- Keep Feidex behavior conservative around approvals and lifecycle transitions.
- When adjusting menus, preserve the current menu structure and item order unless the user explicitly asks to change them.
- Treat protocol correctness as a product requirement, not optional cleanup.
- If there is tension between local convenience and the documented contracts, follow the documented contracts.
