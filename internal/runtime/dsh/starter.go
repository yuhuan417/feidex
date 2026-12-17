package dshruntime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"feidex/internal/config"
	"feidex/internal/dshrpc"
	appruntime "feidex/internal/runtime"
)

const (
	defaultStartTimeout = 60 * time.Second
	// startRetryCooldown keeps a broken launch from being retried on every
	// single bridge call. A later call after the cooldown retries once.
	startRetryCooldown = 30 * time.Second
	startPollInterval  = 200 * time.Millisecond
	startSocketTimeout = 500 * time.Millisecond
	startLogTailBytes  = 4 << 10
)

// ErrAutoStartDisabled marks the case where the bridge is down and the
// operator explicitly turned auto-start off.
var ErrAutoStartDisabled = errors.New("DSH 自动启动已禁用")

// ErrBackendStarting marks a wait that ended while the background launch is
// still in progress. Callers should retry shortly instead of failing the
// conversation.
var ErrBackendStarting = errors.New("DSH Web 正在自动启动")

type startSpec struct {
	SocketPath string
	Command    string
	Args       []string
	LogPath    string
}

type startAttempt struct {
	command string
	logPath string
	pid     int
	err     error
	done    chan struct{}
}

type backendStarter struct {
	socketPath string

	mu          sync.Mutex
	inFlight    *startAttempt
	lastAttempt time.Time
	lastErr     error
	lastPID     int
	lastCommand string
	lastLogPath string

	// Hooks keep the launcher testable without spawning real processes.
	lookPath    func(string) (string, error)
	spawn       func(startSpec) (int, <-chan error, error)
	socketReady func(context.Context, string) bool
	now         func() time.Time
}

var (
	startersMu       sync.Mutex
	startersBySocket = map[string]*backendStarter{}
)

// starterFor returns the process-wide launcher for a socket path. Sharing one
// launcher per socket keeps concurrently failing calls from spawning several
// `dsh web` processes.
func starterFor(socketPath string) *backendStarter {
	if strings.TrimSpace(socketPath) == "" {
		socketPath = dshrpc.DefaultSocketPath()
	}
	startersMu.Lock()
	defer startersMu.Unlock()
	if starter, ok := startersBySocket[socketPath]; ok {
		return starter
	}
	starter := &backendStarter{
		socketPath:  socketPath,
		lookPath:    exec.LookPath,
		spawn:       spawnDetachedProcess,
		socketReady: dialSocket,
		now:         time.Now,
	}
	startersBySocket[socketPath] = starter
	return starter
}

// ensureStarted launches `dsh web` at most once per failed window and waits
// for its bridge socket. The launched process is detached from Feidex: it keeps
// running if Feidex restarts and is never killed here.
func (s *backendStarter) ensureStarted(ctx context.Context, cfg config.DSHConfig) error {
	if !cfg.AutoStartEnabled() {
		return ErrAutoStartDisabled
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Another process may have brought the bridge up between the failed dial
	// and this call.
	if s.socketIsReady(ctx, s.socketPath) {
		return nil
	}

	s.mu.Lock()
	if attempt := s.inFlight; attempt != nil {
		s.mu.Unlock()
		return waitForStart(ctx, attempt)
	}
	if s.lastErr != nil && s.clock().Sub(s.lastAttempt) < startRetryCooldown {
		err := s.lastErr
		s.mu.Unlock()
		return err
	}
	spec, err := s.resolve(cfg)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	attempt := &startAttempt{
		command: formatStartCommand(spec.Command, spec.Args),
		logPath: spec.LogPath,
		done:    make(chan struct{}),
	}
	s.inFlight = attempt
	s.lastAttempt = s.clock()
	s.lastCommand = attempt.command
	s.lastLogPath = spec.LogPath
	s.mu.Unlock()

	go s.run(attempt, spec, cfg.StartTimeout())
	return waitForStart(ctx, attempt)
}

// reset clears the failed-start cooldown and cached launch details before an
// explicit maintenance restart. In-flight attempts are left alone.
func (s *backendStarter) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastAttempt = time.Time{}
	s.lastErr = nil
	s.lastPID = 0
	s.lastCommand = ""
	s.lastLogPath = ""
}

func (s *backendStarter) run(attempt *startAttempt, spec startSpec, timeout time.Duration) {
	pid, exited, err := s.startProcess(spec)
	if err != nil {
		attempt.err = s.withLogTail(fmt.Errorf("启动 `%s` 失败: %w", attempt.command, err), spec.LogPath)
		s.finish(attempt)
		return
	}
	s.mu.Lock()
	attempt.pid = pid
	s.lastPID = pid
	s.mu.Unlock()

	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(startPollInterval)
	defer ticker.Stop()

	for {
		if s.socketIsReady(context.Background(), spec.SocketPath) {
			attempt.err = nil
			s.finish(attempt)
			return
		}
		select {
		case exitErr := <-exited:
			attempt.err = s.withLogTail(fmt.Errorf("`%s` 已退出（%s），Web Bridge 未就绪", attempt.command, describeExit(exitErr)), spec.LogPath)
			s.finish(attempt)
			return
		case <-ticker.C:
		case <-deadline.C:
			attempt.err = s.withLogTail(fmt.Errorf("`%s` 启动后等待 %s，Web Bridge socket 仍未就绪；请确认 dsh-feidex-bridge 插件已安装到 web profile", attempt.command, timeout), spec.LogPath)
			s.finish(attempt)
			return
		}
	}
}

func (s *backendStarter) finish(attempt *startAttempt) {
	s.mu.Lock()
	if s.inFlight == attempt {
		s.inFlight = nil
	}
	s.lastErr = attempt.err
	s.lastAttempt = s.clock()
	s.mu.Unlock()
	close(attempt.done)
}

func (s *backendStarter) resolve(cfg config.DSHConfig) (startSpec, error) {
	logPath := resolveStartLogPath(cfg.StartLog)
	command := strings.TrimSpace(cfg.StartCommand)
	args := append([]string(nil), cfg.StartArgs...)
	if command != "" {
		if len(args) == 0 {
			args = []string{"web", "--no-open"}
		}
		return startSpec{SocketPath: s.socketPath, Command: command, Args: args, LogPath: logPath}, nil
	}

	if path, err := s.commandLookup("dsh"); err == nil && strings.TrimSpace(path) != "" {
		return startSpec{SocketPath: s.socketPath, Command: path, Args: []string{"web", "--no-open"}, LogPath: logPath}, nil
	}
	if path, err := s.commandLookup("npx"); err == nil && strings.TrimSpace(path) != "" {
		return startSpec{
			SocketPath: s.socketPath,
			Command:    path,
			Args:       []string{"-y", "@deepseek-ai/dsh@latest", "web", "--no-open"},
			LogPath:    logPath,
		}, nil
	}
	return startSpec{}, errors.New("未找到可用的 DSH 启动命令：请安装 `dsh` CLI、确保 `npx` 在 PATH 中，或在 config.toml 配置 `[dsh] start_command` 与 `start_args`")
}

func (s *backendStarter) status(cfg config.DSHConfig) appruntime.DSHStartStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := appruntime.DSHStartStatus{
		Enabled: cfg.AutoStartEnabled(),
		Command: s.lastCommand,
		LogPath: s.lastLogPath,
		PID:     s.lastPID,
	}
	if s.inFlight != nil {
		if status.Command == "" {
			status.Command = s.inFlight.command
		}
		if status.LogPath == "" {
			status.LogPath = s.inFlight.logPath
		}
		if s.inFlight.pid > 0 {
			status.PID = s.inFlight.pid
		}
	}
	if s.lastErr != nil {
		status.LastError = s.lastErr.Error()
	}
	return status
}

func (s *backendStarter) withLogTail(err error, logPath string) error {
	if tail := readLogTail(logPath, startLogTailBytes); tail != "" {
		return fmt.Errorf("%w\n启动日志（%s）:\n%s", err, logPath, tail)
	}
	return err
}

func (s *backendStarter) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *backendStarter) commandLookup(name string) (string, error) {
	if s.lookPath != nil {
		return s.lookPath(name)
	}
	return exec.LookPath(name)
}

func (s *backendStarter) startProcess(spec startSpec) (int, <-chan error, error) {
	if s.spawn != nil {
		return s.spawn(spec)
	}
	return spawnDetachedProcess(spec)
}

func (s *backendStarter) socketIsReady(ctx context.Context, socketPath string) bool {
	if s.socketReady != nil {
		return s.socketReady(ctx, socketPath)
	}
	return dialSocket(ctx, socketPath)
}

func waitForStart(ctx context.Context, attempt *startAttempt) error {
	if attempt == nil {
		return nil
	}
	select {
	case <-attempt.done:
		return attempt.err
	case <-ctx.Done():
		return fmt.Errorf("%w：`%s` 正在后台启动（日志: %s），请稍后重试", ErrBackendStarting, attempt.command, attempt.logPath)
	}
}

func dialSocket(ctx context.Context, socketPath string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, startSocketTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(probeCtx, "unix", socketPath)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func formatStartCommand(command string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	if command != "" {
		parts = append(parts, command)
	}
	parts = append(parts, args...)
	return strings.Join(parts, " ")
}

func resolveStartLogPath(configured string) string {
	if path := strings.TrimSpace(configured); path != "" {
		return expandUserPath(path)
	}
	if dir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "feidex", "dsh-web.log")
	}
	return filepath.Join(os.TempDir(), "feidex-dsh-web.log")
}

func expandUserPath(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func describeExit(err error) string {
	if err == nil {
		return "exit status 0"
	}
	if text := strings.TrimSpace(err.Error()); text != "" {
		return text
	}
	return "unknown status"
}

func readLogTail(path string, limit int64) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	offset := int64(0)
	if info.Size() > limit {
		offset = info.Size() - limit
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
	if len(text) > int(limit) {
		text = text[len(text)-int(limit):]
	}
	return text
}

func spawnDetachedProcess(spec startSpec) (int, <-chan error, error) {
	if strings.TrimSpace(spec.Command) == "" {
		return 0, nil, errors.New("empty start command")
	}
	if dir := filepath.Dir(spec.LogPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return 0, nil, fmt.Errorf("创建启动日志目录失败: %w", err)
		}
	}
	logFile, err := os.OpenFile(spec.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, nil, fmt.Errorf("打开启动日志失败: %w", err)
	}
	logical := formatStartCommand(spec.Command, spec.Args)
	_, _ = fmt.Fprintf(logFile, "\n[%s] feidex auto-start: %s\n", time.Now().Format(time.RFC3339), logical)

	command, args := wrapDetachedCommand(spec.Command, spec.Args)
	if actual := formatStartCommand(command, args); actual != logical {
		_, _ = fmt.Fprintf(logFile, "launcher: %s\n", actual)
	}
	cmd := exec.Command(command, args...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return 0, nil, err
	}
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		_ = logFile.Close()
		exited <- waitErr
		close(exited)
	}()
	return pid, exited, nil
}
