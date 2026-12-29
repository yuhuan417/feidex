// Package teamhub implements the local single-process TeamHub persistence,
// git evidence collector, scope token store, frontend registry, and Unix socket API.
package teamhub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	domainteam "feidex/internal/domain/team"
)

// FileStore persists each group's team snapshot independently under
// <dataDir>/teams/<safeChatID>.json using atomic temp+fsync+rename writes.
type FileStore struct {
	baseDir string
	mu      sync.Mutex
	locks   map[string]*sync.Mutex
}

func NewFileStore(dataDir string) *FileStore {
	return &FileStore{
		baseDir: filepath.Join(strings.TrimSpace(dataDir), "teams"),
		locks:   make(map[string]*sync.Mutex),
	}
}

func (s *FileStore) lockFor(chatID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	mu, ok := s.locks[chatID]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[chatID] = mu
	}
	return mu
}

func (s *FileStore) chatFileName(chatID string) string {
	chatID = strings.TrimSpace(chatID)
	var b strings.Builder
	for _, r := range chatID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	prefix := b.String()
	if prefix == "" {
		prefix = "chat"
	}
	if len(prefix) > 48 {
		prefix = prefix[:48]
	}
	sum := sha256.Sum256([]byte(chatID))
	return prefix + "-" + hex.EncodeToString(sum[:6])
}

func (s *FileStore) snapshotPath(chatID string) string {
	return filepath.Join(s.baseDir, s.chatFileName(chatID)+".json")
}

func (s *FileStore) Load(chatID string) (*domainteam.ChatSnapshot, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return &domainteam.ChatSnapshot{}, nil
	}
	mu := s.lockFor(chatID)
	mu.Lock()
	defer mu.Unlock()
	raw, err := os.ReadFile(s.snapshotPath(chatID))
	if err != nil {
		if os.IsNotExist(err) {
			return &domainteam.ChatSnapshot{}, nil
		}
		return nil, err
	}
	var snap domainteam.ChatSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *FileStore) Save(chatID string, snap *domainteam.ChatSnapshot) error {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return fmt.Errorf("empty chat id")
	}
	mu := s.lockFor(chatID)
	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(s.baseDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	path := s.snapshotPath(chatID)
	tmp, err := os.CreateTemp(s.baseDir, ".team-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func (s *FileStore) ListChatIDs() ([]string, error) {
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.baseDir, entry.Name()))
		if err != nil {
			continue
		}
		var snap domainteam.ChatSnapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			continue
		}
		if snap.Team != nil && strings.TrimSpace(snap.Team.ChatID) != "" {
			ids = append(ids, strings.TrimSpace(snap.Team.ChatID))
		}
	}
	return ids, nil
}

func (s *FileStore) SaveFullOutput(chatID, taskID string, round int, text string) (string, error) {
	dir := filepath.Join(s.baseDir, s.chatFileName(chatID), "outputs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	safeTask := sanitizeToken(taskID)
	path := filepath.Join(dir, fmt.Sprintf("%s-r%d.md", safeTask, round))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func sanitizeToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "task"
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}
