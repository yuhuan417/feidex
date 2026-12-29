package teamhub

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"feidex/internal/application"
	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
)

func newTestMentionRegistry(infos ...teamapp.FrontendInfo) *LocalRegistry {
	reg := NewLocalRegistry()
	for _, info := range infos {
		c := info
		reg.Register(FrontendHandle{
			FrontendID: c.FrontendID,
			InfoForChat: func(string) teamapp.FrontendInfo {
				return c
			},
		})
	}
	return reg
}

func TestMentionTrackerCrossAppCorrelationAndAliasReuse(t *testing.T) {
	reg := newTestMentionRegistry(
		teamapp.FrontendInfo{FrontendID: "agy", BotOpenID: "ou_agy_self", DisplayName: "agy", Backend: "agy"},
		teamapp.FrontendInfo{FrontendID: "dsh", BotOpenID: "ou_dsh_self", DisplayName: "dsh", Backend: "dsh"},
	)
	tracker := NewMentionTracker()
	tracker.SetWaitTimeout(150 * time.Millisecond)

	// Sibling (dsh) sees message first and claims @_user_2 as itself.
	tracker.ObserveMessage("om_1", "dsh", "ou_dsh_self", []application.Mention{
		{Key: "@_user_1", OpenID: "ou_agy_in_dsh", Name: "agy"},
		{Key: "@_user_2", OpenID: "ou_dsh_self", Name: "dsh"},
	})
	tracker.ObserveMessage("om_1", "agy", "ou_agy_self", []application.Mention{
		{Key: "@_user_1", OpenID: "ou_agy_self", Name: "agy"},
		{Key: "@_user_2", OpenID: "ou_dsh_in_agy", Name: "dsh"},
	})

	info, err := tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_1", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_dsh_in_agy", Name: "dsh"},
		time.Now().Add(150*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("ResolveMention(om_1) error = %v", err)
	}
	if info.FrontendID != "dsh" {
		t.Fatalf("ResolveMention(om_1) = %q, want dsh", info.FrontendID)
	}

	// Subsequent message with no sibling observation and empty name reuses learned alias.
	info, err = tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_2", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_dsh_in_agy"},
		time.Time{},
	)
	if err != nil {
		t.Fatalf("ResolveMention(alias) error = %v", err)
	}
	if info.FrontendID != "dsh" {
		t.Fatalf("ResolveMention(alias) = %q, want dsh", info.FrontendID)
	}
}

func TestMentionTrackerWaitsForSiblingClaimAndDisambiguatesDuplicateNames(t *testing.T) {
	reg := newTestMentionRegistry(
		teamapp.FrontendInfo{FrontendID: "agy", BotOpenID: "ou_agy_self", DisplayName: "agy", Backend: "agy"},
		teamapp.FrontendInfo{FrontendID: "worker-a", BotOpenID: "ou_wa_self", DisplayName: "helper", Backend: "dsh"},
		teamapp.FrontendInfo{FrontendID: "worker-b", BotOpenID: "ou_wb_self", DisplayName: "helper", Backend: "claude"},
	)
	tracker := NewMentionTracker()

	go func() {
		time.Sleep(30 * time.Millisecond)
		tracker.ObserveMessage("om_wait", "worker-b", "ou_wb_self", []application.Mention{
			{Key: "@_user_1", OpenID: "ou_agy_in_wb", Name: "agy"},
			{Key: "@_user_2", OpenID: "ou_wb_self", Name: "helper"},
		})
	}()

	info, err := tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_wait", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_wb_in_agy", Name: "helper"},
		time.Now().Add(400*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("ResolveMention(wait) error = %v", err)
	}
	if info.FrontendID != "worker-b" {
		t.Fatalf("ResolveMention(wait) = %q, want worker-b", info.FrontendID)
	}
}

func TestMentionTrackerAmbiguousDisplayNameReturnsError(t *testing.T) {
	reg := newTestMentionRegistry(
		teamapp.FrontendInfo{FrontendID: "worker-a", BotOpenID: "ou_wa_self", DisplayName: "helper"},
		teamapp.FrontendInfo{FrontendID: "worker-b", BotOpenID: "ou_wb_self", DisplayName: "helper"},
	)
	tracker := NewMentionTracker()
	_, err := tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_dup", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_unknown", Name: "helper"},
		time.Now().Add(20*time.Millisecond),
	)
	if !errors.Is(err, domainteam.ErrMemberNotFound) {
		t.Fatalf("expected ErrMemberNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "多个本地机器人") || !strings.Contains(err.Error(), "/team 卡片") {
		t.Fatalf("expected ambiguity guidance, got %q", err.Error())
	}
}

func TestMentionTrackerUniqueDisplayNameFallback(t *testing.T) {
	reg := newTestMentionRegistry(
		teamapp.FrontendInfo{FrontendID: "agy", BotOpenID: "ou_agy_self", DisplayName: "agy"},
		teamapp.FrontendInfo{FrontendID: "dsh", BotOpenID: "ou_dsh_self", DisplayName: "DSH Bot"},
	)
	tracker := NewMentionTracker()
	info, err := tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_solo", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_dsh_in_agy", Name: "dsh bot"},
		time.Now().Add(20*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("ResolveMention(fallback name) error = %v", err)
	}
	if info.FrontendID != "dsh" {
		t.Fatalf("ResolveMention(fallback name) = %q, want dsh", info.FrontendID)
	}
}

func TestMentionTrackerUnknownMemberTimesOut(t *testing.T) {
	reg := newTestMentionRegistry(
		teamapp.FrontendInfo{FrontendID: "agy", BotOpenID: "ou_agy_self", DisplayName: "agy"},
		teamapp.FrontendInfo{FrontendID: "dsh", BotOpenID: "ou_dsh_self", DisplayName: "dsh"},
	)
	tracker := NewMentionTracker()
	start := time.Now()
	_, err := tracker.ResolveMention(context.Background(), reg, "oc_1", "agy", "om_none", 1,
		application.Mention{Key: "@_user_2", OpenID: "ou_external", Name: "Alice"},
		time.Now().Add(40*time.Millisecond),
	)
	if !errors.Is(err, domainteam.ErrMemberNotFound) {
		t.Fatalf("expected ErrMemberNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "Alice") || !strings.Contains(err.Error(), "ou_external") || !strings.Contains(err.Error(), "/team 卡片") {
		t.Fatalf("unexpected error text: %q", err.Error())
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("ResolveMention took too long: %v", elapsed)
	}
}
