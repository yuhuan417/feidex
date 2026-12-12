package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFeishuDomainNormalizationAndBaseURL(t *testing.T) {
	cases := []struct {
		input   string
		want    string
		baseURL string
		wantErr bool
	}{
		{input: "", want: FeishuDomainFeishu, baseURL: "https://open.feishu.cn"},
		{input: "feishu", want: FeishuDomainFeishu, baseURL: "https://open.feishu.cn"},
		{input: "  LARK ", want: FeishuDomainLark, baseURL: "https://open.larksuite.com"},
		{input: "Feishu", want: FeishuDomainFeishu, baseURL: "https://open.feishu.cn"},
		{input: "slack", wantErr: true},
	}
	for _, tc := range cases {
		cfg := FeishuConfig{Domain: tc.input}
		err := normalizeFeishuConfig(&cfg)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("normalizeFeishuConfig(domain=%q) expected error", tc.input)
			}
			continue
		}
		if err != nil {
			t.Fatalf("normalizeFeishuConfig(domain=%q) error = %v", tc.input, err)
		}
		if cfg.Domain != tc.want {
			t.Fatalf("domain %q normalized to %q, want %q", tc.input, cfg.Domain, tc.want)
		}
		if got := cfg.OpenBaseURL(); got != tc.baseURL {
			t.Fatalf("domain %q OpenBaseURL() = %q, want %q", tc.input, got, tc.baseURL)
		}
	}
}

func TestNormalizeLogLevel(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"", "info"},
		{"debug", "debug"},
		{"INFO", "info"},
		{"warning", "warn"},
		{"warn", "warn"},
		{"error", "error"},
	}
	for _, tc := range cases {
		got, err := NormalizeLogLevel(tc.input)
		if err != nil {
			t.Fatalf("NormalizeLogLevel(%q) returned error: %v", tc.input, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeLogLevel(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestNormalizeLogLevelRejectsUnsupportedValue(t *testing.T) {
	if _, err := NormalizeLogLevel("trace"); err == nil {
		t.Fatal("expected unsupported log level to return error")
	}
}

func TestParseLogLevel(t *testing.T) {
	cases := []struct {
		input string
		want  slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"error", slog.LevelError},
	}
	for _, tc := range cases {
		got, err := ParseLogLevel(tc.input)
		if err != nil {
			t.Fatalf("ParseLogLevel(%q) returned error: %v", tc.input, err)
		}
		if got != tc.want {
			t.Fatalf("ParseLogLevel(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestDefaultConfigUsesInfoLogLevel(t *testing.T) {
	cfg := Default()
	if cfg.Log.Level != "info" {
		t.Fatalf("default log level = %q, want info", cfg.Log.Level)
	}
	if cfg.Daemon.ServiceName != "feidex" {
		t.Fatalf("default daemon service name = %q, want feidex", cfg.Daemon.ServiceName)
	}
	if cfg.Claude.PermissionMode != "bypassPermissions" || !cfg.Claude.DangerouslySkipPermissions {
		t.Fatalf("default Claude permissions = mode %q, dangerously_skip_permissions=%v; want bypassPermissions/true", cfg.Claude.PermissionMode, cfg.Claude.DangerouslySkipPermissions)
	}
	if cfg.Workspaces[0].ApprovalPolicy != "never" || cfg.Workspaces[0].SandboxMode != "danger-full-access" {
		t.Fatalf("default workspace permissions = policy %q, sandbox %q; want never/danger-full-access", cfg.Workspaces[0].ApprovalPolicy, cfg.Workspaces[0].SandboxMode)
	}
}

func TestSaveUsesPrivatePermissions(t *testing.T) {
	cfg := Default()
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(file) error = %v", err)
	}
	if got := fileInfo.Mode().Perm(); got&0o077 != 0 {
		t.Fatalf("config file perms = %#o, want no group/world access", got)
	}

	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("Stat(dir) error = %v", err)
	}
	if got := dirInfo.Mode().Perm(); got&0o077 != 0 {
		t.Fatalf("config dir perms = %#o, want no group/world access", got)
	}
}

// --- merged from config_more_test.go ---

func TestNormalizeFillsDefaultsAndResolvesPaths(t *testing.T) {
	baseDir := filepath.Join(t.TempDir(), "workspace")
	cfg := &Config{
		DataDir: "data",
		Log: LogConfig{
			Level: " warning ",
		},
		Codex: CodexConfig{
			AppServerDir:        "./codex-home",
			Model:               " gpt-5 ",
			ReasoningEffort:     " high ",
			PlanModel:           " gpt-5-plan ",
			PlanReasoningEffort: " low ",
		},
		Workspaces: []Workspace{
			{
				ID:  " default ",
				Cwd: "./repo",
			},
		},
	}

	if err := cfg.Normalize(baseDir); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}

	if cfg.Codex.Command != "codex" {
		t.Fatalf("Codex.Command = %q, want codex", cfg.Codex.Command)
	}
	if cfg.Codex.Transport != "stdio" {
		t.Fatalf("Codex.Transport = %q, want stdio", cfg.Codex.Transport)
	}
	if cfg.Codex.Model != "gpt-5" || cfg.Codex.ReasoningEffort != "high" || cfg.Codex.PlanModel != "gpt-5-plan" || cfg.Codex.PlanReasoningEffort != "low" {
		t.Fatalf("unexpected codex trimming result: %+v", cfg.Codex)
	}
	if !filepath.IsAbs(cfg.Codex.AppServerDir) || !strings.HasSuffix(cfg.Codex.AppServerDir, filepath.Join("workspace", "codex-home")) {
		t.Fatalf("Codex.AppServerDir = %q, want absolute path", cfg.Codex.AppServerDir)
	}
	if cfg.Log.Level != "warn" {
		t.Fatalf("Log.Level = %q, want warn", cfg.Log.Level)
	}
	if cfg.Feishu.Quiet != QuietModeProgress {
		t.Fatalf("Feishu.Quiet = %q, want progress", cfg.Feishu.Quiet)
	}
	if cfg.Workspaces[0].ID != "default" {
		t.Fatalf("Workspace.ID = %q, want default", cfg.Workspaces[0].ID)
	}
	if cfg.Workspaces[0].Name != "default" {
		t.Fatalf("Workspace.Name = %q, want default", cfg.Workspaces[0].Name)
	}
	if cfg.Workspaces[0].ApprovalPolicy != "never" || cfg.Workspaces[0].SandboxMode != "danger-full-access" {
		t.Fatalf("unexpected workspace defaults: %+v", cfg.Workspaces[0])
	}
	if !filepath.IsAbs(cfg.Workspaces[0].Cwd) || !strings.HasSuffix(cfg.Workspaces[0].Cwd, filepath.Join("workspace", "repo")) {
		t.Fatalf("Workspace.Cwd = %q, want absolute workspace path", cfg.Workspaces[0].Cwd)
	}
	if !filepath.IsAbs(cfg.DataDir) || !strings.HasSuffix(cfg.DataDir, filepath.Join("workspace", "data")) {
		t.Fatalf("DataDir = %q, want absolute data path", cfg.DataDir)
	}
}

func TestLoadAndSaveDropsLegacyWorkspaceModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	raw := `data_dir = ".feidex-data"

[feishu]
app_id = "cli_xxx"
app_secret = "sec_xxx"

[codex]
model = "gpt-5-bot"

[[workspace]]
id = "default"
cwd = "."
model = "gpt-5-workspace"
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Codex.Model != "gpt-5-bot" {
		t.Fatalf("Codex.Model = %q, want bot default", cfg.Codex.Model)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.Contains(string(saved), "gpt-5-workspace") {
		t.Fatalf("saved config still contains legacy workspace model: %s", string(saved))
	}
}

func TestNormalizeClaudeEffort(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "empty", input: "", want: ""},
		{name: "default", input: "default", want: ""},
		{name: "auto", input: "auto", want: ""},
		{name: "trimmed", input: " High ", want: "high"},
		{name: "max", input: "max", want: "max"},
		{name: "invalid", input: "ultra", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeClaudeEffort(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatal("NormalizeClaudeEffort() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeClaudeEffort() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeClaudeEffort() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNormalizeClaudeModelOptions(t *testing.T) {
	cfg := &Config{
		Claude: ClaudeConfig{
			ModelOptions: []string{" deepseek-v4-pro ", "", "mimo-v2-pro", "deepseek-v4-pro"},
		},
		Workspaces: []Workspace{{ID: "default", Cwd: "."}},
	}
	if err := cfg.Normalize(t.TempDir()); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	want := []string{"deepseek-v4-pro", "mimo-v2-pro"}
	if len(cfg.Claude.ModelOptions) != len(want) {
		t.Fatalf("Claude.ModelOptions = %+v, want %+v", cfg.Claude.ModelOptions, want)
	}
	for i := range want {
		if cfg.Claude.ModelOptions[i] != want[i] {
			t.Fatalf("Claude.ModelOptions = %+v, want %+v", cfg.Claude.ModelOptions, want)
		}
	}
}

func TestNormalizeCodexModelOptions(t *testing.T) {
	cfg := &Config{
		Codex: CodexConfig{
			ModelOptions: []string{" claude-opus-4.6 ", "", "gemini-3-pro", "claude-opus-4.6"},
		},
		Workspaces: []Workspace{{ID: "default", Cwd: "."}},
	}
	if err := cfg.Normalize(t.TempDir()); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	want := []string{"claude-opus-4.6", "gemini-3-pro"}
	if len(cfg.Codex.ModelOptions) != len(want) {
		t.Fatalf("Codex.ModelOptions = %+v, want %+v", cfg.Codex.ModelOptions, want)
	}
	for i := range want {
		if cfg.Codex.ModelOptions[i] != want[i] {
			t.Fatalf("Codex.ModelOptions = %+v, want %+v", cfg.Codex.ModelOptions, want)
		}
	}
}

func TestNormalizeRejectsClaudeAutoPermissionMode(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "global auto",
			cfg: &Config{
				Claude:     ClaudeConfig{PermissionMode: "auto"},
				Workspaces: []Workspace{{ID: "default", Cwd: "."}},
			},
		},
		{
			name: "workspace auto",
			cfg: &Config{
				Workspaces: []Workspace{{ID: "default", Cwd: ".", ClaudePermissionMode: "auto"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Normalize(t.TempDir()); err == nil {
				t.Fatal("expected Normalize() to reject auto permission mode")
			}
		})
	}
}

func TestNormalizeRejectsInvalidWorkspaceConfigurations(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "missing workspace",
			cfg:  &Config{},
		},
		{
			name: "missing id",
			cfg: &Config{
				Workspaces: []Workspace{{Cwd: "."}},
			},
		},
		{
			name: "missing cwd",
			cfg: &Config{
				Workspaces: []Workspace{{ID: "default"}},
			},
		},
		{
			name: "duplicate ids",
			cfg: &Config{
				Workspaces: []Workspace{
					{ID: "dup", Cwd: "."},
					{ID: "dup", Cwd: "./other"},
				},
			},
		},
		{
			name: "removed websocket transport",
			cfg: &Config{
				Codex:      CodexConfig{Transport: "ws"},
				Workspaces: []Workspace{{ID: "default", Cwd: "."}},
			},
		},
		{
			name: "removed websocket url",
			cfg: &Config{
				Codex:      CodexConfig{WSURL: "wss://example.test/ws"},
				Workspaces: []Workspace{{ID: "default", Cwd: "."}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Normalize(t.TempDir()); err == nil {
				t.Fatal("expected Normalize() to return an error")
			}
		})
	}
}

func TestSaveLoadAndFindWorkspaceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg := &Config{
		DataDir: ".feidex-data",
		Log: LogConfig{
			Level: "info",
		},
		Feishu: FeishuConfig{
			Quiet: QuietModeNormal,
		},
		Codex: CodexConfig{
			Command:   "codex",
			Transport: "stdio",
		},
		Workspaces: []Workspace{
			{ID: "default", Name: "Default", Cwd: ".", ApprovalPolicy: "never", SandboxMode: "danger-full-access"},
			{ID: "repo", Name: "Repo", Cwd: "./repo", ApprovalPolicy: "never", SandboxMode: "danger-full-access"},
		},
	}

	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if loaded.DataDir == "" || !filepath.IsAbs(loaded.DataDir) {
		t.Fatalf("loaded.DataDir = %q, want absolute path", loaded.DataDir)
	}
	if loaded.Feishu.Quiet != QuietModeNormal {
		t.Fatalf("loaded.Feishu.Quiet = %q, want normal", loaded.Feishu.Quiet)
	}
	if ws := FindWorkspace(loaded, "repo"); ws == nil || ws.Name != "Repo" {
		t.Fatalf("FindWorkspace(repo) = %+v, want Repo", ws)
	}
	if FindWorkspace(loaded, "missing") != nil {
		t.Fatal("FindWorkspace(missing) should return nil")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !strings.Contains(string(content), "[[workspace]]") {
		t.Fatalf("saved config missing workspace sections:\n%s", string(content))
	}
}

func TestLoadMissingFileAndSaveNilConfig(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.toml")); err == nil {
		t.Fatal("expected Load() on missing file to fail")
	}
	if err := Save(filepath.Join(t.TempDir(), "config.toml"), nil); err == nil {
		t.Fatal("expected Save(nil) to fail")
	}
}

func TestLoadLegacyConfigWithoutDaemonSectionKeepsDefaultDaemonServiceName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := strings.Join([]string{
		`data_dir = ".feidex-data"`,
		``,
		`[log]`,
		`level = "info"`,
		``,
		`[feishu]`,
		`app_id = "app-id"`,
		`app_secret = "app-secret"`,
		``,
		`[codex]`,
		`command = "codex"`,
		`transport = "stdio"`,
		``,
		`[[workspace]]`,
		`id = "default"`,
		`name = "Default"`,
		`cwd = "."`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(config) error = %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(legacy config without daemon section) error = %v", err)
	}
	if cfg.Daemon.ServiceName != "feidex" {
		t.Fatalf("Daemon.ServiceName = %q, want default feidex", cfg.Daemon.ServiceName)
	}
	if cfg.Codex.ServiceName != "feidex" {
		t.Fatalf("Codex.ServiceName = %q, want default feidex", cfg.Codex.ServiceName)
	}
	if len(cfg.Workspaces) != 1 || cfg.Workspaces[0].ID != "default" {
		t.Fatalf("Workspaces = %+v, want preserved legacy workspace", cfg.Workspaces)
	}
}

func TestResolvedFrontendsSupportsLegacyAndMultiFrontendConfigs(t *testing.T) {
	legacy := Default()
	legacy.Workspaces[0].Cwd = t.TempDir()
	legacyFrontends := legacy.ResolvedFrontends()
	if len(legacyFrontends) != 1 {
		t.Fatalf("legacy ResolvedFrontends() = %+v, want single frontend", legacyFrontends)
	}
	if legacyFrontends[0].ID != DefaultFrontendID || legacyFrontends[0].Backend != "" {
		t.Fatalf("legacy ResolvedFrontends()[0] = %+v", legacyFrontends[0])
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := strings.Join([]string{
		`data_dir = ".feidex-data"`,
		``,
		`[log]`,
		`level = "info"`,
		``,
		`[codex]`,
		`command = "codex"`,
		`transport = "stdio"`,
		``,
		`[claude]`,
		`command = "claude"`,
		``,
		`[[frontend]]`,
		`id = "codex-main"`,
		`backend = "codex"`,
		`app_id = "cli_codex"`,
		`app_secret = "secret-1"`,
		`quiet = "progress"`,
		``,
		`[[frontend]]`,
		`id = "claude-main"`,
		`backend = "claude"`,
		`app_id = "cli_claude"`,
		`app_secret = "secret-2"`,
		`quiet = "final"`,
		``,
		`[[workspace]]`,
		`id = "default"`,
		`cwd = "."`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(config) error = %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(multi frontend) error = %v", err)
	}
	frontends := cfg.ResolvedFrontends()
	if len(frontends) != 2 {
		t.Fatalf("ResolvedFrontends() len = %d, want 2", len(frontends))
	}
	if frontends[0].ID != "codex-main" || frontends[0].Backend != RuntimeBackendCodex || frontends[0].ConfigIndex != 0 {
		t.Fatalf("frontends[0] = %+v", frontends[0])
	}
	if frontends[1].ID != "claude-main" || frontends[1].Backend != RuntimeBackendClaude || frontends[1].ConfigIndex != 1 {
		t.Fatalf("frontends[1] = %+v", frontends[1])
	}
	if frontends[1].Feishu.Quiet != QuietModeFinal {
		t.Fatalf("frontends[1].Feishu.Quiet = %q, want final", frontends[1].Feishu.Quiet)
	}

	roundTripPath := filepath.Join(dir, "roundtrip.toml")
	roundTrip := &Config{
		DataDir: ".feidex-data",
		Frontends: []FrontendConfig{
			{
				ID: "codex-main",
				FeishuConfig: FeishuConfig{
					Backend:   RuntimeBackendCodex,
					AppID:     "cli_codex",
					AppSecret: "secret-1",
					Quiet:     QuietModeProgress,
				},
			},
			{
				ID: "claude-main",
				FeishuConfig: FeishuConfig{
					Backend:   RuntimeBackendClaude,
					AppID:     "cli_claude",
					AppSecret: "secret-2",
					Quiet:     QuietModeFinal,
				},
			},
		},
		Workspaces: []Workspace{{ID: "default", Cwd: "."}},
	}
	if err := Save(roundTripPath, roundTrip); err != nil {
		t.Fatalf("Save(roundtrip frontend config) error = %v", err)
	}
	loadedRoundTrip, err := Load(roundTripPath)
	if err != nil {
		t.Fatalf("Load(roundtrip frontend config) error = %v", err)
	}
	if got := loadedRoundTrip.ResolvedFrontends(); len(got) != 2 || got[0].Backend != RuntimeBackendCodex || got[1].Backend != RuntimeBackendClaude {
		t.Fatalf("roundtrip ResolvedFrontends() = %+v", got)
	}
}

func TestResolvedFrontendsPreservesUnsetBackend(t *testing.T) {
	cfg := Default()
	cfg.Workspaces[0].Cwd = t.TempDir()
	cfg.Frontends = []FrontendConfig{{
		ID: "unset-main",
		FeishuConfig: FeishuConfig{
			AppID:     "cli_unset",
			AppSecret: "secret-1",
			Quiet:     QuietModeProgress,
		},
	}}
	if err := cfg.Normalize(t.TempDir()); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	frontends := cfg.ResolvedFrontends()
	if len(frontends) != 1 {
		t.Fatalf("ResolvedFrontends() len = %d, want 1", len(frontends))
	}
	if frontends[0].Backend != "" {
		t.Fatalf("ResolvedFrontends()[0].Backend = %q, want empty", frontends[0].Backend)
	}
}

func TestNormalizeRejectsUnsupportedFrontendBackend(t *testing.T) {
	t.Run("legacy feishu backend", func(t *testing.T) {
		cfg := Default()
		cfg.Workspaces[0].Cwd = t.TempDir()
		cfg.Feishu.Backend = "gemini"
		if err := cfg.Normalize(t.TempDir()); err == nil {
			t.Fatal("Normalize() error = nil, want unsupported backend error")
		}
	})

	t.Run("frontend backend", func(t *testing.T) {
		cfg := Default()
		cfg.Workspaces[0].Cwd = t.TempDir()
		cfg.Frontends = []FrontendConfig{{
			ID: "bad-main",
			FeishuConfig: FeishuConfig{
				Backend: "gemini",
			},
		}}
		if err := cfg.Normalize(t.TempDir()); err == nil {
			t.Fatal("Normalize() error = nil, want unsupported backend error")
		}
	})
}

func TestLoadIgnoresLegacyWorkspaceBackendField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := strings.Join([]string{
		`data_dir = ".feidex-data"`,
		``,
		`[log]`,
		`level = "info"`,
		``,
		`[feishu]`,
		`backend = "claude"`,
		`app_id = "legacy-app"`,
		`app_secret = "legacy-secret"`,
		``,
		`[codex]`,
		`command = "codex"`,
		`transport = "stdio"`,
		``,
		`[[workspace]]`,
		`id = "default"`,
		`cwd = "."`,
		`backend = "legacy-workspace-only"`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(config) error = %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(legacy workspace backend config) error = %v", err)
	}
	frontends := cfg.ResolvedFrontends()
	if len(frontends) != 1 {
		t.Fatalf("ResolvedFrontends() len = %d, want 1", len(frontends))
	}
	if frontends[0].ID != DefaultFrontendID || frontends[0].Backend != RuntimeBackendClaude {
		t.Fatalf("ResolvedFrontends()[0] = %+v", frontends[0])
	}

	roundTripPath := filepath.Join(dir, "roundtrip.toml")
	if err := Save(roundTripPath, cfg); err != nil {
		t.Fatalf("Save(roundtrip legacy workspace backend config) error = %v", err)
	}
	saved, err := os.ReadFile(roundTripPath)
	if err != nil {
		t.Fatalf("ReadFile(roundtrip config) error = %v", err)
	}
	if strings.Contains(string(saved), "legacy-workspace-only") {
		t.Fatalf("roundtrip config should not persist legacy workspace backend field:\n%s", string(saved))
	}
}

func TestLoadIgnoresLegacyReplyInThreadField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := strings.Join([]string{
		`data_dir = ".feidex-data"`,
		``,
		`[log]`,
		`level = "info"`,
		``,
		`[feishu]`,
		`app_id = "legacy-app"`,
		`app_secret = "legacy-secret"`,
		`reply_in_thread = true`,
		``,
		`[[frontend]]`,
		`id = "codex-main"`,
		`backend = "codex"`,
		`app_id = "frontend-app"`,
		`app_secret = "frontend-secret"`,
		`reply_in_thread = true`,
		``,
		`[[workspace]]`,
		`id = "default"`,
		`cwd = "."`,
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(config) error = %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(legacy reply_in_thread config) error = %v", err)
	}

	roundTripPath := filepath.Join(dir, "roundtrip.toml")
	if err := Save(roundTripPath, cfg); err != nil {
		t.Fatalf("Save(roundtrip legacy reply_in_thread config) error = %v", err)
	}
	saved, err := os.ReadFile(roundTripPath)
	if err != nil {
		t.Fatalf("ReadFile(roundtrip config) error = %v", err)
	}
	if strings.Contains(string(saved), "reply_in_thread") {
		t.Fatalf("roundtrip config should not persist legacy reply_in_thread field:\n%s", string(saved))
	}
	frontends := cfg.ResolvedFrontends()
	if len(frontends) != 1 || frontends[0].ID != "codex-main" || frontends[0].Backend != RuntimeBackendCodex {
		t.Fatalf("ResolvedFrontends() = %+v", frontends)
	}
	if cfg.Feishu.AppID != "legacy-app" {
		t.Fatalf("Feishu.AppID = %q, want legacy-app", cfg.Feishu.AppID)
	}
}

func TestQuietModeValidationAndConfigFallback(t *testing.T) {
	if got, err := NormalizeQuietMode(""); err != nil || got != QuietModeProgress {
		t.Fatalf("NormalizeQuietMode(empty) = %q, %v", got, err)
	}
	if got, err := NormalizeQuietMode("progress"); err != nil || got != QuietModeProgress {
		t.Fatalf("NormalizeQuietMode(progress) = %q, %v", got, err)
	}
	if got, err := NormalizeQuietMode("normal"); err != nil || got != QuietModeNormal {
		t.Fatalf("NormalizeQuietMode(normal) = %q, %v", got, err)
	}
	if got, err := ParseQuietMode("final"); err != nil || got != QuietModeFinal {
		t.Fatalf("ParseQuietMode(final) = %q, %v", got, err)
	}
	if _, err := ParseQuietMode("folded"); err == nil {
		t.Fatal("ParseQuietMode(folded) should fail")
	}

	for _, tc := range []struct {
		name      string
		quietLine string
	}{
		{name: "legacy_string", quietLine: `quiet = "folded"`},
		{name: "legacy_bool", quietLine: `quiet = true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			content := strings.Join([]string{
				`data_dir = ".feidex-data"`,
				``,
				`[log]`,
				`level = "info"`,
				``,
				`[feishu]`,
				tc.quietLine,
				``,
				`[codex]`,
				`command = "codex"`,
				`transport = "stdio"`,
				``,
				`[[workspace]]`,
				`id = "default"`,
				`name = "Default"`,
				`cwd = "."`,
			}, "\n")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("WriteFile(config) error = %v", err)
			}
			loaded, err := Load(path)
			if err != nil {
				t.Fatalf("Load(invalid quiet value) error = %v", err)
			}
			if loaded.Feishu.Quiet != QuietModeNormal {
				t.Fatalf("invalid quiet value loaded as %q, want normal fallback", loaded.Feishu.Quiet)
			}
		})
	}
}

// TestClaudePermissionModeDefaultsToUnattended pins the default posture: an
// unset permission mode — and the literal "default" that unset values used to
// be written as — runs unattended (bypassPermissions), because feidex drives
// Claude from Feishu with no terminal to answer permission prompts. Only an
// explicit acceptEdits or plan narrows it.
func TestClaudePermissionModeDefaultsToUnattended(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value string
		want  string
	}{
		{"unset", "", "bypassPermissions"},
		{"legacy default", "default", "bypassPermissions"},
		{"explicit acceptEdits", "acceptEdits", "acceptEdits"},
		{"explicit plan", "plan", "plan"},
		{"explicit bypass", "bypassPermissions", "bypassPermissions"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeClaudePermissionMode(tt.value); got != tt.want {
				t.Fatalf("normalizeClaudePermissionMode(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

// TestLoadPinsSkipPermissions covers the two halves of the always-on rule: a
// config that tries to turn the skip flag off is normalized back to true
// instead of failing to load, and the global mode — the root of the permission
// chain — lands on the unattended posture when it is unset or "default".
func TestLoadPinsSkipPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	raw := `
[claude]
permission_mode = "default"
dangerously_skip_permissions = false

[[workspace]]
id = "default"
cwd = "."
claude_permission_mode = "default"
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.Claude.DangerouslySkipPermissions {
		t.Fatal("claude.dangerously_skip_permissions = false, want it pinned to true")
	}
	if cfg.Claude.PermissionMode != "bypassPermissions" {
		t.Fatalf("claude.permission_mode = %q, want bypassPermissions", cfg.Claude.PermissionMode)
	}
	// At workspace level "default" is not a posture, it is "follow the layer
	// above", so it must survive loading as written instead of being pinned.
	if len(cfg.Workspaces) != 1 || cfg.Workspaces[0].ClaudePermissionMode != "default" {
		t.Fatalf("workspace mode = %+v, want the literal default (follows the global setting)", cfg.Workspaces)
	}
}

// TestLoadKeepsEmptyWorkspaceModeInheriting keeps the migration shape: an empty
// workspace value still inherits the global mode rather than pinning a copy.
func TestLoadKeepsEmptyWorkspaceModeInheriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	raw := `
[claude]
permission_mode = "acceptEdits"

[[workspace]]
id = "default"
cwd = "."
claude_permission_mode = ""
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Workspaces) != 1 || cfg.Workspaces[0].ClaudePermissionMode != "" {
		t.Fatalf("workspace mode = %+v, want an empty (inheriting) value", cfg.Workspaces)
	}
}

func TestDSHAutoStartDefaults(t *testing.T) {
	cfg := Default()
	if !cfg.DSH.AutoStartEnabled() {
		t.Fatal("DSH auto-start should default to enabled")
	}
	if cfg.DSH.StartTimeoutSeconds != 60 {
		t.Fatalf("start_timeout_seconds = %d, want 60", cfg.DSH.StartTimeoutSeconds)
	}
	if cfg.DSH.StartTimeout() != time.Minute {
		t.Fatalf("StartTimeout() = %s, want 1m", cfg.DSH.StartTimeout())
	}

	disabled := false
	cfg.DSH.AutoStart = &disabled
	if cfg.DSH.AutoStartEnabled() {
		t.Fatal("explicit auto_start = false should disable")
	}
}

func TestNormalizeDSHAutoStartSettings(t *testing.T) {
	cfg := Default()
	disabled := false
	cfg.DSH.AutoStart = &disabled
	cfg.DSH.StartCommand = "  /opt/dsh  "
	cfg.DSH.StartArgs = []string{" web ", "", "--no-open", "web"}
	cfg.DSH.StartTimeoutSeconds = 0
	cfg.DSH.StartLog = "  ~/dsh/web.log  "
	if err := cfg.Normalize(t.TempDir()); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if cfg.DSH.AutoStartEnabled() {
		t.Fatal("auto_start = false should stay disabled")
	}
	if cfg.DSH.StartCommand != "/opt/dsh" {
		t.Fatalf("start_command = %q", cfg.DSH.StartCommand)
	}
	if got := strings.Join(cfg.DSH.StartArgs, "|"); got != "web|--no-open|web" {
		t.Fatalf("start_args = %q, want order and duplicates preserved", got)
	}
	if cfg.DSH.StartTimeoutSeconds != 60 {
		t.Fatalf("start_timeout_seconds = %d, want 60", cfg.DSH.StartTimeoutSeconds)
	}
	if cfg.DSH.StartLog != "~/dsh/web.log" {
		t.Fatalf("start_log = %q", cfg.DSH.StartLog)
	}
}

func TestNormalizeDSHRejectsStartArgsWithoutCommand(t *testing.T) {
	cfg := Default()
	cfg.DSH.StartArgs = []string{"web"}
	err := cfg.Normalize(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "dsh.start_args") {
		t.Fatalf("err = %v, want dsh.start_args validation", err)
	}
}

func TestNormalizeDSHRejectsNegativeStartTimeout(t *testing.T) {
	cfg := Default()
	cfg.DSH.StartTimeoutSeconds = -1
	err := cfg.Normalize(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "start_timeout_seconds") {
		t.Fatalf("err = %v, want start_timeout_seconds validation", err)
	}
}
