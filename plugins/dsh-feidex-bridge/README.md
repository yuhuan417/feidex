# dsh-feidex-bridge

DeepSeek Harness (`dsh`) Web profile plugin that:

1. Exposes a local JSON-RPC 2.0 Unix domain socket bridge (`~/.dsh/feidex-bridge.sock`, mode `0600`) so Feidex can share live sessions, history, workspace bindings, steer/interrupt controls, approvals, user questions, plan mode, goals, compaction, skills, model catalog, and permission presets directly with your running `dsh web` instance.
2. Adds a **Feidex 飞书** settings panel inside DSH Web (**设置 → 插件**) where you can inspect bridge status, scan a QR code with the Feishu mobile app to create a personal Feishu bot, and one-click write the `[[frontend]]` entry (`backend = "dsh"`) into your local `feidex` `config.toml` (with optional `feidex.service` restart).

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
