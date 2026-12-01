# Antigravity (AGY) Backend Design

Feidex integrates Google Antigravity (`agy`) as a first-class backend (`backend = "agy"`) via `agy acp --stdio` (Agent Client Protocol over NDJSON JSON-RPC 2.0).

## Transport & Lifecycle

- **Protocol package**: `internal/agyrpc` manages the `agy acp --stdio` subprocess, JSON-RPC 2.0 request/response correlation, streaming `session/update` notifications, and bidirectional server requests (`session/request_permission`).
- **Default permission flag**: `[agy] dangerously_skip_permissions` defaults to `true` (`*bool`, omitted = `true`), passing `--dangerously-skip-permissions` to `agy acp --stdio` for unattended Feishu execution. Setting `dangerously_skip_permissions = false` enables interactive Feishu approval cards via `session/request_permission`.
- **Shared conversation history**: `agy acp --stdio` reads and writes the same local Antigravity conversation store as the `agy` CLI. `/session list`, `/session resume`, and `/history` operate directly on shared local `agy` sessions.

## Runtime Mapping (`internal/runtime/agy`)

| Feidex Capability | AGY ACP Mechanism |
| --- | --- |
| Start / Resume session | `session/new` / `session/resume` (fallback `session/load`) |
| List sessions | `session/list` |
| History replay | `session/load` notification capture (`user_message_chunk`, `agent_message_chunk`, `tool_call*`) |
| Streaming output | `agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update`, `plan` |
| Images | `promptCapabilities.image = true` (`image` content blocks with base64 data + MIME type) |
| Mid-turn Steer | Concurrent `session/prompt` on active `sessionId`: ACP hands off control from REQ A (`end_turn`) to REQ B without killing running tools; tracked via `InFlightPromptSeq` so REQ A's handoff does not prematurely close the turn |
| `ask_question` | `tool_call`/`tool_call_update` with `name = "ask_question"`, `status = "pending"` pauses turn and renders a Feishu quick/form card; user answer dispatches a continuation `session/prompt` |
| Tool approvals | Bidirectional `session/request_permission` server request renders Feishu approval card (`allow_once` / `allow_always` / `reject_once` / `cancelled`) |
| Interrupt / Stop | `session/cancel` |
| Model & thought level | `session/set_config_option` (`configId: "model"`, `configId: "thought_level"`), catalog synced from session `configOptions` |
| Plan mode | `session/set_config_option` (`configId: "mode"`, `"plan"` / `"default"`) |
| Compact | Sends `"/compact"` via `session/prompt` |
| Skills | Cached from `available_commands_update` notifications |
| Goal | Dispatches `"/goal <objective>"` via `session/prompt` |
| Usage | Tracked from `usage_update` (`used / size`) |
| Status & diagnostics | `/agy`, `/agy check`, `/agy reconnect` |

## Known Limitations

- **Native session fork**: ACP does not expose a `session/fork` RPC; `/session fork` returns a clear unsupported notice rather than silently dropping context.
- **Code review / Fast tier**: `/review` and `/fast` are Codex-specific and hidden when `agy` is active.
