# Developer Guide

This file is the working contract for human contributors and coding agents.
Prefer following this document over ad hoc local habits.

## Scope

Feidex is not a general chat bot. It is a bridge between Feishu message flows and a locally or remotely running agent backend. Today the production protocol contract is Codex App Server. Any non-Codex backend must be introduced behind a backend adapter without weakening the Codex path. Most changes should preserve three properties:

- Feishu-side interaction remains thread-aware and approval-safe.
- Codex-side protocol handling stays explicit and conservative.
- Build, release, and upgrade flows stay reproducible.
- Backend-driven protocol work, such as active Codex goal continuations that
  arrive as `turn/started` without a local `turn/start`, must be represented in
  local session/submission state before later turn items are rendered.
- Active Codex goal continuation turns must create a fresh Feishu outbound root
  card that names the goal objective, then use that message ID as the synthetic
  submission trigger/root/reply anchor for the rest of that turn.
- Goal management/status cards are control surfaces only. Do not bind Codex turn
  replies to a `/goal` status, edit, replace, pause, resume, or clear card.

## Core Contracts

Keep these rules visible in day-to-day work:

- `frontend` is the top-level runtime isolation boundary. Backend binding, session lineage, pending requests, and runtime caches must remain frontend-scoped.
- Product semantics are split between `internal/domain` (state and invariants) and `internal/application` (use cases and effects). `internal/composition` is the sole production composition root. `internal/app` only binds Feishu handlers; `internal/feishuapp` converts frontend facts and application results. Backend-specific protocol methods, envelope quirks, and transport details belong in backend adapters.
- Any capability exposed in a Feishu menu must also have a direct slash-command style entrypoint.
- Slow workflows must follow `fast callback ack -> async work -> card patch/follow-up`. Do not run clone, review, upgrade, download, or similar work inline in card callbacks.
- Backend switching remains idle-only. Model configuration writes save desired settings and are allowed during active work, queued/staged input and open forms; applying them must respect the turn/session boundaries below.
- New user-visible item or workflow types must update normalization, rendering, quiet-mode behavior, and tests together.
- Each frontend owns a runtime lifecycle context. Background work derives cancellation from `App.Context()` at the Feishu entrypoint or `FrontendRuntime.Context()` in the target runtime. Keep operation-specific timeouts. Shutdown cancels the frontend context before closing transports, rejects new async work, and waits for admitted work up to the shutdown deadline. Cleanup itself uses the separate shutdown context. Backend startup probe timeouts must not become the lifetime of an already-started backend process.

## Frontend Topology

Treat `frontend` as the runtime isolation boundary.

- One Feishu frontend maps to one active backend runtime at a time.
- A frontend backend may start unset; Feidex should force an explicit backend selection before queuing user work.
- One frontend must not multiplex between Codex and Claude concurrently at thread, session, or workspace scope.
- Backend switching is a frontend-level operation. It is allowed only when that frontend is fully idle: no active work, no queued/staged inputs, and no open pending approvals/forms.
- Model/effort/auxiliary-model changes save desired configuration without mutating active turns or resetting sessions in command/card handlers. Validate and persist a detached configuration before publishing it. Capture model settings at locally initiated turn startup; queued inputs use the latest settings at startup, while steer and approval answers stay in the original turn.
- Claude compares desired and acknowledged settings per session before a new turn. The safe application boundary is completion of foreground work: active operations, turn startup, compaction and an unfinished foreground turn block application, not saving. Background agents/workflows, their counters and detached pending interactions do not block application after the foreground turn ends. Supported live controls preserve those interactions; initialization-only changes (including clearing effort to default) may recreate that foreground-idle process and resume the same conversation, expiring interactions whose process is actually torn down. Failed application retains the prompt at the queue head and its conversation lineage; do not fall back to a fresh conversation or start subsequent work with stale settings. A later input retries the queue; `/stop` can cancel it.
- Codex main/Plan model and effort are captured for local `turn/start`; review/subagent initialization settings apply on subsequent thread creation/resume. Backend-driven goal continuations are not local turn starts and are not promised new settings. UI must distinguish saved settings from confirmed application and show pending/failed application. Model settings may not bypass backend-switch or maintenance exclusion.
- Backend switching, shared-runtime restart/upgrade and non-model runtime changes retain their existing conservative lifecycle rules. Maintenance draining is not part of the model-config workflow.
- Switching backend must preserve backend-scoped session lineage. If a user switches `codex -> claude -> codex`, the earlier Codex thread context for that frontend session should be restorable.
- If two frontends both use Codex, each frontend still owns its own Codex runtime process; do not share a single Codex app-server across multiple Feishu frontends.
- Workspace config is for repository path, sandbox, approval policy, and similar worktree concerns. Model selection belongs to backend-global config or group-scoped bot bindings, not workspace config. Backend selection must not be modeled as a workspace or thread switch.
- Shared persistent state must scope frontend-sensitive runtime keys, such as session keys, pending server requests, and message-link caches, so different frontends do not collide.

## Repository Layout

Use these boundaries when placing code:

| Path | Responsibility | Constraint |
| --- | --- | --- |
| `cmd/feidex` | CLI entrypoints and command parsing | Keep business logic out of `cmd/`; call into `internal/*`. |
| `cmd/feishu_card_demo` | Card rendering demo binary | Demo-only; do not couple production paths to it. |
| `internal/domain` | Domain state and invariants | Pure aggregates and transitions. Must not depend on adapters, storage, SDKs, config, or `App`. |
| `internal/application` | Product use cases | Consumes domain and consumer-owned ports; emits semantic effects. Must not expose SDK or raw backend protocol types. |
| `internal/adapter` | External adapters | Converts Feishu/backend/storage protocols to application inputs and effects. Must not own product policy. |
| `internal/runtime` | Frontend/backend runtime | Owns lifecycle, process supervision, workers, cancellation, recovery, and effect execution. |
| `internal/composition` | Composition root | Constructs repositories, adapters, application services, and runtime. |
| `internal/app` | Thin Feishu entrypoint | Binds composed handlers only. No state, service construction, backend clients, trackers, or product orchestration. |
| `internal/feishuapp` | Feishu protocol bindings | Converts frontend facts and application results. Owners are injected by composition; no compatibility facades or lazy service construction. |
| `internal/feishu` | Feishu adapter layer | Owns SDK calls, outbound pacing, local file link rewrite, file sharing, and permission issue handling. Do not put app policy here. |
| `internal/codexrpc` | Codex App Server client and protocol types | Keep this transport/protocol-focused. No Feishu or app orchestration here. |
| `internal/config` | Config parsing, normalization, Feishu setup flows | Owns config file semantics and setup helpers. |
| `internal/state` | Persistent local state | Store and retrieval only; no UI logic. |
| `internal/daemon` | User-service install/run/upgrade | Keep daemon and systemd concerns isolated here. |
| `internal/release` | GitHub release metadata lookup/version selection | No CLI or Feishu logic here. |
| `internal/buildinfo` | Build-time version metadata | Only build/version helpers. |
| `claude-cli-protocol/` | Local reference material for Claude CLI stream-json protocol | Documentation/reference only. Do not wire `internal/app` directly to this protocol, and do not depend on the bundled Go SDK as a runtime integration layer; use this directory only to design Feidex-owned backend adapters. |
| `tmp/appserver-schema`, `tmp/appserver-ts` | Generated reference material | Reference only. Not runtime inputs and not release outputs. |

Dependency direction should stay simple:

- `cmd/*` may depend on `internal/*`.
- `internal/composition` constructs domain/application/adapter/runtime objects. `internal/app` depends only on the Feishu handler boundary.
- `internal/domain` must not depend on application, adapters, runtime, storage, or `internal/app`.
- `internal/application` must not depend on concrete adapters, SDKs, raw backend protocols, or `internal/app`.
- `internal/adapter` must not depend on `internal/app`; adapters communicate through application ports and semantic values.
- Product state and cross-module orchestration belong to domain/application owners. Feishu entrypoints use injected commands and semantic effects.

## Interaction Constraints

- Any capability that is reachable from a Feishu menu must also be invocable directly from a slash command or equivalent command-line style entrypoint. Do not introduce menu-only product capabilities.
- Every menu-workflow page must also be reachable by visible card actions starting at `/menu` for each backend and chat scope that supports it. A direct slash command does not replace that navigation path; do not leave standalone configuration pages or revive removed intermediate overview cards as error fallbacks.
- Feishu-side user experience should stay as consistent as practical across different backends. If a backend-specific user-visible behavior must differ, confirm that difference with the user first and document the reason and constraint in the repository.
- The menu system has one general card UI contract across single-chat and group-chat scopes. Every card in a shared menu workflow (menu entry, submenu, configuration/detail page, selector, and form-result card) for the same backend and capability must use the same rendered UI structure: controls, order, labels, command hints, layout, breadcrumbs, and navigation. Command handling and persistence may branch by scope after selection. Effective values and concise scope descriptions may differ, but the available shared controls and their visual arrangement must not.
- In every menu-workflow card that has a `返回上一级` action, that action must be the final interactive card element, after all other menu actions and controls. This applies to cards assembled in multiple steps as well as cards with controls and action rows.
- Menu-workflow cards follow a 3-tier navigation classification:
  1. **Menu pages & resting workflow operation/result cards** (menus, selectors, forms, running/terminal backend upgrade & restart cards, daemon upgrade running/result cards, workspace create/clone/worktree/choose/switch cards, goal saved/cleared cards, review started/canceled cards, download ready/failed cards, path-picker cancel cards) must render via `menuutil.PageCard` / `MarkdownPageCard` with a declared breadcrumb and a single final `返回上一级` control.
  2. **Short transient preparing / exclusive-lock cards** (async `"请稍候"` ack placeholders, backend switching in flight, cancellable in-flight clone/worktree progress) keep their declared breadcrumb (`menuutil.PageCard` with empty `SessionKey`) and omit `返回上一级` so a premature navigation cannot be overwritten by a late async patch.
  3. **Non-menu runtime/turn cards** (turn outputs, approvals, forms requesting tool/user input, plan confirmations, auto-retry notices, permission diagnostics, goal continuations) carry neither breadcrumb nor back control.
- A control that returns to the previous menu level is always labelled with the shared `feishu.MenuBackButtonText` (`返回上一级`), referenced as a constant rather than retyped. Never label it after its destination (`返回模型配置`, `返回工作区管理`, `返回常用工具`, `返回 thread`, ...) and never append a command hint to it: the breadcrumb in the card body already says where the card sits, forward controls carry the command hints, and both back-control orderings match this exact text. A destination-named back control therefore also silently loses its "final action" position. The label is not configurable per card, per command, or per chat scope.
- Chat-type UI differences are limited to capabilities that exist only for one chat type and the group workspace-onboarding entry card. The group-only capabilities are primary/mention controls and current-Bot selection/status; group-only explanatory text may describe multi-Bot routing. Single-chat `BotProfile` and group `AgentBinding` are persistence scopes: show their scope in the card body when useful, but keep shared controls, order, labels, layout, breadcrumbs, and navigation identical. A group may use a separate workspace-onboarding card before a workspace is selected; after onboarding, workspace management and selection cards must use the same renderer as single-chat. Document any additional exception here with its reason before implementation.
- Group workspace management has one additional scope-specific action: show `解除本群绑定` in place of the single-chat `删除工作区` action. Unbinding clears only the current Bot's workspace association with that group and returns the group to workspace onboarding; it must not remove local workspace configuration or directory contents. This prevents a group-level action from appearing to delete a machine-wide resource.
- Workspace deletion is conservative: a workspace referenced by a group binding, the current selection, or running/queued work is refused. A deliberate force delete is the explicit override: `/workspace delete --force ID` and the blocked-delete card only open a confirmation page, and confirming detaches every referencing group binding (returning those groups to onboarding), moves sessions and Bot profiles to the surviving workspace, clears thread lineage pointing at the removed workspace, and deletes only the configuration. It never deletes the directory and never removes the last workspace.
- Feishu card callback handlers must stay short and non-blocking. Do not perform long-running business logic, external network calls, or other high-latency work directly inside a synchronous card callback.
- If a card action needs slow work, acknowledge the callback quickly and continue via the asynchronous card update flow or another background path that can patch or replace the card later.

## Build Output Rules

Do not scatter binaries around the repository. Use these locations consistently:

- `bin/`: local development binaries built on the current machine.
- `dist/`: release-style artifacts and packaged outputs.
- `tmp/`: generated schemas, experiments, scratch files, and one-off temporary outputs.

Rules:

- Do not place compiled binaries in the repo root.
- Do not use `dist/` for casual local test builds.
- Do not use `tmp/` for release artifacts.
- `bin/` and `dist/` contents should remain disposable and normally untracked.
- Treat `/tmp` as a constrained resource on `tmpfs`-backed machines: keep temporary outputs and Feidex caches small, reuse standard cache directories instead of inventing ad hoc ones, and remove them promptly when the task is done.

Recommended commands:

```bash
mkdir -p bin
go build -o bin/feidex ./cmd/feidex
go build -o bin/feishu_card_demo ./cmd/feishu_card_demo
go test ./...
```

## Go Cache Convention

Use the system default Go cache when it is writable. If a command needs an isolated Feidex cache, use the Feidex-standard user cache locations instead of `/tmp`; `/tmp` may be backed by tmpfs and can exhaust memory on large Go builds.

- `GOCACHE`: leave it alone. `scripts/with_tmp_go_cache.sh` does not set it, so builds use Go's own default build cache, which is the fast, shared one.
- `GOMODCACHE=${XDG_CACHE_HOME:-$HOME/.cache}/feidex/gomodcache` — the wrapper isolates the module cache only.

Do not invent task-specific cache directories such as random `go-build-*` or `probe-*` paths under `/tmp`.

Preferred entrypoint:

```bash
./scripts/with_tmp_go_cache.sh go test ./...
```

Cleanup:

```bash
./scripts/clean_tmp_go_cache.sh
```

Notes:

- The cleanup script restores owner write permission before deletion because Go module cache directories are commonly extracted as read-only.
- The cleanup script also removes the historical `/tmp/feidex-gocache` and `/tmp/feidex-gomodcache` directories if they exist.
- The script name is historical; `with_tmp_go_cache.sh` no longer uses `/tmp` by default.
- Use `FEIDEX_CACHE_HOME` when you intentionally need to move both Feidex cache directories together.
- Use `FEIDEX_GOMODCACHE` only when you intentionally need a non-standard module cache location.

### Local Integration Tests

Real Codex boundary tests are intentionally local-only:

Naming:

- Use `Codex Live Integration Tests` as the umbrella name for the real-Codex, `-tags=integration` test suite under `internal/codexrpc`.
- Use `Codex Live State-Machine Tests` for the live lifecycle/state-machine subset, mainly `integration_live_state_machine_test.go`.
- Do not use those names for fake-client contract tests under `internal/app`, such as `state_machine_contracts_test.go`.

- They may require live credentials or a running local app-server endpoint.
- Any live test that starts a real Codex turn or review consumes real tokens.
- Review lifecycle tests are usually the most expensive token consumers, but they are not the only ones.
- They must not run in GitHub CI.
- They must not run as part of `go test ./...`, pre-push hooks, or routine local verification.
- They are compiled only when you pass `-tags=integration`.
- They must be triggered manually, one named test per command.
- Any token-consuming live test must stay off by default and require `FEIDEX_CODEX_RUN_TOKEN_TESTS=1`.
- Review tests must use tiny prepared fixtures to control token burn. Do not point them at this repository.

Required environment variables:

- Codex stdio path:
  - `FEIDEX_CODEX_COMMAND` (optional, defaults to `codex`)
  - `FEIDEX_CODEX_CWD` (optional, defaults to the package working directory)

Run them as separate commands. Do not fold them into the default `go test ./...` verification step.

Codex smoke boundary:

```bash
export FEIDEX_CODEX_COMMAND=codex
export FEIDEX_CODEX_CWD=/absolute/path/to/a/worktree
./scripts/with_tmp_go_cache.sh go test -tags=integration ./internal/codexrpc -run TestLiveCodexInitializeModelListAndThreadRead
```

The smoke test above is intentionally cheap because it avoids `turn/start`, `turn/steer`, and `review/start`.

Expensive Codex review lifecycle over stdio:

```bash
export FEIDEX_CODEX_COMMAND=codex
export FEIDEX_CODEX_RUN_TOKEN_TESTS=1
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexInlineReviewLifecycleOnTinyRepo
```

Token-consuming Codex state-machine probes over stdio:

```bash
export FEIDEX_CODEX_COMMAND=codex
export FEIDEX_CODEX_RUN_TOKEN_TESTS=1
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexTurnLifecycleCoreOnTinyRepo
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexSteerContinuationOnActiveTurn
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexCommandApprovalLifecycleOnTinyRepo
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexNeverApprovalPolicyRunsCommandWithoutServerRequest
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexFileApprovalLifecycleOnTinyRepo
./scripts/with_tmp_go_cache.sh go test -count=1 -tags=integration ./internal/codexrpc -run TestLiveCodexInlineReviewLifecycleOnTinyRepo
```

Notes:

- The review lifecycle test creates its own tiny temporary git repository inside the test. It intentionally does not review the current Feidex worktree.
- The turn lifecycle, steer, command approval, and file approval live tests also create their own tiny temporary repositories. Do not repoint them at this repository.
- `TestLiveCodexNeverApprovalPolicyRunsCommandWithoutServerRequest` is the cheap reverse-guard for approval semantics: it uses the same tiny random-prefixed local script fixture, but with `approvalPolicy=never`, and fails if Codex still emits any approval request.
- Any future live test that calls `turn/start`, `turn/steer`, or `review/start` must follow the same manual-only rule and stay behind `FEIDEX_CODEX_RUN_TOKEN_TESTS=1`.
- Keep the smoke test and the expensive review test as separate commands so token spend stays explicit and predictable.
- As of 2026-04-17, `TestLiveCodexCommandApprovalLifecycleOnTinyRepo` uses a tiny random-prefixed local script fixture instead of a common shell command. Repeated local runs against real Codex with `approvalPolicy=on-request` triggered `item/commandExecution/requestApproval` reliably for that fixture.
- Earlier probes that used common shell wrappers such as `/bin/bash -lc ...` produced false negatives, including direct execution without a protocol-level approval request. Do not switch this test back to a common trusted-looking command shape.

Release-style local builds, if needed, should mimic CI naming and go to `dist/`:

```bash
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/feidex-linux-amd64 ./cmd/feidex
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o dist/feidex-linux-aarch64 ./cmd/feidex
```

## Build And Release Requirements

Local development:

- Default binary path: `bin/feidex`
- Default config path in examples: `config.toml`
- Standard verification before commit: `go test ./...`

Release flow:

- Use `./scripts/create_github_release.sh [version]` to create release tags.
- Run release tagging only from a clean `main` that matches `origin/main`.
- Do not hand-roll release tags when the script already covers the case.

GitHub Actions behavior:

- Push to `main`: runs CI and publishes `dev-latest` release assets for Linux and macOS.
- Push tag `v*`: runs tests and publishes stable release assets for Linux and macOS.
- CI uses `dist/` for release assets. Keep local conventions aligned with that.

Current release asset names are:

- `feidex-linux-amd64`
- `feidex-linux-aarch64`
- `feidex-darwin-amd64`
- `feidex-darwin-arm64`
- matching `.tar.gz` archives
- `sha256sums.txt`

If those names change, update the workflow, release lookup logic, and daemon upgrade paths together.

## Deployment Notes

Normal run:

```bash
bin/feidex serve --config config.toml
```

Daemon management:

```bash
bin/feidex daemon install --config config.toml
bin/feidex daemon status
bin/feidex daemon restart
```

Notes:

- `daemon upgrade-runner` is an internal operational path; do not document it as the main user flow.
- Linux user-systemd behavior is owned by `internal/daemon`.

## Protocol Notes

### Codex App Server

Feidex currently treats completed turn items as the primary source of truth for user-visible output.

Notifications explicitly handled today:

- `item/completed`
- `turn/plan/updated`
- `turn/started`
- `turn/completed`
- `thread/tokenUsage/updated`
- `error`
- `serverRequest/resolved`

Server requests explicitly handled today:

- `item/commandExecution/requestApproval`
- `item/fileChange/requestApproval`
- `item/permissions/requestApproval`
- `item/tool/requestUserInput`
- `mcpServer/elicitation/request`

Guidance:

- Do not add product logic that depends on item deltas or snapshots unless the implementation is intentionally expanded to consume them.
- When introducing a new item type, update normalization, rendering, quiet-mode handling, and tests together.
- For server-request-backed approvals or forms, a local reply is not the terminal boundary. Treat `serverRequest/resolved` as the only authoritative resume and cleanup point.
- On the Claude backend the equivalent boundary is the `control_response` written back to the CLI, not the turn: Claude has no `serverRequest/resolved`. A Claude permission, question, or plan card may therefore outlive the turn that produced it (background agents keep running after their parent turn, and the user may answer late). Turn cleanup must keep those cards and their message links (`internal/domain/interaction/policy.go` `OutlivesTurn`, applied to persisted pending DTOs by `internal/runtime/maintenance/cleanup.go`), interactive handlers must run off the CLI read loop so a pending card can never freeze the session stream, and a request whose conversation cannot be resolved must be delivered to the session's own anchors rather than denied. Only a real session teardown (reset, backend switch, transport failure, process exit) or a CLI `control_cancel_request` withdrawal expires the card, and that path patches the card so it is never left clickable. A withdrawn request must never be answered: the CLI ignores late responses for it. Subagent requests are attributed by `can_use_tool.agent_id`, which equals `system/task_started.task_id` (verified against claude 2.1.285 via `internal/claudecli/probe_live_test.go`), so a card is bound to the turn that actually spawned the subagent rather than to whichever turn is current.
- Treat server-request cards such as approvals, tool user input, and elicitation as substantive turn content. They must stay in the same Feishu reply context as the turn when possible, and final output must not be patched backward over them.
- Codex async questions arrive as `agentMessage` items with `delivery=async` and `questions`, even when `phase=final_answer`. Normalize them as user input, never as final output or a completion fallback. Their local forms remain answerable after the producing turn completes; answers use ordinary conversation continuation, not JSON-RPC server-request replies, and must stay in the same frontend and thread.
- For inline review, keep the `review/start` response turn id as the primary binding. A later `turn/started.turn.id` may differ and must not steal ownership.
- `item/started` may arrive before `turn/started` for review and approval flows. Preserve early-binding logic unless the protocol contract itself changes.

The usual files to touch for new item types are:

- `internal/app/turn_item_payload.go`
- `internal/app/turn_item_cards.go`
- `internal/app/quiet_working_card.go`
- relevant tests under `internal/app/*test.go`

### Multi-Backend Boundary

If Feidex adds another backend, keep these rules:

- `docs/codex-app-server-state-machine-audit.md` remains the authoritative protocol contract for the Codex backend path.
- A Claude backend is a separate backend, not a partial implementation of the Codex app-server protocol.
- `internal/app` should target backend-neutral product semantics such as conversation binding, turn started/completed, output deltas, tool lifecycle, approvals, user-input requests, and usage updates.
- Raw protocol method names, envelopes, and transport semantics belong in backend-specific adapters, not in `internal/app`.
- `claude-cli-protocol/` is reference material only. Do not build Feidex's Claude backend by depending on its bundled Go SDK; Feidex should own its Claude stream-json adapter and parsers locally.
- Do not collapse the product to the lowest common denominator. Shared abstractions should cover the common lifecycle, while backend-specific capabilities remain first-class product features.
- Do not make one backend the semantic parent of the other. Backend-neutral types are for shared orchestration only; backend-native capabilities should live behind explicit extension points.
- Capability differences must be explicit. If a backend does not support review, compaction, thread history, skills catalog, or model catalog parity, gate the product surface instead of allowing protocol errors to leak through.
- Use [docs/dsh-backend-design.md](docs/dsh-backend-design.md) as the current design reference for the DSH SDK backend and bridge direction.

### Feishu

Important current assumptions:

- Group primary is a frontend-scoped boolean for each group. Persist `GroupPrimary.Enabled` under a frontend-specific key; process `@Bot /primary on` and empty `@Bot` assignments on every frontend, setting `Enabled=true` only when the live Bot open_id matches the sole mention and `false` otherwise. Do not persist a shared owner identity or reuse another frontend's state.
- `/stop` must cancel pending auto-retry timers as well as active turns. Serialize retry startup with stop per session; a canceled loop must not restart on a late failed completion. Preserve Codex terminal notification/history confirmation boundaries.
- Feishu session identity is `frontend_id + chat_id`; chat type, user, root message, binding, workspace, and backend context stay as metadata.
- Outbound message creation and patching are paced in `internal/feishu/message_rate_limit.go`.
- New message creation is globally paced.
- Card patching is paced per message ID.

Current pacing constants are tied to `im/v1/messages` behavior:

- create: `5 QPS`
- patch: `4 QPS` — Feishu's per-message limit is `5 QPS` and excess updates are
  rejected with `230020`; pacing stays below it so request jitter inside the
  platform's window does not trip the limit

If you add new outbound paths, prefer reusing adapter helpers instead of calling the raw SDK directly, otherwise pacing and logging will be bypassed.

### Feishu Card Callback Contract

Feishu card actions are a latency-critical ack path. Treat them as short control-plane handlers, not as a place to run full workflows.

Rules:

- Card callbacks must return quickly. Assume the timeout budget is strict and user-visible.
- Do not perform blocking network I/O directly inside a card callback.
- Do not run long local processes directly inside a card callback, including `git clone`, `git fetch`, archive extraction, large directory scans, or similar work.
- Do not start long Codex or other multi-step workflows directly inside a card callback when the first user-visible response can be returned earlier.
- When auditing a card action, trace only until the first async boundary. If the synchronous path runs `git`, external network I/O, real Feishu API calls, or potentially long backend runtime work inline, treat it as heavy and move it out of the callback path. See `docs/feishu-card-callback-latency-audit.md` for the current classification examples.
- Card callbacks may validate input, update pending state, enqueue work, and return a toast or replacement card.
- Heavy work must move to an async path: enqueue background work first, acknowledge the callback immediately, then patch the card or send a follow-up message when the background step finishes.
- If a new card action can sometimes be fast but can also block on network, disk, subprocesses, or external services, treat it as heavy and keep it out of the callback path.

### Path Rendering

User-visible file paths should follow one rule consistently:

- If the path is inside the active workspace, render it relative to the workspace root.
- If it is outside the workspace, render the full path.

Do not mix basename-only rendering in one surface and full-path rendering in another unless there is a deliberate UX reason.

## Quiet Mode Contract

Canonical quiet modes are:

- `verbose`
- `progress`
- `normal`
- `final`

Semantics:

- `verbose`: fully expanded process messages.
- `progress`: condensed process updates via the working card.
- `normal`: only agent messages, plans, and final output.
- `final`: final answer only.

Config behavior:

- Missing or empty quiet value normalizes to `progress`.
- Invalid configured quiet values fall back to `normal` instead of aborting startup.

Implementation rule:

- Only `progress` may create or update the dynamic `工作中` card.
- Command progress lines normally come from Codex-style structured `commandActions`. A backend that only reports a human description (DSH shell tools) must carry it on the normalized `command_execution` item as `description`, which renders as `Run: <description>`; do not drop the item and do not fall back to dumping the raw command into the working card.
- A `工作中` card may be reused by the first substantive card only when it contains only the reasoning placeholder (`思考中...`). Examples of substantive cards are approval requests, tool user input, elicitation, agent messages, plans, final output, and terminal status cards.
- Once a `工作中` card contains command/file/search/tool progress, it is itself substantive content and must not be patched into approval, final, or terminal output.
- If an approval or other server-request card reuses a reasoning-only `工作中` card, later final output must be sent as a new reply card instead of patching that approval card.
- If a working card already exists and the mode changes, turn-boundary and turn-finish code must still drain it using the same reasoning-only reuse rule instead of leaving it orphaned.

## High-Signal Test Guards

When a change touches one of these contracts, prefer updating the existing guard tests instead of relying only on broad `go test ./...` coverage:

- Turn, thread, and submission lifecycle: `internal/app/critical_paths_test.go`, `internal/app/critical_paths_more_test.go`, `internal/app/state_machine_contracts_test.go`, `internal/app/protocol_business_logic_test.go`
- Server requests, approvals, tool user input, and elicitation: `internal/app/item_started_server_request_test.go`, `internal/app/notifications_branches_more_test.go`, `internal/app/critical_paths_more_test.go`, `internal/app/app_more_test.go`, `internal/app/quiet_working_card_test.go`, `internal/app/async_user_input_test.go`
- Review lifecycle and target mapping: `internal/app/review_critical_test.go`, `internal/app/review_test.go`, plus the live review tests under `internal/codexrpc`
- Workspace new, clone, and path picker flows: `internal/app/path_picker_test.go`, `internal/app/actions_dispatch_more_test.go`, `internal/app/app_more_test.go`
- Upgrade and backend maintenance: `internal/app/upgrade_isolation_test.go`, `internal/app/upgrade_more_test.go`, `internal/app/codex_upgrade_test.go`, `internal/app/claude_upgrade_test.go`
- Backend selection and frontend isolation: `internal/app/backend_selection_test.go`, `internal/app/frontend_idle_test.go`, `internal/app/session_lineage_test.go`
- Menu rendering and navigation: `internal/adapter/feishu/menuutil/menuutil_test.go`, `internal/feishuapp/app_more_test.go`, and the relevant menu or card rendering tests. Verify single-chat and group-chat output together, including the final position of `返回上一级`.
- Cross-scope menu parity: `internal/feishuapp/menu_render_parity_test.go` compares the rendered structure and controls for each common menu family in p2p and group scope.
- Menu back-control label and position: `internal/feishuapp/menu_back_button_contract_test.go` rejects any `返回`-prefixed string literal under `internal/feishuapp` and `internal/adapter/feishu` (the shared label is referenced as `feishu.MenuBackButtonText`), and renders representative card families to check the back control is the final action.
- Menu graph integrity: `internal/feishuapp/menu_graph_guard_test.go` walks every declared menu node from `/menu` through real rendered cards (group/p2p × codex/claude) and enforces: no dead buttons (every emitted action has a registered handler), no undeclared `menu.*` actions, every declared node reachable and rendered in at least one scope/backend, and every page claiming its own breadcrumb path with exactly one final `返回上一级`. Command-bridge pages are opened through their declared slash entrypoints; select-driven pages are reached by simulating dropdown options.
- Menu item command entrypoints: `internal/application/features/registry_test.go` requires every visible menu item to carry a slash command that routes through `HandlesCommand`; pure navigation group pages and back items are the only exemptions.

If a new core contract does not fit one of these buckets, add a named guard test for it instead of relying only on incidental coverage.

## Change Checklists

### When Adding Or Changing A CLI Command

Update all relevant surfaces:

- `cmd/feidex/*` for top-level CLI parsing
- `internal/app/command_registry.go` for in-chat slash command discovery/help
- menu/action routing if the command is exposed in cards
- tests

### When Adding Or Changing A Menu Action

Keep these in sync:

- `internal/feishuapp/menu_specs.go` / feature declarations in `internal/application/features/data.go` (menu nodes, items, commands, action names)
- `internal/feishuapp/action_registry.go` and the `action_registry_*.go` handler sets
- tests for dispatch and card rendering

Menu page cards should be assembled through `menuutil.PageCard` (node, session key, title, body, forward controls): it renders the page's declared breadcrumb and appends the final `返回上一级` control whose target is the node's declared parent, so breadcrumb and back placement cannot drift. Every new page must also be declared as a `MenuNode` in `internal/application/features`; `internal/feishuapp/menu_graph_guard_test.go` fails on pages that render undeclared breadcrumb paths, emit unregistered actions, or leave a declared node unreachable from `/menu`.

General menu-card UI contract:

- This is a system-wide rule for cards in shared menu workflows, not a rule for one command or card. It covers menu entries, submenus, configuration/detail pages, selectors, and form-result cards.
- Use the shared menu/card rendering helpers for p2p and group Conversation scope. Before merging, compare both rendered cards for the same backend and capability; shared controls, order, labels, command hints, layout, breadcrumbs, and navigation must match. Keep scope-specific values in body copy. Group workspace-onboarding may have a distinct entry card, but its completed workspace menus use the shared renderer.
- Test the route from `/menu` using the action values emitted by each rendered card, including forward and back actions, so a registered callback alone cannot hide an unreachable page.
- In any such card that has `返回上一级`, keep it after every other interactive element, including action rows appended before later controls. Add or update a named rendering guard when the card is changed.
- Back controls are labelled `feishu.MenuBackButtonText` and nothing else. Describe the card in the body or breadcrumb rather than naming the destination on the control, and keep command hints on forward controls only. `feishu.BackButtonsLast` and `cards.isBackActionRow` both match this exact string, so a destination-named label silently escapes the ordering rule above.

Additional action-registry rule:

- Card action names are a global namespace. Keep keys unique across all action-registry domain files.

Additional rule for Feishu card actions:

- If the action can trigger clone, download, upload, fetch, review, upgrade, or any other potentially slow workflow, split it into `fast callback ack` plus `async execution`, rather than doing the work inline in the callback handler.

### When Adding Or Changing Config

Sync all of:

- `internal/config/*`
- `config.example.toml`
- `README.md`
- status/menu surfaces if users can inspect or change the value
- tests

Tiered settings (session → group binding → Bot profile → backend global) resolve and persist through shared tables; do not add parallel per-field switches or per-card fallback chains:

- The `Setting` vocabulary and the `BindingField` / `ProfileField` / `GlobalField` / `OverrideSettings` tables live in `internal/domain/routing`; the session-tier table (`SessionField`) lives in `internal/domain/conversation`.
- Write paths (`domain.SetBinding`, `domain.SetProfile`, `application/modelconfig.SettingsService.SaveAuxiliary`, `application/modelconfig.DefaultsService`) must go through these tables. A nil field pointer means "unsupported on this tier/backend" and must surface as an error, never a silent drop. `DefaultsService` is the only place that dual-writes global values and the Bot profile.
- Effective values and their source annotations render from `domain/modelconfig.ResolveTraced` (or `SnapshotService.DesiredTraced`), not from hand-rolled per-card chains.

### When Adding New User-Facing Output

Check:

- quiet-mode delivery gating
- reply card splitting behavior
- message link tracking
- workspace-relative path rendering
- tests for both card and fallback text behavior

## Documentation Hygiene

If behavior changes materially, update:

- `README.md` for user-facing setup/run docs
- `DEVELOPER.md` for contributor constraints and conventions
- `config.example.toml` for current config shape

Do not let examples drift from the codebase.
