package dshruntime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"feidex/internal/dshrpc"
)

// Package-level seams so tests can exercise Refresh without signaling real OS
// processes or waiting for multi-second timeouts.
var (
	isProcessAlive        = processAlive
	stopProcess           = terminateProcess
	stopProcessGroup      = terminateProcessGroup
	forceKillProcess      = killProcess
	forceKillProcessGroup = killProcessGroup
	socketOpen            = dialSocket
	refreshStopTimeout    = 5 * time.Second
	refreshKillTimeout    = 2 * time.Second
	refreshPollInterval   = 100 * time.Millisecond
)

// Refresh restarts the DSH Web server with the currently installed CLI and
// reconnects the bridge. The server is stopped only for an explicit upgrade or
// restart operation; normal traffic never terminates an externally running
// dsh web process. When auto-start is disabled the server cannot be relaunched,
// so the operation fails before stopping it.
func (s *Service) Refresh(ctx context.Context) (bool, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false, errors.New("dsh runtime is closed")
	}
	cfg := s.cfg
	client := s.client
	starter := s.starter
	status := s.status
	if starter != nil {
		status.AutoStart = starter.status(cfg)
	}
	if !cfg.AutoStartEnabled() {
		s.mu.Unlock()
		return false, errors.New("DSH 自动启动已禁用，无法重启 dsh web；请手动重启后在 /dsh 重连")
	}
	s.client = nil
	s.status.Connected = false
	s.status.PID = 0
	s.status.LastError = ""
	s.mu.Unlock()

	if client != nil {
		_ = client.Close()
	}
	if ctx == nil {
		ctx = context.Background()
	}

	socketPath := dshrpc.ResolveSocketPath(cfg.SocketPath)
	oldServerPID := status.PID
	targetPID := oldServerPID
	useProcessGroup := false

	// If we have not probed this bridge yet (e.g. after a Feidex restart or a
	// previous failed refresh), query the running bridge for its real PID so we
	// do not silently reconnect to the old dsh web process.
	if targetPID <= 0 && socketOpen(ctx, socketPath) {
		if livePID := s.discoverLivePID(ctx, socketPath); livePID > 0 {
			oldServerPID = livePID
			targetPID = livePID
		}
	}
	if targetPID <= 0 && status.AutoStart.PID > 0 {
		targetPID = status.AutoStart.PID
		useProcessGroup = true
	}
	if targetPID <= 0 && socketOpen(ctx, socketPath) {
		return false, fmt.Errorf("无法获取当前 DSH Web 进程 PID，无法安全重启: %s", socketPath)
	}

	if targetPID > 0 && isProcessAlive(targetPID) {
		if useProcessGroup {
			stopProcessGroup(targetPID)
		} else {
			stopProcess(targetPID)
		}
		if !waitForSocketClosed(ctx, socketPath, refreshStopTimeout) {
			if useProcessGroup {
				forceKillProcessGroup(targetPID)
			} else {
				forceKillProcess(targetPID)
			}
			if !waitForSocketClosed(ctx, socketPath, refreshKillTimeout) {
				return false, fmt.Errorf("等待旧 DSH Web 退出超时: %s", socketPath)
			}
		}
	}

	s.mu.Lock()
	if s.starter != nil {
		s.starter.reset()
	}
	s.mu.Unlock()

	after, err := s.Probe(ctx)
	if err != nil {
		return false, err
	}
	if !after.Connected {
		return false, errors.New("DSH Web Bridge 未连接")
	}
	if oldServerPID > 0 && after.PID > 0 && after.PID == oldServerPID {
		return false, fmt.Errorf("旧 DSH Web 进程 (PID %d) 未重启", oldServerPID)
	}
	return true, nil
}

func (s *Service) discoverLivePID(ctx context.Context, socketPath string) int {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := dshrpc.Dial(probeCtx, dshrpc.ClientOptions{SocketPath: socketPath})
	if err != nil {
		return 0
	}
	defer func() { _ = c.Close() }()
	initRes, err := c.Initialize(probeCtx)
	if err != nil {
		return 0
	}
	return initRes.PID
}

func waitForSocketClosed(ctx context.Context, socketPath string, timeout time.Duration) bool {
	if timeout <= 0 {
		return !socketOpen(context.Background(), socketPath)
	}
	deadline := time.Now().Add(timeout)
	interval := refreshPollInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if !socketOpen(context.Background(), socketPath) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}
