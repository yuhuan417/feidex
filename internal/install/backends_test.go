package install

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"feidex/internal/config"
)

func withTempPath(t *testing.T, names ...string) string {
	t.Helper()
	binDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(bin) error = %v", err)
	}
	for _, name := range names {
		path := filepath.Join(binDir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("WriteFile(%s) error = %v", name, err)
		}
	}
	originalPath := os.Getenv("PATH")
	if err := os.Setenv("PATH", binDir); err != nil {
		t.Fatalf("Setenv(PATH) error = %v", err)
	}
	t.Cleanup(func() { _ = os.Setenv("PATH", originalPath) })
	return binDir
}

func TestDSHSpecUsesNpxFallbackWhenDSHIsMissing(t *testing.T) {
	withTempPath(t, "npx")
	withStubbedRunner(t, func(_ context.Context, name string, args ...string) (string, string, error) {
		if name == "npx" && len(args) == 3 && args[0] == "-y" && args[1] == "@deepseek-ai/dsh@latest" && args[2] == "--version" {
			return "0.4.0", "", nil
		}
		return "", "", errors.New("unexpected command")
	})

	manager := New(DSH(config.DSHConfig{}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !probe.Supported || probe.Command != "npx" {
		t.Fatalf("Probe() = %+v, want supported npx fallback", probe)
	}
	if probe.CurrentVersion != "" {
		t.Fatalf("Probe().CurrentVersion = %q, want unknown for npx fallback", probe.CurrentVersion)
	}
	if probe.UpdateCommand != "npx -y @deepseek-ai/dsh@latest" {
		t.Fatalf("Probe().UpdateCommand = %q", probe.UpdateCommand)
	}
	if err := manager.InstallVersion(context.Background(), "latest"); err != nil {
		t.Fatalf("InstallVersion() error = %v", err)
	}
}

func TestDSHSpecUpdatesInstalledCLIThroughNpm(t *testing.T) {
	withTempPath(t, "dsh", "npm")
	var calls [][]string
	withStubbedRunner(t, func(_ context.Context, name string, args ...string) (string, string, error) {
		calls = append(calls, append([]string{filepath.Base(name)}, args...))
		switch {
		case strings.HasSuffix(name, string(filepath.Separator)+"dsh") && len(args) == 1 && args[0] == "--version":
			return "0.3.0", "", nil
		case name == "npm" && len(args) == 3 && args[0] == "install" && args[1] == "-g" && args[2] == "@deepseek-ai/dsh@latest":
			return "installed", "", nil
		default:
			return "", "", errors.New("unexpected command")
		}
	})

	manager := New(DSH(config.DSHConfig{}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !probe.Supported || probe.Command != "dsh" || probe.CurrentVersion != "0.3.0" {
		t.Fatalf("Probe() = %+v", probe)
	}
	if probe.UpdateCommand != "npm install -g @deepseek-ai/dsh@latest" {
		t.Fatalf("Probe().UpdateCommand = %q", probe.UpdateCommand)
	}
	if err := manager.InstallVersion(context.Background(), "latest"); err != nil {
		t.Fatalf("InstallVersion() error = %v", err)
	}
	if len(calls) < 2 {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestDSHSpecRejectsPinnedStartArgs(t *testing.T) {
	withTempPath(t, "npx")
	manager := New(DSH(config.DSHConfig{StartCommand: "npx", StartArgs: []string{"-y", "@deepseek-ai/dsh@0.3.0", "web"}}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if probe.Supported {
		t.Fatalf("Probe() = %+v, want unsupported for pinned npx version", probe)
	}
	if !strings.Contains(probe.Reason, "固定了版本") {
		t.Fatalf("Probe().Reason = %q", probe.Reason)
	}
}

func TestAGYSpecUsesNativeUpdateAndGitHubLatestVersion(t *testing.T) {
	withTempPath(t, "agy")
	var updateCalled bool
	withStubbedRunner(t, func(_ context.Context, name string, args ...string) (string, string, error) {
		switch {
		case name == "agy" && len(args) == 1 && args[0] == "--version":
			return "1.5.32", "", nil
		case name == "agy" && len(args) == 1 && args[0] == "update":
			updateCalled = true
			return "", "", nil
		default:
			return "", "", errors.New("unexpected command")
		}
	})
	originalLatest := agyLatestVersionLookup
	agyLatestVersionLookup = func(context.Context) (string, error) { return "1.5.33", nil }
	t.Cleanup(func() { agyLatestVersionLookup = originalLatest })

	manager := New(AGY(), "agy")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !probe.Supported || probe.CurrentVersion != "1.5.32" || probe.UpdateCommand != "update" {
		t.Fatalf("Probe() = %+v", probe)
	}
	latest, err := manager.LatestVersion(context.Background())
	if err != nil {
		t.Fatalf("LatestVersion() error = %v", err)
	}
	if latest != "1.5.33" {
		t.Fatalf("LatestVersion() = %q", latest)
	}
	if err := manager.InstallVersion(context.Background(), "latest"); err != nil {
		t.Fatalf("InstallVersion() error = %v", err)
	}
	if !updateCalled {
		t.Fatal("expected agy update to run")
	}
}

func TestDSHSpecRejectsBareNpxPackageWithoutLatest(t *testing.T) {
	withTempPath(t, "npx")
	manager := New(DSH(config.DSHConfig{
		StartCommand: "npx",
		StartArgs:    []string{"-y", "@deepseek-ai/dsh", "web", "--no-open"},
	}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if probe.Supported {
		t.Fatalf("Probe() = %+v, want unsupported for bare @deepseek-ai/dsh without @latest", probe)
	}
	if !strings.Contains(probe.Reason, "@deepseek-ai/dsh@latest") {
		t.Fatalf("Probe().Reason = %q", probe.Reason)
	}
}

func TestDSHSpecSupportsWindowsExecutableExtensions(t *testing.T) {
	withTempPath(t, "dsh.cmd", "npm")
	withStubbedRunner(t, func(_ context.Context, name string, args ...string) (string, string, error) {
		if strings.HasSuffix(name, "dsh.cmd") && len(args) == 1 && args[0] == "--version" {
			return "0.3.0", "", nil
		}
		return "", "", errors.New("unexpected command")
	})
	manager := New(DSH(config.DSHConfig{StartCommand: "dsh.cmd"}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !probe.Supported || probe.Command != "dsh" || probe.CurrentVersion != "0.3.0" {
		t.Fatalf("Probe() = %+v, want supported dsh.cmd", probe)
	}
}

func TestDSHSpecUsesExplicitStartCommandPath(t *testing.T) {
	customDir := filepath.Join(t.TempDir(), "custom-node")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatalf("MkdirAll error = %v", err)
	}
	customNpx := filepath.Join(customDir, "npx")
	if err := os.WriteFile(customNpx, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("WriteFile error = %v", err)
	}
	// Empty PATH so PATH lookup of "npx" fails, verifying explicit commandPath is used.
	withTempPath(t)
	var ranName string
	withStubbedRunner(t, func(_ context.Context, name string, args ...string) (string, string, error) {
		ranName = name
		return "0.3.0", "", nil
	})
	manager := New(DSH(config.DSHConfig{
		StartCommand: customNpx,
		StartArgs:    []string{"-y", "@deepseek-ai/dsh@latest", "web"},
	}), "")
	probe, err := manager.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe() error = %v", err)
	}
	if !probe.Supported || probe.CommandPath != customNpx {
		t.Fatalf("Probe() = %+v, want supported with custom path %q", probe, customNpx)
	}
	if err := manager.InstallVersion(context.Background(), "latest"); err != nil {
		t.Fatalf("InstallVersion() error = %v", err)
	}
	if ranName != customNpx {
		t.Fatalf("InstallVersion ran %q, want %q", ranName, customNpx)
	}
}

func TestFetchGitHubLatestReleaseVersionSendsAuthToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v1.5.33"}`))
	}))
	defer srv.Close()

	t.Setenv("GITHUB_TOKEN", "test-secret-token")
	version, err := fetchGitHubLatestReleaseVersion(context.Background(), srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("fetchGitHubLatestReleaseVersion() error = %v", err)
	}
	if version != "1.5.33" {
		t.Fatalf("version = %q, want 1.5.33", version)
	}
	if gotAuth != "Bearer test-secret-token" {
		t.Fatalf("Authorization header = %q, want Bearer token", gotAuth)
	}
}
