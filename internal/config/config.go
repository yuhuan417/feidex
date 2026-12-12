package config

import (
	"bytes"
	"errors"
	"feidex/internal/domain/workspace"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

const DefaultShutdownTimeout = 10 * time.Second

type Config struct {
	DataDir    string           `toml:"data_dir"`
	Log        LogConfig        `toml:"log"`
	Feishu     FeishuConfig     `toml:"feishu"`
	Frontends  []FrontendConfig `toml:"frontend"`
	Codex      CodexConfig      `toml:"codex"`
	Claude     ClaudeConfig     `toml:"claude"`
	DSH        DSHConfig        `toml:"dsh"`
	AGY        AGYConfig        `toml:"agy"`
	Daemon     DaemonConfig     `toml:"daemon"`
	Workspaces []Workspace      `toml:"workspace"`
}

type LogConfig struct {
	Level string `toml:"level"`
}

type FeishuConfig struct {
	Backend        string    `toml:"backend"`
	AutoRetry      bool      `toml:"codex_auto_retry"`
	AppID          string    `toml:"app_id"`
	AppSecret      string    `toml:"app_secret"`
	Domain         string    `toml:"domain"`
	AllowFrom      []string  `toml:"allow_from"`
	DebugAllowFrom []string  `toml:"debug_allow_from"`
	CardEnabled    bool      `toml:"card_enabled"`
	Quiet          QuietMode `toml:"quiet"`
}

type FrontendConfig struct {
	ID string `toml:"id"`
	FeishuConfig
}

type ResolvedFrontend struct {
	ID          string
	Backend     string
	Feishu      FeishuConfig
	ConfigIndex int
}

type CodexConfig struct {
	Command                 string   `toml:"command"`
	Transport               string   `toml:"transport"`
	WSURL                   string   `toml:"ws_url"`
	WSBearerToken           string   `toml:"ws_bearer_token"`
	ExperimentalAPI         bool     `toml:"experimental_api"`
	ServiceName             string   `toml:"service_name"`
	AppServerDir            string   `toml:"app_server_dir"`
	Model                   string   `toml:"model"`
	ReasoningEffort         string   `toml:"reasoning_effort"`
	PlanModel               string   `toml:"plan_model"`
	PlanReasoningEffort     string   `toml:"plan_reasoning_effort"`
	ReviewModel             string   `toml:"review_model"`
	SubagentModel           string   `toml:"subagent_model"`
	SubagentReasoningEffort string   `toml:"subagent_reasoning_effort"`
	ModelOptions            []string `toml:"model_options"`
}

type ClaudeConfig struct {
	Command                    string   `toml:"command"`
	Model                      string   `toml:"model"`
	SmallModel                 string   `toml:"small_model"`
	SubagentModel              string   `toml:"subagent_model"`
	ModelOptions               []string `toml:"model_options"`
	Effort                     string   `toml:"effort"`
	PermissionMode             string   `toml:"permission_mode"`
	DangerouslySkipPermissions bool     `toml:"dangerously_skip_permissions"`
	DisablePlugins             bool     `toml:"disable_plugins"`
	SystemPrompt               string   `toml:"system_prompt"`
	PermissionPromptToolStdio  bool     `toml:"permission_prompt_tool_stdio"`
}

type DSHConfig struct {
	SocketPath      string   `toml:"socket_path"`
	Model           string   `toml:"model"`
	ReasoningEffort string   `toml:"reasoning_effort"`
	ModelOptions    []string `toml:"model_options"`
	PermissionMode  string   `toml:"permission_mode"`
	AgentPreset     string   `toml:"agent_preset"`

	// AutoStart makes Feidex start `dsh web` when the bridge socket is missing
	// or refuses connections. Nil means enabled.
	AutoStart *bool `toml:"auto_start"`
	// StartCommand overrides the auto-start command. When empty, Feidex uses
	// `dsh` from PATH and falls back to `npx -y @deepseek-ai/dsh@latest`.
	StartCommand string `toml:"start_command"`
	// StartArgs overrides the auto-start arguments. Requires StartCommand.
	StartArgs []string `toml:"start_args"`
	// StartTimeoutSeconds bounds how long Feidex waits for the bridge socket
	// after launching. Zero or negative means the default (60 seconds).
	StartTimeoutSeconds int `toml:"start_timeout_seconds"`
	// StartLog is the auto-start log file. Empty means a per-user cache path.
	StartLog string `toml:"start_log"`
}

// AutoStartEnabled reports whether Feidex may launch `dsh web` on demand.
func (c DSHConfig) AutoStartEnabled() bool {
	if c.AutoStart == nil {
		return true
	}
	return *c.AutoStart
}

// StartTimeout returns the bounded wait for a started backend to expose its bridge socket.
func (c DSHConfig) StartTimeout() time.Duration {
	seconds := c.StartTimeoutSeconds
	if seconds <= 0 {
		seconds = 60
	}
	return time.Duration(seconds) * time.Second
}

type AGYConfig struct {
	Command                    string   `toml:"command"`
	Args                       []string `toml:"args,omitempty"`
	Model                      string   `toml:"model"`
	ReasoningEffort            string   `toml:"reasoning_effort"`
	ModelOptions               []string `toml:"model_options"`
	PermissionMode             string   `toml:"permission_mode"`
	DangerouslySkipPermissions *bool    `toml:"dangerously_skip_permissions"`
	Sandbox                    bool     `toml:"sandbox"`
	ProcessPerSession          bool     `toml:"process_per_session"`
	Agent                      string   `toml:"agent"`
}

func (c AGYConfig) SkipPermissions() bool {
	if c.DangerouslySkipPermissions == nil {
		return true
	}
	return *c.DangerouslySkipPermissions
}

func boolPtr(v bool) *bool {
	return &v
}

type DaemonConfig struct {
	ServiceName string `toml:"service_name"`
}

const (
	RuntimeBackendCodex  = "codex"
	RuntimeBackendClaude = "claude"
	RuntimeBackendDSH    = "dsh"
	RuntimeBackendAGY    = "agy"
	DefaultFrontendID    = "default"
)

// Feishu/Lark Open Platform domains. The Go SDK is shared between the two
// products; only the Open Platform base URL differs.
const (
	FeishuDomainFeishu = "feishu"
	FeishuDomainLark   = "lark"

	feishuOpenBaseURL = "https://open.feishu.cn"
	larkOpenBaseURL   = "https://open.larksuite.com"
)

// OpenBaseURL returns the Open Platform base URL for the configured domain.
// Defaults to Feishu (open.feishu.cn) when domain is unset.
func (c FeishuConfig) OpenBaseURL() string {
	if c.Domain == FeishuDomainLark {
		return larkOpenBaseURL
	}
	return feishuOpenBaseURL
}

func Default() *Config {
	return &Config{
		DataDir: ".feidex-data",
		Log: LogConfig{
			Level: "info",
		},
		Feishu: defaultFeishuConfig(),
		Codex: CodexConfig{
			Command:         "codex",
			Transport:       "stdio",
			ExperimentalAPI: true,
			ServiceName:     "feidex",
		},
		Claude: ClaudeConfig{
			Command:                    "claude",
			Model:                      "sonnet",
			PermissionMode:             "bypassPermissions",
			DangerouslySkipPermissions: true,
			PermissionPromptToolStdio:  true,
		},
		DSH: DSHConfig{
			PermissionMode:      "danger-full-access",
			AutoStart:           boolPtr(true),
			StartTimeoutSeconds: 60,
		},
		AGY: AGYConfig{
			Command:                    "agy",
			DangerouslySkipPermissions: boolPtr(true),
		},
		Daemon: DaemonConfig{
			ServiceName: "feidex",
		},
		Workspaces: []Workspace{
			{
				ID:                   "default",
				Name:                 "Default",
				Cwd:                  ".",
				ApprovalPolicy:       "never",
				SandboxMode:          "danger-full-access",
				MultiAgentMode:       "explicitRequestOnly",
				ClaudePermissionMode: "",
			},
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("config file %q does not exist", path)
	}
	if _, err := toml.DecodeFile(path, cfg); err != nil {
		return nil, err
	}
	if err := cfg.Normalize(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) Normalize(baseDir string) error {
	if c.Codex.Command == "" {
		c.Codex.Command = "codex"
	}
	c.Codex.Transport = strings.TrimSpace(c.Codex.Transport)
	c.Codex.WSURL = strings.TrimSpace(c.Codex.WSURL)
	c.Codex.WSBearerToken = strings.TrimSpace(c.Codex.WSBearerToken)
	c.Codex.ServiceName = strings.TrimSpace(c.Codex.ServiceName)
	if c.Codex.ServiceName == "" {
		c.Codex.ServiceName = "feidex"
	}
	c.Codex.AppServerDir = strings.TrimSpace(c.Codex.AppServerDir)
	if c.Codex.AppServerDir != "" && !filepath.IsAbs(c.Codex.AppServerDir) {
		c.Codex.AppServerDir = filepath.Clean(filepath.Join(baseDir, c.Codex.AppServerDir))
	}
	c.Daemon.ServiceName = strings.TrimSpace(c.Daemon.ServiceName)
	if c.Daemon.ServiceName == "" {
		c.Daemon.ServiceName = "feidex"
	}
	c.Codex.Model = strings.TrimSpace(c.Codex.Model)
	c.Codex.ReasoningEffort = strings.TrimSpace(c.Codex.ReasoningEffort)
	c.Codex.PlanModel = strings.TrimSpace(c.Codex.PlanModel)
	c.Codex.PlanReasoningEffort = strings.TrimSpace(c.Codex.PlanReasoningEffort)
	c.Codex.ReviewModel = strings.TrimSpace(c.Codex.ReviewModel)
	c.Codex.SubagentModel = strings.TrimSpace(c.Codex.SubagentModel)
	c.Codex.SubagentReasoningEffort = strings.TrimSpace(c.Codex.SubagentReasoningEffort)
	c.Codex.ModelOptions = normalizeStringList(c.Codex.ModelOptions)
	c.Claude.Command = strings.TrimSpace(c.Claude.Command)
	if c.Claude.Command == "" {
		c.Claude.Command = "claude"
	}
	c.Claude.Model = strings.TrimSpace(c.Claude.Model)
	c.Claude.SmallModel = strings.TrimSpace(c.Claude.SmallModel)
	c.Claude.SubagentModel = strings.TrimSpace(c.Claude.SubagentModel)
	if c.Claude.Model == "" {
		c.Claude.Model = "sonnet"
	}
	c.Claude.ModelOptions = normalizeStringList(c.Claude.ModelOptions)
	claudeEffort, err := NormalizeClaudeEffort(c.Claude.Effort)
	if err != nil {
		return err
	}
	c.Claude.Effort = claudeEffort
	// feidex drives Claude from Feishu with no terminal to answer permission
	// prompts, so the CLI is always launched with permissions skipped. The
	// stored value is not a knob: a config that sets it false is normalized
	// back to true rather than failing to load.
	c.Claude.DangerouslySkipPermissions = true
	c.Claude.PermissionMode = normalizeClaudePermissionMode(c.Claude.PermissionMode)
	if !isSupportedClaudePermissionMode(c.Claude.PermissionMode) {
		return fmt.Errorf("unsupported claude.permission_mode %q", c.Claude.PermissionMode)
	}
	c.Claude.SystemPrompt = strings.TrimSpace(c.Claude.SystemPrompt)
	c.DSH.SocketPath = strings.TrimSpace(c.DSH.SocketPath)
	c.DSH.Model = strings.TrimSpace(c.DSH.Model)
	c.DSH.ReasoningEffort = strings.TrimSpace(c.DSH.ReasoningEffort)
	c.DSH.ModelOptions = normalizeStringList(c.DSH.ModelOptions)
	c.DSH.PermissionMode = strings.TrimSpace(c.DSH.PermissionMode)
	if c.DSH.PermissionMode == "" {
		c.DSH.PermissionMode = "danger-full-access"
	}
	c.DSH.AgentPreset = strings.TrimSpace(c.DSH.AgentPreset)
	c.DSH.StartCommand = strings.TrimSpace(c.DSH.StartCommand)
	c.DSH.StartArgs = trimStringList(c.DSH.StartArgs)
	if c.DSH.StartCommand == "" && len(c.DSH.StartArgs) > 0 {
		return errors.New("dsh.start_args requires dsh.start_command")
	}
	if c.DSH.StartTimeoutSeconds < 0 {
		return errors.New("dsh.start_timeout_seconds must not be negative")
	}
	if c.DSH.StartTimeoutSeconds == 0 {
		c.DSH.StartTimeoutSeconds = 60
	}
	c.DSH.StartLog = strings.TrimSpace(c.DSH.StartLog)
	c.AGY.Command = strings.TrimSpace(c.AGY.Command)
	if c.AGY.Command == "" {
		c.AGY.Command = "agy"
	}
	c.AGY.Args = normalizeStringList(c.AGY.Args)
	c.AGY.Model = strings.TrimSpace(c.AGY.Model)
	agyEffort, err := NormalizeAGYEffort(c.AGY.ReasoningEffort)
	if err != nil {
		return err
	}
	c.AGY.ReasoningEffort = agyEffort
	c.AGY.ModelOptions = normalizeStringList(c.AGY.ModelOptions)
	c.AGY.PermissionMode = normalizeOptionalAGYPermissionMode(c.AGY.PermissionMode)
	if c.AGY.PermissionMode != "" && !isSupportedAGYPermissionMode(c.AGY.PermissionMode) {
		return fmt.Errorf("unsupported agy.permission_mode %q", c.AGY.PermissionMode)
	}
	if c.AGY.DangerouslySkipPermissions == nil {
		c.AGY.DangerouslySkipPermissions = boolPtr(true)
	}
	c.AGY.Agent = strings.TrimSpace(c.AGY.Agent)
	level, err := NormalizeLogLevel(c.Log.Level)
	if err != nil {
		return err
	}
	c.Log.Level = level
	switch {
	case c.Codex.WSURL != "" || c.Codex.WSBearerToken != "":
		return errors.New("codex websocket transport has been removed; use stdio only")
	case c.Codex.Transport == "":
		c.Codex.Transport = "stdio"
	case strings.EqualFold(c.Codex.Transport, "ws"):
		return errors.New("codex websocket transport has been removed; use stdio only")
	case strings.EqualFold(c.Codex.Transport, "stdio"):
		c.Codex.Transport = "stdio"
	default:
		return fmt.Errorf("unsupported codex.transport %q; only stdio is supported", c.Codex.Transport)
	}
	if err := normalizeFeishuConfig(&c.Feishu); err != nil {
		return err
	}
	seenFrontends := map[string]struct{}{}
	for i := range c.Frontends {
		frontend := &c.Frontends[i]
		frontend.ID = strings.TrimSpace(frontend.ID)
		if frontend.ID == "" {
			return errors.New("frontend.id is required")
		}
		if strings.Contains(frontend.ID, ":") {
			return fmt.Errorf("frontend %q id must not contain ':'", frontend.ID)
		}
		if _, ok := seenFrontends[frontend.ID]; ok {
			return fmt.Errorf("duplicate frontend id %q", frontend.ID)
		}
		seenFrontends[frontend.ID] = struct{}{}
		frontend.FeishuConfig.Backend = normalizeBackendName(frontend.FeishuConfig.Backend)
		if err := normalizeFeishuConfig(&frontend.FeishuConfig); err != nil {
			return fmt.Errorf("frontend %q: %w", frontend.ID, err)
		}
	}
	if len(c.Workspaces) == 0 {
		return errors.New("at least one [[workspace]] is required")
	}
	seen := map[string]struct{}{}
	for i := range c.Workspaces {
		ws := &c.Workspaces[i]
		ws.ID = strings.TrimSpace(ws.ID)
		ws.Name = strings.TrimSpace(ws.Name)
		ws.Cwd = strings.TrimSpace(ws.Cwd)
		if ws.ID == "" {
			return errors.New("workspace.id is required")
		}
		if ws.Name == "" {
			ws.Name = ws.ID
		}
		if ws.Cwd == "" {
			return fmt.Errorf("workspace %q cwd is required", ws.ID)
		}
		if !filepath.IsAbs(ws.Cwd) {
			ws.Cwd = filepath.Clean(filepath.Join(baseDir, ws.Cwd))
		}
		if ws.ApprovalPolicy == "" {
			ws.ApprovalPolicy = "never"
		}
		if ws.SandboxMode == "" {
			ws.SandboxMode = "danger-full-access"
		}
		if ws.MultiAgentMode == "" {
			ws.MultiAgentMode = "explicitRequestOnly"
		}
		ws.ClaudePermissionMode = normalizeOptionalClaudePermissionMode(ws.ClaudePermissionMode)
		if ws.ClaudePermissionMode != "" && !isSupportedClaudePermissionMode(ws.ClaudePermissionMode) {
			return fmt.Errorf("workspace %q has unsupported claude_permission_mode %q", ws.ID, ws.ClaudePermissionMode)
		}
		ws.DSHPermissionMode = strings.TrimSpace(ws.DSHPermissionMode)
		ws.AGYPermissionMode = normalizeOptionalAGYPermissionMode(ws.AGYPermissionMode)
		if ws.AGYPermissionMode != "" && !isSupportedAGYPermissionMode(ws.AGYPermissionMode) {
			return fmt.Errorf("workspace %q has unsupported agy_permission_mode %q", ws.ID, ws.AGYPermissionMode)
		}
		if _, ok := seen[ws.ID]; ok {
			return fmt.Errorf("duplicate workspace id %q", ws.ID)
		}
		seen[ws.ID] = struct{}{}
	}
	if c.DataDir != "" && !filepath.IsAbs(c.DataDir) {
		c.DataDir = filepath.Clean(filepath.Join(baseDir, c.DataDir))
	}
	return nil
}

func defaultFeishuConfig() FeishuConfig {
	return FeishuConfig{
		CardEnabled: true,
		Quiet:       QuietModeProgress,
	}
}

func normalizeFeishuConfig(cfg *FeishuConfig) error {
	if cfg == nil {
		return nil
	}
	cfg.Backend = normalizeBackendName(cfg.Backend)
	switch cfg.Backend {
	case "", RuntimeBackendCodex, RuntimeBackendClaude, RuntimeBackendDSH, RuntimeBackendAGY:
	default:
		return fmt.Errorf("unsupported feishu.backend %q; must be unset, %q, %q, %q, or %q", cfg.Backend, RuntimeBackendCodex, RuntimeBackendClaude, RuntimeBackendDSH, RuntimeBackendAGY)
	}
	domain, err := normalizeFeishuDomain(cfg.Domain)
	if err != nil {
		return err
	}
	cfg.Domain = domain
	quietMode, err := ParseQuietMode(cfg.Quiet)
	if err != nil {
		quietMode = QuietModeNormal
	}
	cfg.Quiet = quietMode
	return nil
}

// normalizeFeishuDomain canonicalizes a domain value to FeishuDomainFeishu or
// FeishuDomainLark. An empty value defaults to Feishu.
func normalizeFeishuDomain(domain string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case "", FeishuDomainFeishu:
		return FeishuDomainFeishu, nil
	case FeishuDomainLark:
		return FeishuDomainLark, nil
	default:
		return "", fmt.Errorf("unsupported feishu.domain %q; must be unset, %q, or %q", domain, FeishuDomainFeishu, FeishuDomainLark)
	}
}

func (c *Config) ResolvedFrontends() []ResolvedFrontend {
	if c == nil {
		return nil
	}
	if len(c.Frontends) == 0 {
		feishuCfg := c.Feishu
		return []ResolvedFrontend{{
			ID:          DefaultFrontendID,
			Backend:     normalizeBackendName(feishuCfg.Backend),
			Feishu:      feishuCfg,
			ConfigIndex: -1,
		}}
	}
	out := make([]ResolvedFrontend, 0, len(c.Frontends))
	for i := range c.Frontends {
		frontend := c.Frontends[i]
		frontend.FeishuConfig.Backend = normalizeBackendName(frontend.FeishuConfig.Backend)
		out = append(out, ResolvedFrontend{
			ID:          strings.TrimSpace(frontend.ID),
			Backend:     frontend.FeishuConfig.Backend,
			Feishu:      frontend.FeishuConfig,
			ConfigIndex: i,
		})
	}
	return out
}

func NormalizeLogLevel(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "":
		return "info", nil
	case "debug", "info", "warn", "error":
		return value, nil
	case "warning":
		return "warn", nil
	default:
		return "", fmt.Errorf("unsupported log.level %q", value)
	}
}

func ParseLogLevel(value string) (slog.Level, error) {
	normalized, err := NormalizeLogLevel(value)
	if err != nil {
		return slog.LevelInfo, err
	}
	switch normalized {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, nil
	}
}

func Save(path string, cfg *Config) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func normalizeStringList(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// trimStringList trims each entry while preserving order and duplicates, which
// matters for command-line arguments that are repeated intentionally.
func trimStringList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	return out
}

func FindWorkspace(cfg *Config, id string) *Workspace {
	for i := range cfg.Workspaces {
		if cfg.Workspaces[i].ID == id {
			return &cfg.Workspaces[i]
		}
	}
	return nil
}

func normalizeBackendName(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return ""
	case RuntimeBackendCodex:
		return RuntimeBackendCodex
	case RuntimeBackendClaude:
		return RuntimeBackendClaude
	case RuntimeBackendDSH:
		return RuntimeBackendDSH
	case RuntimeBackendAGY:
		return RuntimeBackendAGY
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

// normalizeClaudePermissionMode resolves the global [claude] setting, which is
// the root of the permission chain: it has no layer above it, so unset and the
// literal "default" land on the product posture — unattended, i.e.
// bypassPermissions, matching config.Default(). Workspace and session values go
// through normalizeOptionalClaudePermissionMode instead, where "default" keeps
// its meaning of "follow the layer above".
func normalizeClaudePermissionMode(value string) string {
	switch strings.TrimSpace(value) {
	case "", "default":
		return "bypassPermissions"
	case "acceptEdits", "plan", "bypassPermissions":
		return strings.TrimSpace(value)
	default:
		return strings.TrimSpace(value)
	}
}

func isSupportedClaudePermissionMode(value string) bool {
	switch strings.TrimSpace(value) {
	case "default", "acceptEdits", "plan", "bypassPermissions":
		return true
	default:
		return false
	}
}

// normalizeOptionalClaudePermissionMode resolves a workspace setting. Unset and
// the literal "default" both mean "follow the layer above", so they are kept as
// written rather than pinned to a copy of the global mode.
func normalizeOptionalClaudePermissionMode(value string) string {
	switch strings.TrimSpace(value) {
	case "", "default":
		return strings.TrimSpace(value)
	case "acceptEdits", "plan", "bypassPermissions":
		return strings.TrimSpace(value)
	default:
		return strings.TrimSpace(value)
	}
}

var supportedClaudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

func SupportedClaudeEfforts() []string {
	out := make([]string, len(supportedClaudeEfforts))
	copy(out, supportedClaudeEfforts)
	return out
}

func NormalizeClaudeEffort(value string) (string, error) {
	raw := strings.TrimSpace(value)
	switch strings.ToLower(raw) {
	case "", "default", "auto":
		return "", nil
	case "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(raw), nil
	default:
		return "", fmt.Errorf("unsupported claude.effort %q", raw)
	}
}

var supportedAGYEfforts = []string{"low", "medium", "high", "xhigh"}

func SupportedAGYEfforts() []string {
	out := make([]string, len(supportedAGYEfforts))
	copy(out, supportedAGYEfforts)
	return out
}

func NormalizeAGYEffort(value string) (string, error) {
	raw := strings.TrimSpace(value)
	switch strings.ToLower(raw) {
	case "", "default", "auto":
		return "", nil
	case "low", "medium", "high", "xhigh":
		return strings.ToLower(raw), nil
	default:
		return "", fmt.Errorf("unsupported agy.reasoning_effort %q", raw)
	}
}

func normalizeOptionalAGYPermissionMode(value string) string {
	return strings.TrimSpace(value)
}

func isSupportedAGYPermissionMode(value string) bool {
	switch strings.TrimSpace(value) {
	case "default", "accept-edits", "auto", "plan":
		return true
	default:
		return false
	}
}

// Workspace is the configuration serialization of the domain workspace.
type Workspace = workspace.Workspace
