package teamhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

const (
	SocketFileName     = "team.sock"
	PathRoster         = "/v1/roster"
	PathDispatch       = "/v1/dispatch"
	PathStatus         = "/v1/status"
	PathComplete       = "/v1/complete"
	PathCancel         = "/v1/cancel"
	PathApprovalDecide = "/v1/approval/decide"
)

// SocketServer exposes TeamLocalAPI over a mode-0600 Unix domain socket.
type SocketServer struct {
	socketPath string
	service    *teamapp.Service

	mu     sync.Mutex
	server *http.Server
	ln     net.Listener
}

func NewSocketServer(dataDir string, service *teamapp.Service) *SocketServer {
	return &SocketServer{
		socketPath: filepath.Join(strings.TrimSpace(dataDir), SocketFileName),
		service:    service,
	}
}

func (s *SocketServer) SocketPath() string {
	if s == nil {
		return ""
	}
	return s.socketPath
}

func (s *SocketServer) Start(_ context.Context) error {
	if s == nil || strings.TrimSpace(s.socketPath) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
		return err
	}
	_ = os.Remove(s.socketPath)
	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen team socket %s: %w", s.socketPath, err)
	}
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.socketPath)
		return fmt.Errorf("chmod team socket %s: %w", s.socketPath, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(PathRoster, s.withScope(s.handleRoster))
	mux.HandleFunc(PathDispatch, s.withScope(s.handleDispatch))
	mux.HandleFunc(PathStatus, s.withScope(s.handleStatus))
	mux.HandleFunc(PathComplete, s.withScope(s.handleComplete))
	mux.HandleFunc(PathCancel, s.withScope(s.handleCancel))
	mux.HandleFunc(PathApprovalDecide, s.withScope(s.handleApprovalDecide))

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	s.mu.Lock()
	s.ln = ln
	s.server = srv
	s.mu.Unlock()
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (s *SocketServer) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	srv := s.server
	ln := s.ln
	s.server = nil
	s.ln = nil
	s.mu.Unlock()
	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
	} else if ln != nil {
		err = ln.Close()
	}
	_ = os.Remove(s.socketPath)
	return err
}

func (s *SocketServer) withScope(next func(http.ResponseWriter, *http.Request, teamapp.ScopeClaims)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
			return
		}
		if s.service == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "team service unavailable")
			return
		}
		token := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		claims, ok := s.service.ResolveScopeToken(token)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid or expired team scope token")
			return
		}
		next(w, r, claims)
	}
}

func (s *SocketServer) handleRoster(w http.ResponseWriter, _ *http.Request, claims teamapp.ScopeClaims) {
	view, err := s.service.Roster(claims.ChatID, claims.FrontendID)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *SocketServer) handleDispatch(w http.ResponseWriter, r *http.Request, claims teamapp.ScopeClaims) {
	var req teamapp.DispatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.ChatID = claims.ChatID
	req.CallerFrontendID = claims.FrontendID
	resp, err := s.service.Dispatch(r.Context(), req)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *SocketServer) handleStatus(w http.ResponseWriter, r *http.Request, claims teamapp.ScopeClaims) {
	var req struct {
		TaskID string `json:"task_id"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req)
	view, err := s.service.Status(claims.ChatID, claims.FrontendID, req.TaskID)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *SocketServer) handleComplete(w http.ResponseWriter, r *http.Request, claims teamapp.ScopeClaims) {
	var req struct {
		TaskID           string `json:"task_id"`
		ExpectedRevision uint64 `json:"expected_revision"`
		Summary          string `json:"summary"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	task, err := s.service.Complete(r.Context(), claims.ChatID, claims.FrontendID, req.TaskID, req.ExpectedRevision, req.Summary)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *SocketServer) handleCancel(w http.ResponseWriter, r *http.Request, claims teamapp.ScopeClaims) {
	var req struct {
		TaskID string `json:"task_id"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	task, err := s.service.Cancel(r.Context(), claims.ChatID, claims.FrontendID, req.TaskID, req.Reason)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *SocketServer) handleApprovalDecide(w http.ResponseWriter, r *http.Request, claims teamapp.ScopeClaims) {
	var req teamapp.ApprovalDecideRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.ChatID = claims.ChatID
	req.CallerFrontendID = claims.FrontendID
	resp, err := s.service.DecideApproval(r.Context(), req)
	if err != nil {
		writeTeamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeTeamError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	code := "team_error"
	switch {
	case errors.Is(err, domainteam.ErrTeamNotFound), errors.Is(err, domainteam.ErrTaskNotFound), errors.Is(err, domainteam.ErrMemberNotFound), errors.Is(err, domainteam.ErrWorkerNotFound):
		status = http.StatusNotFound
		code = "not_found"
	case errors.Is(err, domainteam.ErrNotLead):
		status = http.StatusForbidden
		code = "forbidden"
	case errors.Is(err, domainteam.ErrConflictRevision), errors.Is(err, domainteam.ErrTaskBusy), errors.Is(err, domainteam.ErrRoundLimitExceeded), errors.Is(err, domainteam.ErrTeamNotActive), errors.Is(err, domainteam.ErrLeadSwitchBusy):
		status = http.StatusConflict
		code = "conflict"
	}
	writeJSONError(w, status, code, err.Error())
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
