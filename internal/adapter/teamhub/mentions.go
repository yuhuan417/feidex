package teamhub

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"feidex/internal/application"
	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

const (
	defaultMentionTTL         = 5 * time.Minute
	defaultMentionMaxMessages = 512
	defaultMentionWaitTimeout = 800 * time.Millisecond
)

type messageMentionState struct {
	updatedAt time.Time
	selfByKey map[string]string
	selfByIdx map[int]string
	observed  map[string][]application.Mention
	changed   chan struct{}
}

// MentionTracker correlates app-scoped Feishu bot open_ids observed by
// sibling frontends in the same local process for the same message ID.
type MentionTracker struct {
	mu          sync.Mutex
	now         func() time.Time
	ttl         time.Duration
	maxMsgs     int
	waitTimeout time.Duration
	messages    map[string]*messageMentionState
	aliases     map[string]map[string]string
}

func NewMentionTracker() *MentionTracker {
	return &MentionTracker{
		now:         time.Now,
		ttl:         defaultMentionTTL,
		maxMsgs:     defaultMentionMaxMessages,
		waitTimeout: defaultMentionWaitTimeout,
		messages:    make(map[string]*messageMentionState),
		aliases:     make(map[string]map[string]string),
	}
}

func (t *MentionTracker) nowTime() time.Time {
	if t != nil && t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *MentionTracker) WaitTimeout() time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waitTimeout
}

func (t *MentionTracker) SetWaitTimeout(d time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.waitTimeout = d
	t.mu.Unlock()
}

// ObserveMessage records one frontend's view of the mentions on a group message
// and cross-correlates any self-claims against all observers of the same message.
func (t *MentionTracker) ObserveMessage(messageID, observerFrontendID, selfOpenID string, mentions []application.Mention) {
	if t == nil {
		return
	}
	messageID = strings.TrimSpace(messageID)
	observerFrontendID = strings.TrimSpace(observerFrontendID)
	selfOpenID = strings.TrimSpace(selfOpenID)
	if messageID == "" || observerFrontendID == "" || len(mentions) == 0 {
		return
	}

	cloned := make([]application.Mention, len(mentions))
	copy(cloned, mentions)

	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.nowTime()
	state := t.ensureMessageLocked(messageID, now)
	state.updatedAt = now
	state.observed[observerFrontendID] = cloned

	claimed := false
	if selfOpenID != "" {
		for idx, m := range cloned {
			if strings.TrimSpace(m.OpenID) != selfOpenID {
				continue
			}
			if key := strings.TrimSpace(m.Key); key != "" {
				if state.selfByKey[key] != observerFrontendID {
					state.selfByKey[key] = observerFrontendID
					claimed = true
				}
			}
			if state.selfByIdx[idx] != observerFrontendID {
				state.selfByIdx[idx] = observerFrontendID
				claimed = true
			}
			t.setAliasLocked(observerFrontendID, selfOpenID, observerFrontendID)
		}
	}

	for obsID, obsMentions := range state.observed {
		for idx, m := range obsMentions {
			oid := strings.TrimSpace(m.OpenID)
			if oid == "" {
				continue
			}
			target := ""
			if key := strings.TrimSpace(m.Key); key != "" {
				target = state.selfByKey[key]
			}
			if target == "" {
				target = state.selfByIdx[idx]
			}
			if target != "" {
				t.setAliasLocked(obsID, oid, target)
			}
		}
	}

	if claimed {
		close(state.changed)
		state.changed = make(chan struct{})
	}
	t.pruneLocked(now)
}

// ResolveMention resolves an observed Feishu mention to a local frontend using:
// 1. direct bot open_id match,
// 2. learned cross-app alias for (observerFrontendID, mention.OpenID),
// 3. same-message sibling self-claim (optionally waiting until waitDeadline),
// 4. unique display name / frontend ID fallback match.
func (t *MentionTracker) ResolveMention(ctx context.Context, registry *LocalRegistry, chatID, observerFrontendID, messageID string, slotIdx int, mention application.Mention, waitDeadline time.Time) (teamapp.FrontendInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if registry == nil {
		return teamapp.FrontendInfo{}, fmt.Errorf("team frontend registry unavailable")
	}

	oid := strings.TrimSpace(mention.OpenID)
	key := strings.TrimSpace(mention.Key)
	name := strings.TrimSpace(mention.Name)
	observerFrontendID = strings.TrimSpace(observerFrontendID)
	messageID = strings.TrimSpace(messageID)

	if oid != "" {
		if info, ok := registry.LookupByOpenID(chatID, oid); ok {
			return info, nil
		}
	}

	if t != nil && oid != "" && observerFrontendID != "" {
		if fid := t.lookupAlias(observerFrontendID, oid); fid != "" {
			if info, ok := registry.LookupForChat(chatID, fid); ok {
				return info, nil
			}
		}
	}

	if t != nil && messageID != "" {
		for {
			t.mu.Lock()
			state := t.messages[messageID]
			fid := ""
			if state != nil {
				if key != "" {
					fid = state.selfByKey[key]
				}
				if fid == "" {
					fid = state.selfByIdx[slotIdx]
				}
			}
			if fid == "" && oid != "" && observerFrontendID != "" {
				if byObserver := t.aliases[observerFrontendID]; byObserver != nil {
					fid = byObserver[oid]
				}
			}
			if fid != "" {
				if oid != "" && observerFrontendID != "" {
					t.setAliasLocked(observerFrontendID, oid, fid)
				}
				t.mu.Unlock()
				if info, ok := registry.LookupForChat(chatID, fid); ok {
					return info, nil
				}
				break
			}
			var remaining time.Duration
			if !waitDeadline.IsZero() {
				remaining = time.Until(waitDeadline)
			}
			if remaining <= 0 {
				t.mu.Unlock()
				break
			}
			now := t.nowTime()
			state = t.ensureMessageLocked(messageID, now)
			ch := state.changed
			t.pruneLocked(now)
			t.mu.Unlock()

			timer := time.NewTimer(remaining)
			select {
			case <-ch:
				stopTimer(timer)
				continue
			case <-timer.C:
				goto fallback
			case <-ctx.Done():
				stopTimer(timer)
				return teamapp.FrontendInfo{}, ctx.Err()
			}
		}
	}

fallback:
	candidates := registry.ListForChat(chatID)
	if name != "" {
		if info, err, matched := matchUniqueCandidate(name, candidates); matched {
			return info, err
		}
	}

	targetDesc := formatMentionTarget(name, oid)
	return teamapp.FrontendInfo{}, fmt.Errorf("%w: 未在本进程找到被 @ 的成员 %s（可用: %s），请确认机器人已接入同一 feidex 进程或改用 /team 卡片选择", domainteam.ErrMemberNotFound, targetDesc, formatCandidates(candidates))
}

func (t *MentionTracker) lookupAlias(observerFrontendID, seenOpenID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if byObserver := t.aliases[observerFrontendID]; byObserver != nil {
		return byObserver[seenOpenID]
	}
	return ""
}

func (t *MentionTracker) setAliasLocked(observerFrontendID, seenOpenID, targetFrontendID string) {
	if observerFrontendID == "" || seenOpenID == "" || targetFrontendID == "" {
		return
	}
	byObserver := t.aliases[observerFrontendID]
	if byObserver == nil {
		byObserver = make(map[string]string)
		t.aliases[observerFrontendID] = byObserver
	}
	byObserver[seenOpenID] = targetFrontendID
}

func (t *MentionTracker) ensureMessageLocked(messageID string, now time.Time) *messageMentionState {
	state, ok := t.messages[messageID]
	if !ok {
		state = &messageMentionState{
			updatedAt: now,
			selfByKey: make(map[string]string),
			selfByIdx: make(map[int]string),
			observed:  make(map[string][]application.Mention),
			changed:   make(chan struct{}),
		}
		t.messages[messageID] = state
	}
	return state
}

func (t *MentionTracker) pruneLocked(now time.Time) {
	if t.ttl > 0 {
		for id, state := range t.messages {
			if now.Sub(state.updatedAt) > t.ttl {
				delete(t.messages, id)
			}
		}
	}
	if t.maxMsgs <= 0 || len(t.messages) <= t.maxMsgs {
		return
	}
	type msgAge struct {
		id        string
		updatedAt time.Time
	}
	ages := make([]msgAge, 0, len(t.messages))
	for id, state := range t.messages {
		ages = append(ages, msgAge{id: id, updatedAt: state.updatedAt})
	}
	sort.Slice(ages, func(i, j int) bool {
		return ages[i].updatedAt.Before(ages[j].updatedAt)
	})
	excess := len(t.messages) - t.maxMsgs
	for i := 0; i < excess; i++ {
		delete(t.messages, ages[i].id)
	}
}

func matchUniqueCandidate(name string, candidates []teamapp.FrontendInfo) (teamapp.FrontendInfo, error, bool) {
	var exact []teamapp.FrontendInfo
	for _, info := range candidates {
		if strings.TrimSpace(info.DisplayName) == name {
			exact = append(exact, info)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil, true
	}
	if len(exact) > 1 {
		return teamapp.FrontendInfo{}, fmt.Errorf("%w: 被 @ 的名称 %q 对应多个本地机器人 (%s)，请改用 /team 卡片选择", domainteam.ErrMemberNotFound, name, formatCandidates(exact)), true
	}

	var foldDisplay []teamapp.FrontendInfo
	for _, info := range candidates {
		if strings.EqualFold(strings.TrimSpace(info.DisplayName), name) {
			foldDisplay = append(foldDisplay, info)
		}
	}
	if len(foldDisplay) == 1 {
		return foldDisplay[0], nil, true
	}
	if len(foldDisplay) > 1 {
		return teamapp.FrontendInfo{}, fmt.Errorf("%w: 被 @ 的名称 %q 对应多个本地机器人 (%s)，请改用 /team 卡片选择", domainteam.ErrMemberNotFound, name, formatCandidates(foldDisplay)), true
	}

	var foldID []teamapp.FrontendInfo
	for _, info := range candidates {
		if strings.EqualFold(strings.TrimSpace(info.FrontendID), name) {
			foldID = append(foldID, info)
		}
	}
	if len(foldID) == 1 {
		return foldID[0], nil, true
	}
	return teamapp.FrontendInfo{}, nil, false
}

func formatMentionTarget(name, openID string) string {
	switch {
	case name != "" && openID != "":
		return fmt.Sprintf("%s (%s)", name, openID)
	case name != "":
		return name
	case openID != "":
		return openID
	default:
		return "unknown"
	}
}

func formatCandidates(candidates []teamapp.FrontendInfo) string {
	if len(candidates) == 0 {
		return "无"
	}
	labels := make([]string, 0, len(candidates))
	for _, info := range candidates {
		label := strings.TrimSpace(info.DisplayName)
		if label == "" {
			label = strings.TrimSpace(info.FrontendID)
		}
		if fid := strings.TrimSpace(info.FrontendID); fid != "" && label != fid {
			label = fmt.Sprintf("%s(%s)", label, fid)
		}
		labels = append(labels, label)
	}
	return strings.Join(labels, ", ")
}

func stopTimer(timer *time.Timer) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}
