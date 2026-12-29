package feishuapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	conversationapp "feidex/internal/application/conversation"
	"feidex/internal/domain/conversation"
	"feidex/internal/textutil"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"feidex/internal/application/announcement"
	"feidex/internal/config"
	"feidex/internal/runtime"
)

const (
	groupAnnouncementDefaultDebounce    = 2 * time.Second
	groupAnnouncementDefaultMinInterval = 15 * time.Second
	groupAnnouncementRefreshTimeout     = 20 * time.Second
	groupAnnouncementDivider            = "----------------------------------------"
	groupAnnouncementFieldWidth         = 10
	groupAnnouncementCommonChatType     = "group_common"
	groupAnnouncementCommonMarker       = "feidex-status-common-region"
	groupAnnouncementCommonTitle        = "Feidex Group Status"
)

func scheduleGroupAnnouncementStatusRefresh(refresh *runtime.CoalescedRefresh, chatID string) {
	if refresh == nil {
		return
	}
	refresh.Schedule(chatID)
}

func ScheduleGroupAnnouncementStatusRefresh(refresh *runtime.CoalescedRefresh, chatID string) {
	scheduleGroupAnnouncementStatusRefresh(refresh, chatID)
}

type GroupAnnouncementRefreshDependencies struct {
	FrontendID          string
	Feishu              FeishuClient
	Config              *config.Config
	ConfigMu            *sync.RWMutex
	FrontendConfigIndex int
	RuntimeOwner        *runtime.FrontendOwner
	Announcements       announcement.Service
	AnnouncementQuery   announcement.Query
	ConversationQuery   conversationapp.Query
	Team                *TeamService
}

func GroupAnnouncementRefresh(deps GroupAnnouncementRefreshDependencies) func(context.Context, string) error {
	return func(ctx context.Context, chatID string) error {
		return refreshGroupAnnouncementStatusNow(ctx, deps, chatID)
	}
}

// markGroupAnnouncementBotAbsent records that the app is no longer a member of
// chatID. handleBotGroupRemoved calls it from the authoritative bot-removed
// event; the service also sets the same mark when an announcement API replies
// with the platform's "bot is not in the chat" error.
func markGroupAnnouncementBotAbsent(announcements announcement.Service, chatID string) {
	if strings.TrimSpace(chatID) == "" {
		return
	}
	if err := announcements.SetAbsent(chatID, true); err != nil {
		slog.Warn("mark announcement membership absent failed", "chat_id", chatID, "error", err)
	}
}

// clearGroupAnnouncementBotAbsent removes the "no longer a member" mark after
// the bot is added back, so its announcement can be refreshed again.
func clearGroupAnnouncementBotAbsent(announcements announcement.Service, chatID string) {
	if strings.TrimSpace(chatID) == "" {
		return
	}
	if err := announcements.SetAbsent(chatID, false); err != nil {
		slog.Warn("clear announcement membership failed", "chat_id", chatID, "error", err)
	}
}

func scheduleAllGroupAnnouncementStatusRefreshes(refresh *runtime.CoalescedRefresh, query announcement.Query) {
	for _, chatID := range knownGroupAnnouncementChatIDs(query) {
		scheduleGroupAnnouncementStatusRefresh(refresh, chatID)
	}
}

func scheduleStartupGroupAnnouncementRefreshes(refresh *runtime.CoalescedRefresh, query announcement.Query) {
	scheduleAllGroupAnnouncementStatusRefreshes(refresh, query)
}

func refreshGroupAnnouncementStatusNow(ctx context.Context, deps GroupAnnouncementRefreshDependencies, chatID string) error {
	if deps.Feishu == nil {
		return nil
	}
	now := time.Now()
	backend := ""
	if deps.RuntimeOwner != nil {
		backend = deps.RuntimeOwner.Backend()
	}
	view := frontendConfigView{cfg: deps.Config, mu: deps.ConfigMu, backend: backend, frontendConfigIndex: deps.FrontendConfigIndex}
	status, common := buildGroupAnnouncementStatus(
		deps.FrontendID, deps.Feishu, view.configuredBackend(),
		deps.AnnouncementQuery, deps.ConversationQuery, chatID, now,
	), buildGroupAnnouncementCommonStatus(deps.Feishu, deps.Team, chatID, now)
	return deps.Announcements.Refresh(ctx, chatID, status.applicationStatus(), common.applicationStatus())
}
func (s groupAnnouncementStatus) applicationStatus() announcement.Status {
	return announcement.NewStatus(s.marker, s.content, s.stableContent, s.stableHash, s.botOpenID, s.updatedAt)
}

type groupAnnouncementStatus struct {
	marker        string
	content       string
	stableContent string
	stableHash    string
	frontendID    string
	botOpenID     string
	updatedAt     time.Time
}

func buildGroupAnnouncementCommonStatus(client FeishuClient, team *TeamService, chatID string, updatedAt time.Time) groupAnnouncementStatus {
	botOpenID := currentBotOpenID(client)
	stableLines := []string{
		groupAnnouncementCommonTitle,
		groupAnnouncementField("Primary Bot", currentBotDisplayName(client)),
		groupAnnouncementField("Marker", groupAnnouncementCommonMarker),
	}
	stableLines = EnsureTeamAnnouncementLine(stableLines, team, chatID)
	stableContent := strings.Join(stableLines, "\n")
	content := stableContent + "\n" + groupAnnouncementField("Updated", updatedAt.Format(time.RFC3339))
	return groupAnnouncementStatus{
		marker:        groupAnnouncementCommonMarker,
		content:       content,
		stableContent: stableContent,
		stableHash:    hashGroupAnnouncementStableContent(stableContent),
		botOpenID:     botOpenID,
		updatedAt:     updatedAt,
	}
}

func buildGroupAnnouncementStatus(frontend string, client FeishuClient, backend string, announcements announcement.Query, conversations conversationapp.Query, chatID string, updatedAt time.Time) groupAnnouncementStatus {
	frontendID := textutil.FirstNonEmpty(strings.TrimSpace(frontend), config.DefaultFrontendID)
	botOpenID := currentBotOpenID(client)
	botName := groupAnnouncementBotName(client, botOpenID)
	marker := groupAnnouncementMarker(botName, botOpenID)
	stableLines := []string{
		groupAnnouncementDivider,
		groupAnnouncementField("Bot", botName),
		groupAnnouncementField("Machine IP", textutil.FirstNonEmpty(localAnnouncementMachineIP(), "unknown")),
		groupAnnouncementField("Workspace", groupAnnouncementWorkspaceDir(announcements, chatID)),
		groupAnnouncementField("Backend", textutil.FirstNonEmpty(backend, "unset")),
		groupAnnouncementField("Thread", textutil.FirstNonEmpty(groupAnnouncementThreadID(conversations, chatID), "none")),
		groupAnnouncementField("Marker", marker),
	}
	stableContent := strings.Join(stableLines, "\n")
	content := stableContent + "\n" + groupAnnouncementField("Updated", updatedAt.Format(time.RFC3339))
	return groupAnnouncementStatus{
		marker:        marker,
		content:       content,
		stableContent: stableContent,
		stableHash:    hashGroupAnnouncementStableContent(stableContent),
		frontendID:    frontendID,
		botOpenID:     botOpenID,
		updatedAt:     updatedAt,
	}
}

func groupAnnouncementField(key, value string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		key = "Field"
	}
	value = strings.TrimSpace(value)
	if len(key) >= groupAnnouncementFieldWidth {
		return key + ": " + value
	}
	return fmt.Sprintf("%-*s: %s", groupAnnouncementFieldWidth, key, value)
}

func groupAnnouncementMarker(botName, botOpenID string) string {
	nameToken := groupAnnouncementMarkerToken(textutil.FirstNonEmpty(strings.TrimSpace(botName), "bot"))
	idToken := groupAnnouncementMarkerToken(textutil.FirstNonEmpty(strings.TrimSpace(botOpenID), "unknown"))
	return "feidex-status-region:" + textutil.FirstNonEmpty(nameToken, "bot") + ":" + textutil.FirstNonEmpty(idToken, "unknown")
}

func groupAnnouncementMarkerToken(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range value {
		keep := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.'
		if keep {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func groupAnnouncementBotName(client FeishuClient, botOpenID string) string {
	if client != nil {
		if name := strings.TrimSpace(client.BotName()); name != "" {
			return name
		}
	}
	return textutil.FirstNonEmpty(strings.TrimSpace(botOpenID), "unknown")
}

func hashGroupAnnouncementStableContent(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func groupAnnouncementWorkspaceDir(query announcement.Query, chatID string) string {
	return query.WorkspaceDirectory(chatID)
}

func groupAnnouncementThreadID(query conversationapp.Query, chatID string) string {
	if strings.TrimSpace(chatID) == "" {
		return ""
	}
	best := query.LatestGroupSession(chatID, "")
	if best == nil {
		return ""
	}
	return strings.TrimSpace(best.ActiveThreadID)
}

func knownGroupAnnouncementChatIDs(announcementquery announcement.Query) []string {
	return announcementquery.Chats()
}
func sessionMatchesGroupChat(announcementquery announcement.Query, sess *conversation.Session, chatID string) bool {
	return announcementquery.GroupSession(sess, chatID)
}

func localAnnouncementMachineIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			if ipv4 := ip.To4(); ipv4 != nil {
				return ipv4.String()
			}
		}
	}
	return ""
}
