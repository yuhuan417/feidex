package dshruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"feidex/internal/config"
)

type fakeBridgeServer struct {
	socketPath string
	pid        int
	ln         net.Listener
	mu         sync.Mutex
	conns      []net.Conn
	closed     bool
}

func startFakeBridgeServer(t *testing.T, socketPath string, pid int) *fakeBridgeServer {
	t.Helper()
	_ = os.Remove(socketPath)
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen(%s): %v", socketPath, err)
	}
	srv := &fakeBridgeServer{socketPath: socketPath, pid: pid, ln: ln}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.mu.Lock()
			srv.conns = append(srv.conns, conn)
			srv.mu.Unlock()
			go srv.serveConn(conn)
		}
	}()
	t.Cleanup(func() { srv.Stop() })
	return srv
}

func (f *fakeBridgeServer) serveConn(conn net.Conn) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		var result any
		switch req.Method {
		case "bridge/initialize":
			result = map[string]any{
				"protocolVersion": 1,
				"bridgeVersion":   "0.3.0",
				"pid":             f.pid,
				"webUrl":          "http://127.0.0.1:4321",
			}
		case "bridge/ping":
			result = map[string]any{"ok": true}
		default:
			result = map[string]any{}
		}
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		_, _ = conn.Write(append(raw, '\n'))
	}
}

func (f *fakeBridgeServer) Stop() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	conns := append([]net.Conn(nil), f.conns...)
	f.conns = nil
	f.mu.Unlock()
	_ = f.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	_ = os.Remove(f.socketPath)
}

func stubRefreshHooks(t *testing.T) {
	t.Helper()
	origAlive := isProcessAlive
	origStop := stopProcess
	origStopGroup := stopProcessGroup
	origKill := forceKillProcess
	origKillGroup := forceKillProcessGroup
	origSocketOpen := socketOpen
	origStopTimeout := refreshStopTimeout
	origKillTimeout := refreshKillTimeout
	origPoll := refreshPollInterval
	refreshStopTimeout = 200 * time.Millisecond
	refreshKillTimeout = 100 * time.Millisecond
	refreshPollInterval = 10 * time.Millisecond
	t.Cleanup(func() {
		isProcessAlive = origAlive
		stopProcess = origStop
		stopProcessGroup = origStopGroup
		forceKillProcess = origKill
		forceKillProcessGroup = origKillGroup
		socketOpen = origSocketOpen
		refreshStopTimeout = origStopTimeout
		refreshKillTimeout = origKillTimeout
		refreshPollInterval = origPoll
	})
}

func TestRefreshRejectsWhenAutoStartDisabled(t *testing.T) {
	stubRefreshHooks(t)
	signaled := false
	isProcessAlive = func(int) bool { return true }
	stopProcess = func(int) { signaled = true }

	disabled := false
	svc := NewService(Deps{
		Cfg: config.DSHConfig{
			SocketPath: filepath.Join(t.TempDir(), "bridge.sock"),
			AutoStart:  &disabled,
		},
	})
	defer svc.Close()

	switched, err := svc.Refresh(context.Background())
	if err == nil || switched {
		t.Fatalf("Refresh() = (%v, %v), want error when auto_start=false", switched, err)
	}
	if !strings.Contains(err.Error(), "自动启动已禁用") {
		t.Fatalf("error = %q, want auto-start disabled message", err.Error())
	}
	if signaled {
		t.Fatal("expected Refresh not to terminate process when auto_start is disabled")
	}
}

func TestRefreshDiscoversLivePIDWhenStatusPIDIsZeroAndRestarts(t *testing.T) {
	stubRefreshHooks(t)
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	oldSrv := startFakeBridgeServer(t, sock, 1001)

	var stoppedPIDs []int
	isProcessAlive = func(pid int) bool { return pid == 1001 }
	stopProcess = func(pid int) {
		stoppedPIDs = append(stoppedPIDs, pid)
		if pid == 1001 {
			oldSrv.Stop()
		}
	}

	svc := NewService(Deps{
		Cfg: config.DSHConfig{SocketPath: sock},
	})
	defer svc.Close()

	// Configure starter to spawn a fresh fake bridge with a new PID.
	svc.starter.lookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	svc.starter.spawn = func(spec startSpec) (int, <-chan error, error) {
		startFakeBridgeServer(t, spec.SocketPath, 2002)
		exited := make(chan error, 1)
		return 2002, exited, nil
	}

	// Note: svc.Probe was never called, so svc.status.PID is 0.
	switched, err := svc.Refresh(context.Background())
	if err != nil || !switched {
		t.Fatalf("Refresh() = (%v, %v), want (true, nil)", switched, err)
	}
	if len(stoppedPIDs) != 1 || stoppedPIDs[0] != 1001 {
		t.Fatalf("stoppedPIDs = %v, want [1001]", stoppedPIDs)
	}
	if got := svc.Status(); !got.Connected || got.PID != 2002 {
		t.Fatalf("Status() after Refresh = %+v, want connected PID 2002", got)
	}
}

func TestRefreshFailsWhenSocketOpenButLivePIDUnknown(t *testing.T) {
	stubRefreshHooks(t)
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	// Fake server reports PID 0 (unknown).
	startFakeBridgeServer(t, sock, 0)

	svc := NewService(Deps{
		Cfg: config.DSHConfig{SocketPath: sock},
	})
	defer svc.Close()

	switched, err := svc.Refresh(context.Background())
	if err == nil || switched {
		t.Fatalf("Refresh() = (%v, %v), want error when live PID is unknown", switched, err)
	}
	if !strings.Contains(err.Error(), "无法获取当前 DSH Web 进程 PID") {
		t.Fatalf("error = %q, want unknown PID error", err.Error())
	}
}

func TestRefreshFailsWhenOldPIDStillServingAfterProbe(t *testing.T) {
	stubRefreshHooks(t)
	sock := filepath.Join(t.TempDir(), "bridge.sock")
	startFakeBridgeServer(t, sock, 1001)

	// Pretend process is not alive so stop block is skipped while the same server
	// PID remains reachable on the socket.
	isProcessAlive = func(int) bool { return false }

	svc := NewService(Deps{
		Cfg: config.DSHConfig{SocketPath: sock},
	})
	defer svc.Close()

	switched, err := svc.Refresh(context.Background())
	if err == nil || switched {
		t.Fatalf("Refresh() = (%v, %v), want error when old PID is still running", switched, err)
	}
	if !strings.Contains(err.Error(), "未重启") {
		t.Fatalf("error = %q, want not-restarted error", err.Error())
	}
}
