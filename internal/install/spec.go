package install

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"feidex/internal/codexcli"
	"feidex/internal/codexrpc"
	"feidex/internal/config"
)

const selfUpdateTargetLatest = "latest"

// Spec holds everything that differs between CLI backends. The Manager
// implements the rest of the probe/upgrade flow once.
type Spec struct {
	// Name is the capitalized backend name used in user-facing messages.
	Name string
	// CommandName is the default CLI command name.
	CommandName string
	// PackageName is the npm package that provides the CLI.
	PackageName string
	// ParseVersion extracts a version from `<command> --version` output.
	ParseVersion func(stdout string) string
	// UserAgent resolves the User-Agent sent to the npm registry. It may run
	// the CLI, so it takes the manager and a context.
	UserAgent func(m *Manager, ctx context.Context) (string, error)
	// ResolveCommand overrides how the CLI command is located. It returns the
	// command label shown in cards and the resolved executable path.
	ResolveCommand func(ctx context.Context, m *Manager) (command, commandPath string, err error)
	// CurrentVersion overrides running `<command> --version`. Returning an
	// empty version without an error means the installed version is unknown
	// but probing still succeeded.
	CurrentVersion func(ctx context.Context, command, commandPath string) (string, error)
	// UpdateProbeArgs overrides the arguments used to verify self-update
	// support. Nil keeps the default {"update", "--help"}; an empty slice
	// assumes self-update is supported without probing.
	UpdateProbeArgs []string
	// UpdateCommand overrides the displayed self-update command and the
	// support probe. Nil uses the CLI `update` subcommand.
	UpdateCommand func(ctx context.Context, command, commandPath string) (string, error)
	// InstallLatest overrides running `<command> <updateCommand>`.
	InstallLatest func(ctx context.Context, command, commandPath string) error
	// LatestVersion overrides the npm registry lookup.
	LatestVersion func(ctx context.Context, m *Manager) (string, error)
}

// Claude returns the spec for the Claude Code CLI.
func Claude() Spec {
	return Spec{
		Name:         "Claude",
		CommandName:  "claude",
		PackageName:  "@anthropic-ai/claude-code",
		ParseVersion: parseSemverVersion,
		UserAgent: func(m *Manager, ctx context.Context) (string, error) {
			version, err := m.currentVersion(ctx)
			if err != nil {
				return "", err
			}
			return claudeUserAgent(version), nil
		},
	}
}

// Codex returns the spec for the Codex CLI.
func Codex() Spec {
	return Spec{
		Name:         "Codex",
		CommandName:  "codex",
		PackageName:  "@openai/codex",
		ParseVersion: codexcli.ParseVersion,
		UserAgent: func(m *Manager, ctx context.Context) (string, error) {
			return codexUserAgentLookup(ctx, m.commandOrDefault())
		},
	}
}

// DSH returns the spec for the DeepSeek Harness CLI. DSH has no built-in
// update subcommand: an installed CLI is upgraded through npm, while the npx
// fallback is upgraded by refreshing the cached @deepseek-ai/dsh@latest
// package and restarting the bridge.
func DSH(cfg config.DSHConfig) Spec {
	return Spec{
		Name:         "DSH",
		CommandName:  "dsh",
		PackageName:  "@deepseek-ai/dsh",
		ParseVersion: parseSemverVersion,
		ResolveCommand: func(_ context.Context, _ *Manager) (string, string, error) {
			command, path, _, err := resolveDSHLaunch(cfg)
			return command, path, err
		},
		CurrentVersion: func(ctx context.Context, command, commandPath string) (string, error) {
			_, _, mode, err := resolveDSHLaunch(cfg)
			if err != nil {
				return "", err
			}
			if mode != dshLaunchCLI {
				return "", nil
			}
			stdout, stderr, err := commandRunner(ctx, commandPathOr(command, commandPath), "--version")
			if err != nil {
				return "", fmt.Errorf("读取当前版本失败: %s", FirstNonEmpty(stderr, err.Error()))
			}
			version := parseSemverVersion(stdout)
			if version == "" {
				return "", fmt.Errorf("解析当前版本失败: %q", strings.TrimSpace(stdout))
			}
			return version, nil
		},
		UpdateCommand: func(_ context.Context, _, commandPath string) (string, error) {
			_, resolvedPath, mode, err := resolveDSHLaunch(cfg)
			if err != nil {
				return "", err
			}
			targetPath := FirstNonEmpty(commandPath, resolvedPath)
			if mode == dshLaunchNpx {
				if _, err := resolveDSHNpxExecutable(cfg, targetPath); err != nil {
					return "", fmt.Errorf("未找到 npx，无法刷新 DSH CLI 包缓存")
				}
				return "npx -y @deepseek-ai/dsh@latest", nil
			}
			if _, err := resolveDSHNpmExecutable(cfg, targetPath); err != nil {
				return "", fmt.Errorf("未找到 npm，无法升级 DSH CLI")
			}
			return "npm install -g @deepseek-ai/dsh@latest", nil
		},
		InstallLatest: func(ctx context.Context, _, commandPath string) error {
			_, resolvedPath, mode, err := resolveDSHLaunch(cfg)
			if err != nil {
				return err
			}
			targetPath := FirstNonEmpty(commandPath, resolvedPath)
			if mode == dshLaunchNpx {
				npxBin, err := resolveDSHNpxExecutable(cfg, targetPath)
				if err != nil {
					return fmt.Errorf("未找到 npx，无法刷新 DSH CLI 包缓存")
				}
				_, stderr, err := commandRunner(ctx, npxBin, "-y", "@deepseek-ai/dsh@latest", "--version")
				if err != nil {
					return fmt.Errorf("刷新 DSH CLI 包缓存失败: %s", FirstNonEmpty(stderr, err.Error()))
				}
				return nil
			}
			npmBin, err := resolveDSHNpmExecutable(cfg, targetPath)
			if err != nil {
				return fmt.Errorf("未找到 npm，无法升级 DSH CLI")
			}
			_, stderr, err := commandRunner(ctx, npmBin, "install", "-g", "@deepseek-ai/dsh@latest")
			if err != nil {
				return fmt.Errorf("升级 DSH CLI 失败: %s", FirstNonEmpty(stderr, err.Error()))
			}
			return nil
		},
	}
}

// AGY returns the spec for the Antigravity CLI. The CLI owns `agy update` and
// publishes its latest version as a GitHub release tag.
func AGY() Spec {
	return Spec{
		Name:            "AGY",
		CommandName:     "agy",
		ParseVersion:    parseSemverVersion,
		UpdateProbeArgs: []string{},
		LatestVersion: func(ctx context.Context, _ *Manager) (string, error) {
			return agyLatestVersionLookup(ctx)
		},
	}
}

type dshLaunchMode int

const (
	dshLaunchCLI dshLaunchMode = iota
	dshLaunchNpx
)

func commandPathOr(command, commandPath string) string {
	if strings.TrimSpace(commandPath) != "" {
		return commandPath
	}
	return command
}

func trimWindowsExecutableExt(name string) string {
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		if strings.HasSuffix(name, ext) {
			return strings.TrimSuffix(name, ext)
		}
	}
	return name
}

func resolveDSHNpxExecutable(cfg config.DSHConfig, commandPath string) (string, error) {
	start := strings.TrimSpace(cfg.StartCommand)
	if strings.ContainsAny(start, `/\`) && strings.TrimSpace(commandPath) != "" {
		return strings.TrimSpace(commandPath), nil
	}
	if _, err := exec.LookPath("npx"); err != nil {
		if strings.TrimSpace(commandPath) != "" {
			return strings.TrimSpace(commandPath), nil
		}
		return "", err
	}
	return "npx", nil
}

func resolveDSHNpmExecutable(cfg config.DSHConfig, commandPath string) (string, error) {
	start := strings.TrimSpace(cfg.StartCommand)
	if strings.ContainsAny(start, `/\`) && strings.TrimSpace(commandPath) != "" {
		if sibling, err := exec.LookPath(filepath.Join(filepath.Dir(commandPath), "npm")); err == nil {
			return sibling, nil
		}
	}
	if _, err := exec.LookPath("npm"); err != nil {
		return "", err
	}
	return "npm", nil
}

func resolveDSHLaunch(cfg config.DSHConfig) (command, commandPath string, mode dshLaunchMode, err error) {
	start := strings.TrimSpace(cfg.StartCommand)
	if start != "" {
		base := trimWindowsExecutableExt(strings.ToLower(filepath.Base(start)))
		switch base {
		case "dsh":
			path, lookErr := exec.LookPath(start)
			if lookErr != nil {
				return base, "", dshLaunchCLI, fmt.Errorf("未找到 DSH 启动命令 %q: %w", start, lookErr)
			}
			return base, path, dshLaunchCLI, nil
		case "npx":
			if argsErr := validateDSHNpxStartArgs(cfg.StartArgs); argsErr != nil {
				return base, "", dshLaunchNpx, argsErr
			}
			path, lookErr := exec.LookPath(start)
			if lookErr != nil {
				return base, "", dshLaunchNpx, fmt.Errorf("未找到 DSH 启动命令 %q: %w", start, lookErr)
			}
			return base, path, dshLaunchNpx, nil
		default:
			return base, "", dshLaunchCLI, fmt.Errorf("当前 DSH 启动命令 %q 不支持自动升级；请使用 `dsh` CLI 或 `npx @deepseek-ai/dsh@latest`", start)
		}
	}
	if path, lookErr := exec.LookPath("dsh"); lookErr == nil {
		return "dsh", path, dshLaunchCLI, nil
	}
	if path, lookErr := exec.LookPath("npx"); lookErr == nil {
		return "npx", path, dshLaunchNpx, nil
	}
	return "", "", dshLaunchCLI, fmt.Errorf("未找到可用的 DSH 启动命令：请安装 `dsh` CLI、确保 `npx` 在 PATH 中，或在 config.toml 配置 `[dsh] start_command` 与 `start_args`")
}

func validateDSHNpxStartArgs(args []string) error {
	referencesLatest := false
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "@deepseek-ai/dsh" {
			return fmt.Errorf("DSH 启动参数未指定 `@deepseek-ai/dsh@latest`（与 npx `@latest` 缓存目录不一致），不支持自动升级")
		}
		if !strings.HasPrefix(trimmed, "@deepseek-ai/dsh@") {
			continue
		}
		version := strings.TrimPrefix(trimmed, "@deepseek-ai/dsh@")
		if !strings.EqualFold(version, "latest") {
			return fmt.Errorf("DSH 启动参数固定了版本 %q，不支持自动升级", trimmed)
		}
		referencesLatest = true
	}
	if !referencesLatest {
		return fmt.Errorf("无法确认 DSH 启动参数使用 `@deepseek-ai/dsh@latest`，不支持自动升级")
	}
	return nil
}

// codexUserAgentLookup is a seam: tests replace it to avoid starting a real
// app-server process.
var codexUserAgentLookup = func(ctx context.Context, command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		command = "codex"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := codexrpc.New(config.CodexConfig{Command: command})
	if err := client.Start(probeCtx, false); err != nil {
		return "", err
	}
	defer func() { _ = client.Close() }()
	userAgent := strings.TrimSpace(client.UserAgent())
	if userAgent == "" {
		return "", fmt.Errorf("codex initialize response missing userAgent")
	}
	return userAgent, nil
}

func claudeUserAgent(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return ""
	}
	return "claude-cli/" + version + " (external, cli)"
}

var versionPattern = regexp.MustCompile(`\bv?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?\b`)

// parseSemverVersion pulls the first semver-looking token out of raw CLI output.
func parseSemverVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	version := versionPattern.FindString(raw)
	return strings.TrimPrefix(strings.TrimSpace(version), "v")
}
