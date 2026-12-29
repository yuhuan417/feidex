package teamhub

import (
	"context"
	"os"

	teamapp "feidex/internal/application/team"
)

// Hub bundles the shared single-process Agent Team persistence, registry,
// application service, and Unix socket local API server.
type Hub struct {
	Store    *FileStore
	Git      GitCollector
	Tokens   *TokenStore
	Registry *LocalRegistry
	Mentions *MentionTracker
	Service  *teamapp.Service
	Server   *SocketServer
}

func NewHub(dataDir string) *Hub {
	store := NewFileStore(dataDir)
	git := GitCollector{}
	tokens := NewTokenStore()
	registry := NewLocalRegistry()
	mentions := NewMentionTracker()
	svc := teamapp.NewService(store, registry, git, tokens)
	server := NewSocketServer(dataDir, svc)
	binPath, err := os.Executable()
	if err != nil || binPath == "" {
		binPath = "feidex"
	}
	svc.SetCLIConfig(binPath, server.SocketPath())
	return &Hub{
		Store:    store,
		Git:      git,
		Tokens:   tokens,
		Registry: registry,
		Mentions: mentions,
		Service:  svc,
		Server:   server,
	}
}

func (h *Hub) Start(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if err := h.Service.RecoverOnStartup(ctx); err != nil {
		return err
	}
	return h.Server.Start(ctx)
}

func (h *Hub) Stop(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if h.Service != nil {
		h.Service.StopAllApprovalTimers()
	}
	return h.Server.Stop(ctx)
}
