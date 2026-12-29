package teamhub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

// Client calls TeamLocalAPI over the Unix domain socket.
type Client struct {
	socketPath string
	token      string
	httpClient *http.Client
}

func NewClient(socketPath, token string) *Client {
	sock := strings.TrimSpace(socketPath)
	return &Client{
		socketPath: sock,
		token:      strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", sock)
				},
			},
		},
	}
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	} else {
		body = bytes.NewReader([]byte("{}"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://teamhub"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var errBody struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &errBody) == nil && errBody.Error.Message != "" {
			return fmt.Errorf("%s: %s", errBody.Error.Code, errBody.Error.Message)
		}
		return fmt.Errorf("team hub error (%d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *Client) Roster(ctx context.Context) (teamapp.RosterView, error) {
	var out teamapp.RosterView
	err := c.post(ctx, PathRoster, nil, &out)
	return out, err
}

func (c *Client) Dispatch(ctx context.Context, req teamapp.DispatchRequest) (teamapp.DispatchResponse, error) {
	var out teamapp.DispatchResponse
	err := c.post(ctx, PathDispatch, req, &out)
	return out, err
}

func (c *Client) Status(ctx context.Context, taskID string) (teamapp.StatusView, error) {
	var out teamapp.StatusView
	err := c.post(ctx, PathStatus, map[string]string{"task_id": strings.TrimSpace(taskID)}, &out)
	return out, err
}

func (c *Client) Complete(ctx context.Context, taskID string, expectedRev uint64, summary string) (*domainteam.Task, error) {
	var out domainteam.Task
	err := c.post(ctx, PathComplete, map[string]any{
		"task_id":           strings.TrimSpace(taskID),
		"expected_revision": expectedRev,
		"summary":           summary,
	}, &out)
	return &out, err
}

func (c *Client) Cancel(ctx context.Context, taskID, reason string) (*domainteam.Task, error) {
	var out domainteam.Task
	err := c.post(ctx, PathCancel, map[string]any{
		"task_id": strings.TrimSpace(taskID),
		"reason":  reason,
	}, &out)
	return &out, err
}

func (c *Client) DecideApproval(ctx context.Context, req teamapp.ApprovalDecideRequest) (teamapp.ApprovalDecideResponse, error) {
	var out teamapp.ApprovalDecideResponse
	err := c.post(ctx, PathApprovalDecide, req, &out)
	return out, err
}
