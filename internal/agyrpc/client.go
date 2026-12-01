package agyrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
)

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	base := fmt.Sprintf("agy acp rpc error (%d): %s", e.Code, e.Message)
	if data := strings.TrimSpace(string(e.Data)); data != "" && data != "null" && !strings.Contains(base, data) {
		return base + " (" + data + ")"
	}
	return base
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

type ClientOptions struct {
	Command                    string
	Args                       []string
	CWD                        string
	DangerouslySkipPermissions bool
	Sandbox                    bool
	ProcessPerSession          bool
	Agent                      string
	ClientName                 string
	ClientVersion              string
	OnSessionUpdate            func(SessionUpdateParams)
	OnPermissionRequest        func(ctx context.Context, req PermissionRequestParams) (PermissionResponse, error)
	OnDisconnect               func(error)
}

type Client struct {
	opts    ClientOptions
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.Reader
	closeFn func() error

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse

	stderrMu  sync.Mutex
	stderrBuf []string

	closeOnce sync.Once
	closed    chan struct{}
	done      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc

	initInfo InitializeResult
}

func Start(ctx context.Context, opts ClientOptions) (*Client, error) {
	command := strings.TrimSpace(opts.Command)
	if command == "" {
		command = "agy"
	}
	args := []string{"acp", "--stdio"}
	if opts.DangerouslySkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	if opts.Sandbox {
		args = append(args, "--sandbox")
	}
	if opts.ProcessPerSession {
		args = append(args, "--process-per-session")
	}
	if agent := strings.TrimSpace(opts.Agent); agent != "" {
		args = append(args, "--agent", agent)
	}
	for _, extra := range opts.Args {
		extra = strings.TrimSpace(extra)
		if extra != "" {
			args = append(args, extra)
		}
	}

	cmd := exec.Command(command, args...)
	if cwd := strings.TrimSpace(opts.CWD); cwd != "" {
		cmd.Dir = cwd
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("agy acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("agy acp stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("agy acp stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s acp: %w", command, err)
	}

	client := newClient(stdin, stdout, func() error {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		return nil
	}, opts)
	client.cmd = cmd

	go client.readStderr(stderr)
	go client.readLoop()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	client.initInfo = initRes
	return client, nil
}

func NewClientFromStreams(ctx context.Context, stdin io.WriteCloser, stdout io.Reader, closeFn func() error, opts ClientOptions) (*Client, error) {
	client := newClient(stdin, stdout, closeFn, opts)
	go client.readLoop()
	initRes, err := client.Initialize(ctx)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	client.initInfo = initRes
	return client, nil
}

func newClient(stdin io.WriteCloser, stdout io.Reader, closeFn func() error, opts ClientOptions) *Client {
	clientCtx, cancel := context.WithCancel(context.Background())
	return &Client{
		opts:    opts,
		stdin:   stdin,
		stdout:  stdout,
		closeFn: closeFn,
		pending: make(map[int64]chan rpcResponse),
		closed:  make(chan struct{}),
		done:    make(chan struct{}),
		ctx:     clientCtx,
		cancel:  cancel,
	}
}

func (c *Client) InitInfo() InitializeResult {
	if c == nil {
		return InitializeResult{}
	}
	return c.initInfo
}

func (c *Client) PID() int {
	if c == nil || c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *Client) StderrTail() string {
	if c == nil {
		return ""
	}
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.Join(c.stderrBuf, "\n")
}

func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	var err error
	c.closeOnce.Do(func() {
		c.cancel()
		close(c.closed)
		if c.closeFn != nil {
			err = c.closeFn()
		} else if c.stdin != nil {
			err = c.stdin.Close()
		}
		c.failAllPending(errors.New("agy acp client closed"))
	})
	return err
}

func (c *Client) Initialize(ctx context.Context) (InitializeResult, error) {
	name := strings.TrimSpace(c.opts.ClientName)
	if name == "" {
		name = "feidex"
	}
	version := strings.TrimSpace(c.opts.ClientVersion)
	if version == "" {
		version = "0.1.0"
	}
	var out InitializeResult
	err := c.Call(ctx, "initialize", InitializeParams{
		ProtocolVersion:    1,
		ClientCapabilities: ClientCapabilities{},
		ClientInfo:         ClientInfo{Name: name, Version: version},
	}, &out)
	return out, err
}

func (c *Client) SessionNew(ctx context.Context, params SessionNewParams) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []any{}
	}
	var out SessionNewResult
	err := c.Call(ctx, "session/new", params, &out)
	return out, err
}

func (c *Client) SessionList(ctx context.Context, params SessionListParams) (SessionListResult, error) {
	var out SessionListResult
	err := c.Call(ctx, "session/list", params, &out)
	return out, err
}

func (c *Client) SessionLoad(ctx context.Context, params SessionLoadParams) (SessionLoadResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []any{}
	}
	var out SessionLoadResult
	err := c.Call(ctx, "session/load", params, &out)
	return out, err
}

func (c *Client) SessionResume(ctx context.Context, params SessionResumeParams) (SessionResumeResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []any{}
	}
	var out SessionResumeResult
	err := c.Call(ctx, "session/resume", params, &out)
	return out, err
}

func (c *Client) SessionClose(ctx context.Context, sessionID string) error {
	var out map[string]any
	return c.Call(ctx, "session/close", SessionCloseParams{SessionID: strings.TrimSpace(sessionID)}, &out)
}

func (c *Client) SessionCancel(ctx context.Context, sessionID string) error {
	return c.Notify("session/cancel", SessionCancelParams{SessionID: strings.TrimSpace(sessionID)})
}

func (c *Client) SessionSetConfigOption(ctx context.Context, sessionID, configID, value string) (SessionSetConfigOptionResult, error) {
	var out SessionSetConfigOptionResult
	err := c.Call(ctx, "session/set_config_option", SessionSetConfigOptionParams{
		SessionID: strings.TrimSpace(sessionID),
		ConfigID:  strings.TrimSpace(configID),
		Value:     strings.TrimSpace(value),
	}, &out)
	return out, err
}

func (c *Client) SessionSetMode(ctx context.Context, sessionID, modeID string) error {
	var out map[string]any
	return c.Call(ctx, "session/set_mode", SessionSetModeParams{
		SessionID: strings.TrimSpace(sessionID),
		ModeID:    strings.TrimSpace(modeID),
	}, &out)
}

func (c *Client) SessionPrompt(ctx context.Context, params SessionPromptParams) (SessionPromptResult, error) {
	var out SessionPromptResult
	err := c.Call(ctx, "session/prompt", params, &out)
	return out, err
}

func (c *Client) Notify(method string, params any) error {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	return c.writeJSON(payload)
}

func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	select {
	case <-c.closed:
		return errors.New("agy acp client closed")
	default:
	}

	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := c.writeJSON(payload); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return err
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(bytes.TrimSpace(resp.result)) > 0 {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return fmt.Errorf("decode agy acp %s response: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return ctx.Err()
	case <-c.closed:
		return errors.New("agy acp client closed")
	}
}

func (c *Client) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(raw)
	return err
}

func (c *Client) readStderr(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		c.stderrMu.Lock()
		c.stderrBuf = append(c.stderrBuf, line)
		if len(c.stderrBuf) > 50 {
			c.stderrBuf = c.stderrBuf[len(c.stderrBuf)-50:]
		}
		c.stderrMu.Unlock()
	}
}

func (c *Client) readLoop() {
	defer close(c.done)
	reader := bufio.NewReaderSize(c.stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			c.handleLine(bytes.TrimSpace(line))
		}
		if err != nil {
			discErr := err
			if errors.Is(err, io.EOF) {
				tail := c.StderrTail()
				if tail != "" {
					discErr = fmt.Errorf("agy acp exited: %s", tail)
				} else {
					discErr = errors.New("agy acp stdout closed")
				}
			}
			c.failAllPending(discErr)
			select {
			case <-c.closed:
			default:
				if c.opts.OnDisconnect != nil {
					c.opts.OnDisconnect(discErr)
				}
			}
			return
		}
	}
}

func (c *Client) handleLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}

	// Server -> Client JSON-RPC Request (has both method and id)
	if env.Method != "" && len(bytes.TrimSpace(env.ID)) > 0 && string(bytes.TrimSpace(env.ID)) != "null" {
		go c.handleServerRequest(env)
		return
	}

	// Server -> Client JSON-RPC Notification (has method, no id)
	if env.Method != "" {
		c.handleNotification(env)
		return
	}

	// Response to a Client -> Server Request
	var id int64
	if err := json.Unmarshal(env.ID, &id); err != nil {
		return
	}
	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}
	if env.Error != nil {
		ch <- rpcResponse{err: env.Error}
		return
	}
	ch <- rpcResponse{result: env.Result}
}

func (c *Client) handleNotification(env rpcEnvelope) {
	if env.Method != "session/update" || c.opts.OnSessionUpdate == nil {
		return
	}
	var params SessionUpdateParams
	if err := json.Unmarshal(env.Params, &params); err != nil {
		return
	}
	c.opts.OnSessionUpdate(params)
}

func (c *Client) handleServerRequest(env rpcEnvelope) {
	if env.Method == "session/request_permission" {
		var params PermissionRequestParams
		if err := json.Unmarshal(env.Params, &params); err != nil {
			_ = c.writeServerError(env.ID, -32602, "invalid permission request params")
			return
		}
		if c.opts.OnPermissionRequest == nil {
			_ = c.writeServerResult(env.ID, PermissionResponse{
				Outcome: PermissionOutcome{Outcome: "cancelled"},
			})
			return
		}
		resp, err := c.opts.OnPermissionRequest(c.ctx, params)
		if err != nil {
			_ = c.writeServerResult(env.ID, PermissionResponse{
				Outcome: PermissionOutcome{Outcome: "cancelled"},
			})
			return
		}
		_ = c.writeServerResult(env.ID, resp)
		return
	}
	_ = c.writeServerError(env.ID, -32601, fmt.Sprintf("unsupported client method %s", env.Method))
}

func (c *Client) writeServerResult(rawID json.RawMessage, result any) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID,
		"result":  result,
	})
}

func (c *Client) writeServerError(rawID json.RawMessage, code int, message string) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      rawID,
		"error":   RPCError{Code: code, Message: message},
	})
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan rpcResponse)
	c.pendingMu.Unlock()
	for _, ch := range pending {
		ch <- rpcResponse{err: err}
	}
}
