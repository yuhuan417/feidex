package teamhub

import (
	"crypto/rand"
	"encoding/hex"
	"sync"

	teamapp "feidex/internal/application/team"
)

// TokenStore issues stable opaque scope tokens per (chatID, frontendID, sessionKey)
// within the current process lifetime.
type TokenStore struct {
	mu       sync.RWMutex
	byToken  map[string]teamapp.ScopeClaims
	byClaims map[teamapp.ScopeClaims]string
}

func NewTokenStore() *TokenStore {
	return &TokenStore{
		byToken:  make(map[string]teamapp.ScopeClaims),
		byClaims: make(map[teamapp.ScopeClaims]string),
	}
}

func (s *TokenStore) Issue(claims teamapp.ScopeClaims) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.byClaims[claims]; ok {
		return existing
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)
	s.byToken[token] = claims
	s.byClaims[claims] = token
	return token
}

func (s *TokenStore) Resolve(token string) (teamapp.ScopeClaims, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	claims, ok := s.byToken[token]
	return claims, ok
}
