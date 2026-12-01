package agy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"feidex/internal/agyrpc"
	usecase "feidex/internal/application/conversation"
	"feidex/internal/domain/conversation"
	"feidex/internal/domain/workspace"
	"feidex/internal/textutil"
)

type ConversationClient interface {
	ListSessions(ctx context.Context, cwd string, includeAll bool) ([]agyrpc.SessionSummary, error)
	EnsureSession(ctx context.Context, sessionKey string, ws *workspace.Workspace, sessionID, model string) (string, error)
	ResetSession(sessionKey string) error
	Interrupt(ctx context.Context, sessionKey string) error
}

type ConversationGateway struct {
	Client   func() ConversationClient
	Continue func(sessionKey, text string) error
}

func (g ConversationGateway) List(ctx context.Context, ws *workspace.Workspace, all bool) ([]conversation.ThreadEntry, error) {
	client := g.Client()
	if client == nil {
		return nil, fmt.Errorf("agy backend not initialized")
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
		id := strings.TrimSpace(item.SessionID)
		if id == "" {
			continue
		}
		itemCwd := strings.TrimSpace(item.CWD)
		if !all && cwd != "" && !conversation.SameWorkspaceCWD(itemCwd, cwd) {
			continue
		}
		name := strings.TrimSpace(item.Title)
		if name == "" {
			name = "AGY 会话"
		}
		preview := strings.TrimSpace(item.Title)
		if preview == "" {
			preview = id
		}
		var updatedAt int64
		if ts := strings.TrimSpace(item.UpdatedAt); ts != "" {
			if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
				updatedAt = parsed.Unix()
			}
		}
		entries = append(entries, conversation.ThreadEntry{
			ID:        id,
			Name:      name,
			Preview:   preview,
			Cwd:       itemCwd,
			UpdatedAt: updatedAt,
			Source:    "agy-acp",
		})
	}
	conversation.SortThreadsByUpdated(entries)
	return entries, nil
}

func (g ConversationGateway) Start(ctx context.Context, r usecase.Request) (usecase.Thread, error) {
	client := g.Client()
	if client == nil {
		return usecase.Thread{}, fmt.Errorf("agy backend not initialized")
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
		Name:    "AGY",
		Preview: textutil.FirstNonEmpty(wsName, id),
	}, nil
}

func (g ConversationGateway) Resume(ctx context.Context, r usecase.Request) (usecase.Thread, error) {
	client := g.Client()
	if client == nil {
		return usecase.Thread{}, fmt.Errorf("agy backend not initialized")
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
		Name:    textutil.FirstNonEmpty(sel.Name, "AGY"),
		Preview: textutil.FirstNonEmpty(sel.Preview, wsName, id),
	}, nil
}

func (g ConversationGateway) Fork(_ context.Context, _ usecase.Request) (usecase.Thread, error) {
	return usecase.Thread{}, conversation.NewWarning("AGY (ACP) 暂不支持 /fork 派生会话，请使用 /new 新建会话或 /threads 切换已有会话。")
}

func (g ConversationGateway) Interrupt(ctx context.Context, sess *conversation.Session) error {
	client := g.Client()
	if client == nil {
		return fmt.Errorf("agy backend not initialized")
	}
	if sess == nil {
		return fmt.Errorf("missing session")
	}
	return client.Interrupt(ctx, sess.Key)
}

func (g ConversationGateway) Steer(_ context.Context, sess *conversation.Session, text string) error {
	if g.Continue == nil {
		return fmt.Errorf("agy continuation unavailable")
	}
	if sess == nil {
		return fmt.Errorf("missing session")
	}
	return g.Continue(sess.Key, text)
}
