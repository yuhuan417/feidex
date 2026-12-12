package dshrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	defaultMaxLineBytes   = 32 * 1024 * 1024
	defaultEventQueueSize = 256
)

// NotificationHandler receives server-pushed JSON-RPC notifications in arrival order.
type NotificationHandler func(method string, params json.RawMessage)

// TransportFailureHandler is called when the socket closes unexpectedly or the event queue overflows.
type TransportFailureHandler func(err error)

// Client is a newline-delimited JSON-RPC 2.0 client over the DSH Web bridge Unix socket.
type Client struct {
	socketPath string
	conn       net.Conn

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse

	handlerMu          sync.RWMutex
	onNotification     NotificationHandler
	onTransportFailure TransportFailureHandler

	eventQueue chan queuedNotification
	closed     atomic.Bool
	closeOnce  sync.Once
	done       chan struct{}
	dispatchWg sync.WaitGroup
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcWireMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

type queuedNotification struct {
	method string
	params json.RawMessage
}

// ClientOptions configures a DSH bridge client connection.
type ClientOptions struct {
	SocketPath         string
	OnNotification     NotificationHandler
	OnTransportFailure TransportFailureHandler
}

// IsBridgeUnavailable reports whether err means no DSH bridge server is
// listening on the socket (missing socket file or refused connection), as
// opposed to a permission or protocol problem.
func IsBridgeUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// Windows reports WSAECONNREFUSED (10061), which syscall.ECONNREFUSED does
	// not compare equal to.
	var errno syscall.Errno
	if errors.As(err, &errno) && uintptr(errno) == 10061 {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "connection refused") ||
		strings.Contains(message, "no such file") ||
		strings.Contains(message, "cannot find the file")
}

// Dial connects to the DSH Web bridge Unix domain socket.
func Dial(ctx context.Context, opts ClientOptions) (*Client, error) {
	socketPath := ResolveSocketPath(opts.SocketPath)
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("connect dsh bridge (%s): %w", socketPath, err)
	}
	c := &Client{
		socketPath:         socketPath,
		conn:               conn,
		pending:            make(map[int64]chan rpcResponse),
		onNotification:     opts.OnNotification,
		onTransportFailure: opts.OnTransportFailure,
		eventQueue:         make(chan queuedNotification, defaultEventQueueSize),
		done:               make(chan struct{}),
	}
	c.dispatchWg.Add(1)
	go c.dispatchLoop()
	go c.readLoop()
	return c, nil
}

// SocketPath returns the resolved Unix socket path this client connected to.
func (c *Client) SocketPath() string {
	return c.socketPath
}

// SetNotificationHandler updates the notification callback.
func (c *Client) SetNotificationHandler(fn NotificationHandler) {
	c.handlerMu.Lock()
	c.onNotification = fn
	c.handlerMu.Unlock()
}

// SetTransportFailureHandler updates the unexpected-disconnect callback.
func (c *Client) SetTransportFailureHandler(fn TransportFailureHandler) {
	c.handlerMu.Lock()
	c.onTransportFailure = fn
	c.handlerMu.Unlock()
}

// Closed reports whether the client connection has been closed.
func (c *Client) Closed() bool {
	return c.closed.Load()
}

// Close terminates the connection and stops further event dispatching.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.done)
		err = c.conn.Close()
		c.failPending(errors.New("dsh bridge client closed"))
	})
	return err
}

func (c *Client) failPending(err error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for id, ch := range c.pending {
		delete(c.pending, id)
		ch <- rpcResponse{err: err}
	}
}

func (c *Client) dispatchLoop() {
	defer c.dispatchWg.Done()
	for {
		select {
		case <-c.done:
			return
		case item, ok := <-c.eventQueue:
			if !ok {
				return
			}
			c.handlerMu.RLock()
			fn := c.onNotification
			c.handlerMu.RUnlock()
			if fn != nil && !c.closed.Load() {
				fn(item.method, item.params)
			}
		}
	}
}

func (c *Client) readLoop() {
	reader := bufio.NewReaderSize(c.conn, 64*1024)
	var transportErr error
	for {
		line, err := readLineLimited(reader, defaultMaxLineBytes)
		if err != nil {
			if !c.closed.Load() {
				if errors.Is(err, io.EOF) {
					transportErr = errors.New("dsh bridge connection closed (EOF)")
				} else {
					transportErr = fmt.Errorf("dsh bridge read error: %w", err)
				}
			}
			break
		}
		if len(line) == 0 {
			continue
		}
		var msg rpcWireMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.ID != nil {
			c.pendingMu.Lock()
			ch, ok := c.pending[*msg.ID]
			if ok {
				delete(c.pending, *msg.ID)
			}
			c.pendingMu.Unlock()
			if ok {
				if msg.Error != nil {
					ch <- rpcResponse{err: msg.Error}
				} else {
					ch <- rpcResponse{result: msg.Result}
				}
			}
			continue
		}
		if msg.Method != "" {
			select {
			case c.eventQueue <- queuedNotification{method: msg.Method, params: msg.Params}:
			default:
				transportErr = errors.New("dsh bridge notification queue overflow")
			}
			if transportErr != nil {
				break
			}
		}
	}

	if transportErr != nil {
		c.failPending(transportErr)
	} else {
		c.failPending(errors.New("dsh bridge connection closed"))
	}
	close(c.eventQueue)
	c.dispatchWg.Wait()

	if transportErr != nil && !c.closed.Load() {
		c.closed.Store(true)
		_ = c.conn.Close()
		c.handlerMu.RLock()
		fn := c.onTransportFailure
		c.handlerMu.RUnlock()
		if fn != nil {
			fn(transportErr)
		}
	}
}

func readLineLimited(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		part, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		out = append(out, part...)
		if len(out) > maxBytes {
			return nil, fmt.Errorf("dsh bridge frame exceeds %d bytes", maxBytes)
		}
		if !isPrefix {
			return out, nil
		}
	}
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	if c.closed.Load() {
		return errors.New("dsh bridge client is closed")
	}
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)

	c.pendingMu.Lock()
	if c.closed.Load() {
		c.pendingMu.Unlock()
		return errors.New("dsh bridge client is closed")
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	raw, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return err
	}
	raw = append(raw, '\n')

	c.writeMu.Lock()
	_, writeErr := c.conn.Write(raw)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return fmt.Errorf("dsh bridge write %s: %w", method, writeErr)
	}

	select {
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return ctx.Err()
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return fmt.Errorf("decode %s response: %w", method, err)
			}
		}
		return nil
	}
}

// Typed RPC methods

func (c *Client) Initialize(ctx context.Context) (InitializeResult, error) {
	var res InitializeResult
	err := c.call(ctx, "bridge/initialize", struct{}{}, &res)
	return res, err
}

func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	var res PingResult
	err := c.call(ctx, "bridge/ping", struct{}{}, &res)
	return res, err
}

func (c *Client) SessionList(ctx context.Context, params SessionListParams) (SessionListResult, error) {
	var res SessionListResult
	err := c.call(ctx, "session/list", params, &res)
	return res, err
}

func (c *Client) SessionCreate(ctx context.Context, params SessionCreateParams) (SessionCreateResult, error) {
	var res SessionCreateResult
	err := c.call(ctx, "session/create", params, &res)
	return res, err
}

func (c *Client) SessionResume(ctx context.Context, params SessionResumeParams) (SessionResumeResult, error) {
	var res SessionResumeResult
	err := c.call(ctx, "session/resume", params, &res)
	return res, err
}

func (c *Client) SessionFork(ctx context.Context, params SessionForkParams) (SessionForkResult, error) {
	var res SessionForkResult
	err := c.call(ctx, "session/fork", params, &res)
	return res, err
}

func (c *Client) SessionRead(ctx context.Context, params SessionReadParams) (SessionReadResult, error) {
	var res SessionReadResult
	err := c.call(ctx, "session/read", params, &res)
	return res, err
}

func (c *Client) SessionStatus(ctx context.Context, sessionID string) (SessionStatusResult, error) {
	var res SessionStatusResult
	err := c.call(ctx, "session/status", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) SessionPrompt(ctx context.Context, params SessionPromptParams) (SessionPromptResult, error) {
	var res SessionPromptResult
	err := c.call(ctx, "session/prompt", params, &res)
	return res, err
}

func (c *Client) SessionCancel(ctx context.Context, params SessionCancelParams) (SessionCancelResult, error) {
	var res SessionCancelResult
	err := c.call(ctx, "session/cancel", params, &res)
	return res, err
}

func (c *Client) SessionSubscribe(ctx context.Context, params SessionSubscribeParams) (SessionSubscribeResult, error) {
	var res SessionSubscribeResult
	err := c.call(ctx, "session/subscribe", params, &res)
	return res, err
}

func (c *Client) SessionUnsubscribe(ctx context.Context, sessionID string) error {
	return c.call(ctx, "session/unsubscribe", map[string]string{"sessionId": sessionID}, nil)
}

func (c *Client) ModelCatalog(ctx context.Context) (ModelCatalogResult, error) {
	var res ModelCatalogResult
	err := c.call(ctx, "model/catalog", struct{}{}, &res)
	return res, err
}

func (c *Client) ModelSelect(ctx context.Context, params ModelSelectParams) (ModelSelectResult, error) {
	var res ModelSelectResult
	err := c.call(ctx, "model/select", params, &res)
	return res, err
}

func (c *Client) PermissionCatalog(ctx context.Context) (PermissionCatalogResult, error) {
	var res PermissionCatalogResult
	err := c.call(ctx, "permission/catalog", struct{}{}, &res)
	return res, err
}

func (c *Client) PermissionSet(ctx context.Context, sessionID, preset string) (PermissionSetResult, error) {
	var res PermissionSetResult
	err := c.call(ctx, "permission/set", map[string]string{"sessionId": sessionID, "preset": preset}, &res)
	return res, err
}

func (c *Client) PlanGet(ctx context.Context, sessionID string) (PlanStateResult, error) {
	var res PlanStateResult
	err := c.call(ctx, "plan/get", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) PlanSet(ctx context.Context, sessionID string, enabled bool) (PlanStateResult, error) {
	var res PlanStateResult
	err := c.call(ctx, "plan/set", map[string]any{"sessionId": sessionID, "enabled": enabled}, &res)
	return res, err
}

func (c *Client) GoalGet(ctx context.Context, sessionID string) (GoalResult, error) {
	var res GoalResult
	err := c.call(ctx, "goal/get", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) GoalCreate(ctx context.Context, sessionID, objective string, replace bool) (GoalResult, error) {
	var res GoalResult
	err := c.call(ctx, "goal/create", map[string]any{
		"sessionId": sessionID,
		"objective": objective,
		"replace":   replace,
	}, &res)
	return res, err
}

func (c *Client) GoalEdit(ctx context.Context, sessionID, objective string) (GoalResult, error) {
	var res GoalResult
	err := c.call(ctx, "goal/edit", map[string]string{"sessionId": sessionID, "objective": objective}, &res)
	return res, err
}

func (c *Client) GoalPause(ctx context.Context, sessionID string) (GoalResult, error) {
	var res GoalResult
	err := c.call(ctx, "goal/pause", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) GoalResume(ctx context.Context, sessionID string) (GoalResult, error) {
	var res GoalResult
	err := c.call(ctx, "goal/resume", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) GoalClear(ctx context.Context, sessionID string) (GoalClearResult, error) {
	var res GoalClearResult
	err := c.call(ctx, "goal/clear", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) CompactStart(ctx context.Context, sessionID string) (CompactResult, error) {
	var res CompactResult
	err := c.call(ctx, "compact/start", map[string]string{"sessionId": sessionID}, &res)
	return res, err
}

func (c *Client) SkillsList(ctx context.Context, sessionID, cwd string) (SkillsListResult, error) {
	var res SkillsListResult
	err := c.call(ctx, "skills/list", map[string]string{"sessionId": sessionID, "cwd": cwd}, &res)
	return res, err
}

func (c *Client) InteractionReply(ctx context.Context, params InteractionReplyParams) (InteractionReplyResult, error) {
	var res InteractionReplyResult
	err := c.call(ctx, "interaction/reply", params, &res)
	return res, err
}

func (c *Client) UserQuestionAnswer(ctx context.Context, params UserQuestionAnswerParams) (UserQuestionAnswerResult, error) {
	var res UserQuestionAnswerResult
	err := c.call(ctx, "userQuestions/answer", params, &res)
	return res, err
}
