package dsh

import (
	"context"
	"fmt"
	"strings"

	usecase "feidex/internal/application/conversation"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/workspace"
	"feidex/internal/dshrpc"
	"feidex/internal/textutil"
)

// ConversationClient is the narrow client surface required by ConversationGateway.
type ConversationClient interface {
	ListSessions(ctx context.Context, cwd string, includeAll bool) ([]dshrpc.SessionSummary, error)
	EnsureSession(ctx context.Context, sessionKey string, ws *workspace.Workspace, sessionID, model string) (string, error)
	ForkSession(ctx context.Context, sessionKey string, ws *workspace.Workspace, sourceSessionID, model string) (string, error)
	ResetSession(sessionKey string) error
	Interrupt(ctx context.Context, sessionKey string) error
}

// ConversationGateway adapts DSH Web bridge sessions to application/conversation.Gateway.
type ConversationGateway struct {
	Client   func() ConversationClient
	Continue func(sessionKey, text string) error
}

func (g ConversationGateway) List(ctx context.Context, ws *workspace.Workspace, all bool) ([]conversation.ThreadEntry, error) {
	client := g.Client()
	if client == nil {
		return nil, fmt.Errorf("dsh backend not initialized")
	}
	cwd := ""
	if ws != nil {
		cwd = strings.TrimSpace(ws.Cwd)
	}
	items, err := client.ListSessions(ctx, cwd, all)
	if err != nil {
		return nil, err
	}
	entries := make([]conversation.ThreadEntry, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.SessionID) == "" {
			continue
		}
		itemCwd := strings.TrimSpace(item.CWD)
		if !all && cwd != "" && !conversation.SameWorkspaceCWD(itemCwd, cwd) {
			continue
		}
		name := strings.TrimSpace(item.Title)
		if name == "" {
			name = "DSH 会话"
		}
		preview := strings.TrimSpace(item.Title)
		if preview == "" {
			preview = item.SessionID
		}
		entries = append(entries, conversation.ThreadEntry{
			ID:        strings.TrimSpace(item.SessionID),
			Name:      name,
			Preview:   preview,
			Cwd:       itemCwd,
			UpdatedAt: item.UpdatedAt / 1000,
			Source:    "dsh-web",
		})
	}
	conversation.SortThreadsByUpdated(entries)
	return entries, nil
}

func (g ConversationGateway) Start(ctx context.Context, r usecase.Request) (usecase.Thread, error) {
	client := g.Client()
	if client == nil {
		return usecase.Thread{}, fmt.Errorf("dsh backend not initialized")
	}
	_ = client.ResetSession(r.SessionKey)
	id, err := client.EnsureSession(ctx, r.SessionKey, r.Workspace, "", r.Model)
	if err != nil {
		return usecase.Thread{}, err
	}
	wsName := ""
	if r.Workspace != nil {
		wsName = r.Workspace.Name
	}
	return usecase.Thread{
		ID:      id,
		Name:    "DSH",
		Preview: textutil.FirstNonEmpty(wsName, id),
	}, nil
}

func (g ConversationGateway) Resume(ctx context.Context, r usecase.Request) (usecase.Thread, error) {
	client := g.Client()
	if client == nil {
		return usecase.Thread{}, fmt.Errorf("dsh backend not initialized")
	}
	sel := r.Selection
	if strings.TrimSpace(sel.Cwd) != "" && r.Workspace != nil && !conversation.SameWorkspaceCWD(sel.Cwd, r.Workspace.Cwd) {
		return usecase.Thread{}, conversation.NewWarning("该会话不属于当前工作区，请先切换 workspace")
	}
	id, err := client.EnsureSession(ctx, r.SessionKey, r.Workspace, sel.ThreadID, r.Model)
	if err != nil {
		return usecase.Thread{}, err
	}
	wsName := ""
	if r.Workspace != nil {
		wsName = r.Workspace.Name
	}
	return usecase.Thread{
		ID:      id,
		Name:    textutil.FirstNonEmpty(sel.Name, "DSH"),
		Preview: textutil.FirstNonEmpty(sel.Preview, wsName, id),
	}, nil
}

func (g ConversationGateway) Fork(ctx context.Context, r usecase.Request) (usecase.Thread, error) {
	client := g.Client()
	if client == nil {
		return usecase.Thread{}, fmt.Errorf("dsh backend not initialized")
	}
	if r.Session == nil || strings.TrimSpace(r.Session.ActiveThreadID) == "" {
		return usecase.Thread{}, conversation.NewWarning("当前没有可派生的 DSH 会话")
	}
	id, err := client.ForkSession(ctx, r.SessionKey, r.Workspace, r.Session.ActiveThreadID, r.Model)
	if err != nil {
		return usecase.Thread{}, err
	}
	wsName := ""
	if r.Workspace != nil {
		wsName = r.Workspace.Name
	}
	return usecase.Thread{
		ID:      id,
		Name:    textutil.FirstNonEmpty(r.Session.ActiveThreadName, "DSH"),
		Preview: textutil.FirstNonEmpty(r.Session.ActiveThreadPreview, wsName, id),
	}, nil
}

func (g ConversationGateway) Interrupt(ctx context.Context, sess *conversation.Session) error {
	client := g.Client()
	if client == nil {
		return fmt.Errorf("dsh backend not initialized")
	}
	if sess == nil {
		return fmt.Errorf("missing session")
	}
	return client.Interrupt(ctx, sess.Key)
}

func (g ConversationGateway) Steer(_ context.Context, sess *conversation.Session, text string) error {
	if g.Continue == nil {
		return fmt.Errorf("dsh continuation unavailable")
	}
	if sess == nil {
		return fmt.Errorf("missing session")
	}
	return g.Continue(sess.Key, text)
}
