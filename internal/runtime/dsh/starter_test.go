package dshruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"feidex/internal/config"
	domainbackend "feidex/internal/domain/backend"
)

func autoStartFlag(enabled bool) *bool { return &enabled }

func TestBackendStarterLaunchesCommandAndWaitsForSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "bridge.sock")
	logPath := filepath.Join(t.TempDir(), "start.log")
	starter := &backendStarter{socketPath: socket}

	var (
		mu      sync.Mutex
		gotSpec startSpec
		listen  net.Listener
	)
	started := make(chan struct{})
	spawns := atomic.Int64{}
	starter.spawn = func(spec startSpec) (int, <-chan error, error) {
		spawns.Add(1)
		mu.Lock()
		gotSpec = spec
		mu.Unlock()
		go func() {
			defer close(started)
			time.Sleep(50 * time.Millisecond)
			ln, err := net.Listen("unix", spec.SocketPath)
			if err != nil {
				return
			}
			mu.Lock()
			listen = ln
			mu.Unlock()
		}()
		return 4242, make(chan error), nil
	}
	t.Cleanup(func() {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		defer mu.Unlock()
		if listen != nil {
			_ = listen.Close()
		}
	})

	cfg := config.DSHConfig{
		AutoStart:    autoStartFlag(true),
		StartCommand: "/fake/dsh",
		StartArgs:    []string{"web", "--no-open"},
		StartLog:     logPath,
	}
	if err := starter.ensureStarted(context.Background(), cfg); err != nil {
		t.Fatalf("ensureStarted: %v", err)
	}

	mu.Lock()
	spec := gotSpec
	mu.Unlock()
	if spec.Command != "/fake/dsh" {
		t.Fatalf("command = %q", spec.Command)
	}
	if strings.Join(spec.Args, " ") != "web --no-open" {
		t.Fatalf("args = %v", spec.Args)
	}
	if spec.SocketPath != socket || spec.LogPath != logPath {
		t.Fatalf("spec = %+v", spec)
	}

	status := starter.status(cfg)
	if !status.Enabled || status.PID != 4242 || status.LastError != "" {
		t.Fatalf("status = %+v", status)
	}
	if !strings.Contains(status.Command, "/fake/dsh web --no-open") {
		t.Fatalf("status command = %q", status.Command)
	}

	// The socket is already up, so a second call must not spawn again.
	if err := starter.ensureStarted(context.Background(), cfg); err != nil {
		t.Fatalf("second ensureStarted: %v", err)
	}
	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d, want 1", spawns.Load())
	}
}

func TestBackendStarterDisabledDoesNotSpawn(t *testing.T) {
	starter := &backendStarter{socketPath: filepath.Join(t.TempDir(), "bridge.sock")}
	starter.spawn = func(startSpec) (int, <-chan error, error) {
		t.Fatal("must not spawn when auto-start is disabled")
		return 0, nil, nil
	}
	err := starter.ensureStarted(context.Background(), config.DSHConfig{AutoStart: autoStartFlag(false)})
	if !errors.Is(err, ErrAutoStartDisabled) {
		t.Fatalf("err = %v, want ErrAutoStartDisabled", err)
	}
}

func TestBackendStarterReportsExitLogAndCoolsDown(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "bridge.sock")
	logPath := filepath.Join(t.TempDir(), "start.log")
	if err := os.WriteFile(logPath, []byte("Error: listen EADDRINUSE: address already in use 127.0.0.1:3080\n"), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}
	exited := make(chan error, 1)
	exited <- errors.New("exit status 1")
	close(exited)
	spawns := atomic.Int64{}
	starter := &backendStarter{socketPath: socket}
	starter.spawn = func(startSpec) (int, <-chan error, error) {
		spawns.Add(1)
		return 99, exited, nil
	}
	cfg := config.DSHConfig{
		AutoStart:    autoStartFlag(true),
		StartCommand: "dsh",
		StartLog:     logPath,
	}

	err := starter.ensureStarted(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected start failure")
	}
	for _, want := range []string{"已退出", "EADDRINUSE", logPath} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
	if !strings.Contains(starter.status(cfg).LastError, "EADDRINUSE") {
		t.Fatalf("status.LastError = %q", starter.status(cfg).LastError)
	}

	// Within the cooldown the cached failure is returned without another spawn.
	secondErr := starter.ensureStarted(context.Background(), cfg)
	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d, want 1 during cooldown", spawns.Load())
	}
	if secondErr.Error() != err.Error() {
		t.Fatalf("second err = %v, want cached %v", secondErr, err)
	}

	// After the cooldown a new attempt is allowed.
	starter.mu.Lock()
	starter.lastAttempt = starter.lastAttempt.Add(-2 * startRetryCooldown)
	starter.mu.Unlock()
	_ = starter.ensureStarted(context.Background(), cfg)
	if spawns.Load() != 2 {
		t.Fatalf("spawns = %d, want 2 after cooldown", spawns.Load())
	}
}

func TestBackendStarterResolvesCommands(t *testing.T) {
	starter := &backendStarter{socketPath: filepath.Join(t.TempDir(), "bridge.sock")}
	starter.lookPath = func(name string) (string, error) {
		if name == "dsh" {
			return "/usr/local/bin/dsh", nil
		}
		return "", errors.New("not found")
	}
	spec, err := starter.resolve(config.DSHConfig{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if spec.Command != "/usr/local/bin/dsh" || strings.Join(spec.Args, " ") != "web --no-open" {
		t.Fatalf("dsh spec = %+v", spec)
	}

	starter.lookPath = func(name string) (string, error) {
		if name == "npx" {
			return "/usr/local/bin/npx", nil
		}
		return "", errors.New("not found")
	}
	spec, err = starter.resolve(config.DSHConfig{})
	if err != nil {
		t.Fatalf("resolve npx: %v", err)
	}
	if spec.Command != "/usr/local/bin/npx" || !strings.Contains(strings.Join(spec.Args, " "), "@deepseek-ai/dsh@latest web --no-open") {
		t.Fatalf("npx spec = %+v", spec)
	}

	starter.lookPath = func(string) (string, error) { return "", errors.New("not found") }
	if _, err := starter.resolve(config.DSHConfig{}); err == nil {
		t.Fatal("expected missing command error")
	}
}

// serveBridgeForTest listens on socketPath after delay and answers the bridge
// handshake. The returned function waits for the listener and closes it.
func serveBridgeForTest(t *testing.T, socketPath string, delay time.Duration) func() {
	t.Helper()
	ready := make(chan struct{})
	var (
		ln    net.Listener
		lnErr error
	)
	go func() {
		defer close(ready)
		if delay > 0 {
			time.Sleep(delay)
		}
		ln, lnErr = net.Listen("unix", socketPath)
		if lnErr != nil {
			return
		}
		go acceptBridgeConnections(ln)
	}()
	return func() {
		<-ready
		if lnErr != nil {
			t.Errorf("listen %s: %v", socketPath, lnErr)
			return
		}
		if ln != nil {
			_ = ln.Close()
		}
	}
}

func acceptBridgeConnections(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			scanner := bufio.NewScanner(conn)
			for scanner.Scan() {
				var req struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
					continue
				}
				result := any(map[string]any{"ok": true})
				if req.Method == "bridge/initialize" {
					result = map[string]any{
						"protocolVersion": 1,
						"bridgeVersion":   "test-bridge",
						"pid":             4321,
						"capabilities":    map[string]bool{"steer": true},
					}
				}
				payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
				_, _ = conn.Write(append(payload, '\n'))
			}
		}(conn)
	}
}

func TestServiceAutoStartsBridgeOnConnectionFailure(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "bridge.sock")
	logPath := filepath.Join(t.TempDir(), "dsh-start.log")
	starter := starterFor(socket)
	spawns := atomic.Int64{}
	var spawnedSpec startSpec
	starter.spawn = func(spec startSpec) (int, <-chan error, error) {
		spawns.Add(1)
		spawnedSpec = spec
		t.Cleanup(serveBridgeForTest(t, spec.SocketPath, 50*time.Millisecond))
		return 777, make(chan error), nil
	}

	svc := NewService(Deps{Cfg: config.DSHConfig{
		SocketPath:   socket,
		AutoStart:    autoStartFlag(true),
		StartCommand: "fake-dsh",
		StartArgs:    []string{"web", "--no-open"},
		StartLog:     logPath,
	}})
	defer func() { _ = svc.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status, err := svc.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe after auto-start: %v", err)
	}
	if !status.Connected || status.BridgeVersion != "test-bridge" || status.PID != 4321 {
		t.Fatalf("status = %+v", status)
	}
	if !status.AutoStart.Enabled || status.AutoStart.PID != 777 {
		t.Fatalf("auto-start status = %+v", status.AutoStart)
	}
	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d, want 1", spawns.Load())
	}
	if spawnedSpec.Command != "fake-dsh" || spawnedSpec.SocketPath != socket || spawnedSpec.LogPath != logPath {
		t.Fatalf("spawned spec = %+v", spawnedSpec)
	}

	if _, err := svc.Probe(ctx); err != nil {
		t.Fatalf("second Probe: %v", err)
	}
	if spawns.Load() != 1 {
		t.Fatalf("spawns = %d after connected probe, want 1", spawns.Load())
	}
}

func TestServiceConnectionFailureMarksBackendUnavailable(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing.sock")
	svc := NewService(Deps{Cfg: config.DSHConfig{
		SocketPath: socket,
		AutoStart:  autoStartFlag(false),
	}})
	defer func() { _ = svc.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := svc.Probe(ctx)
	if err == nil {
		t.Fatal("expected connection failure")
	}
	if !errors.Is(err, domainbackend.ErrBackendUnavailable) {
		t.Fatalf("err = %v, want ErrBackendUnavailable", err)
	}
	if !strings.Contains(err.Error(), "自动启动已禁用") {
		t.Fatalf("err = %v, want disabled hint", err)
	}
	if status.Connected || !strings.Contains(status.LastError, "connect") {
		t.Fatalf("status = %+v", status)
	}
}

// TestSpawnDetachedProcessStartsRealProcess exercises the production exec path:
// the test binary re-executes itself as a helper that listens on the bridge
// socket, and the launcher must observe it without tying its lifetime to the test.
func TestSpawnDetachedProcessStartsRealProcess(t *testing.T) {
	const helperEnv = "FEIDEX_DSH_AUTOSTART_HELPER"
	if os.Getenv(helperEnv) == "1" {
		socket := os.Getenv("FEIDEX_DSH_AUTOSTART_SOCKET")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			os.Exit(1)
		}
		time.Sleep(5 * time.Second)
		_ = ln.Close()
		os.Exit(0)
	}

	socket := filepath.Join(t.TempDir(), "bridge.sock")
	logPath := filepath.Join(t.TempDir(), "spawn.log")
	t.Setenv(helperEnv, "1")
	t.Setenv("FEIDEX_DSH_AUTOSTART_SOCKET", socket)

	starter := &backendStarter{socketPath: socket}
	cfg := config.DSHConfig{
		AutoStart:           autoStartFlag(true),
		StartCommand:        os.Args[0],
		StartArgs:           []string{"-test.run=TestSpawnDetachedProcessStartsRealProcess"},
		StartLog:            logPath,
		StartTimeoutSeconds: 10,
	}
	if err := starter.ensureStarted(context.Background(), cfg); err != nil {
		t.Fatalf("ensureStarted with real process: %v", err)
	}
	status := starter.status(cfg)
	if status.PID <= 0 {
		t.Fatalf("status = %+v, want spawned pid", status)
	}
	t.Cleanup(func() {
		if proc, err := os.FindProcess(status.PID); err == nil {
			_ = proc.Kill()
		}
	})
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("start log: %v", err)
	}
}
