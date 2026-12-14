# dsh-feidex-bridge

DeepSeek Harness (`dsh`) Web profile plugin that:

1. Exposes a local JSON-RPC 2.0 Unix domain socket bridge (`~/.dsh/feidex-bridge.sock`, mode `0600`) so Feidex can share live sessions, history, workspace bindings, steer/interrupt controls, approvals, user questions, plan mode, goals, compaction, skills, model catalog, and permission presets directly with your running `dsh web` instance.
2. Adds a **Feidex 飞书** panel in two DSH Web surfaces — a **设置 → Feidex 飞书** section and the bundle configuration on **插件 → dsh-feidex-bridge** — where you can inspect bridge status, scan a QR code with the Feishu mobile app to create a personal Feishu bot, and one-click write the `[[frontend]]` entry (`backend = "dsh"`) into your local `feidex` `config.toml` (with optional `feidex.service` restart).

## DSH compatibility

The plugin adapts to both Host lines and needs no version pin:

- **DSH 0.2.x** — model catalog comes from `sessionController.modelCatalog`; the panel renders through `settings.section` and `plugins.bundle.config`.
- **DSH 0.3.x** — the catalog moved to the `modelController` service (`models` Remote namespace) and the `settings.plugins.tab` slot was removed, so the panel keeps rendering through `settings.section` and `plugins.bundle.config`.

Verified against `0.2.2-rc.5` (current `latest`) and `0.3.0-rc.1` (current `next`). DSH 0.3 raises the Node.js floor to `^24.22.3 || >=26.13.1`; that requirement belongs to the Host, not to this plugin.

### Session event access

DSH 0.3 deprecated synchronous history readers (`Session.snapshotEvents`, `SessionObservation.events`), so `session-events.mjs` isolates the difference:

- The open turn comes from the `turnBoundary` Session projection both Host lines register — no event scan.
- History reads use `Session.readEvents()` on 0.3 and fall back to `snapshotEvents()` on 0.2.
- Approval cards read the tool call from a bounded cache fed by the live `session/event` stream; a call that predates the bridge costs one read starting at the open turn, never a full-log scan.


## Install into `dsh web`

Choose either remote GitHub installation method (no local clone required):

1. **GitHub Release tarball (recommended, fastest):**

```bash
npx @deepseek-ai/dsh@latest plugin --profile web add https://github.com/yuhuan417/feidex/releases/latest/download/dsh-feidex-bridge.tgz
```

2. **GitHub repository subdirectory (tracks default branch, or pin a ref/tag):**

```bash
npx @deepseek-ai/dsh@latest plugin --profile web add 'github:yuhuan417/feidex#path:plugins/dsh-feidex-bridge'
# Pin a specific release tag or branch (keep quotes so the shell does not split on &):
# npx @deepseek-ai/dsh@latest plugin --profile web add 'github:yuhuan417/feidex#v1.42.0&path:plugins/dsh-feidex-bridge'
```

3. **Local checkout (for local plugin development):**

```bash
npx @deepseek-ai/dsh@latest plugin --profile web add /absolute/path/to/feidex/plugins/dsh-feidex-bridge
```

Then restart `npx @deepseek-ai/dsh@latest web`.

## Configuration

Optional environment variables:

```bash
export DSH_FEIDEX_BRIDGE_SOCKET=/path/to/feidex-bridge.sock
export FEIDEX_CONFIG=/path/to/config.toml
export FEIDEX_BIN=/path/to/feidex
```

By default:
- Socket path: `$DSH_HOME/feidex-bridge.sock` (or `~/.dsh/feidex-bridge.sock`)
- `feidex` config and binary paths are auto-detected from `~/.config/systemd/user/feidex.service` and `~/feidex-daemon/`.
