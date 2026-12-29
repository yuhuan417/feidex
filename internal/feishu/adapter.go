package feishu

import (
	"context"
	"encoding/json"
	"feidex/internal/application"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"feidex/internal/config"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	channeltypes "github.com/larksuite/oapi-sdk-go/v3/channel/types"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

// GroupMessagePolicyInput is the app-level context used to decide whether a
// group message should be delivered to this local bot. It carries only
// lightweight message metadata and raw text.
type GroupMessagePolicyInput struct {
	MessageID        string
	ChatID           string
	RootMessageID    string
	ParentMessageID  string
	Text             string
	Mentions         []application.Mention
	MentionedOpenIDs []string
	MentionedAny     bool
	MentionedSelf    bool
	MentionAll       bool
}

// GroupMessagePolicy decides whether a group message should be delivered to
// this local bot.
type GroupMessagePolicy func(GroupMessagePolicyInput) bool

type MessageRecall struct {
	MessageID string
	ChatID    string
}

type MessageReaction struct {
	MessageID string
	ChatID    string
	UserID    string
	EmojiType string
}

// CardAction is the Feishu SDK-facing callback shape. The application layer
// receives a typed copy through application.Values at the adapter boundary.
type CardAction struct {
	ActionValue map[string]any
	FormValue   map[string]any
	UserID      string
	ChatID      string
	MessageID   string
	Name        string
	Option      string
	InputValue  string
	Options     []string
	Checked     bool
}

// BotGroupEvent is a bot membership fact for a group chat. The same shape is
// used for the bot being added to and removed from the chat; the handler that
// receives it decides the meaning.
type BotGroupEvent struct {
	ChatID   string
	ChatName string
}

type Adapter struct {
	cfg                config.FeishuConfig
	clientMu           sync.RWMutex
	client             *lark.Client
	clientFactory      func() *lark.Client
	httpClient         larkcore.HttpClient
	botProfileMu       sync.Mutex
	botProfileLastTry  time.Time
	botOpenID          string
	botName            string
	groupMessagePolicy GroupMessagePolicy
	cancel             context.CancelFunc
	allowSet           map[string]struct{}
	allowAll           bool
	startOnce          sync.Once
	seenMu             sync.Mutex
	seen               map[string]time.Time
	paceMu             sync.Mutex
	createPacer        *requestPacer
	patchPacer         *keyedRequestPacer
	announcementPacer  *requestPacer
	reactionMu         sync.Mutex
	reactions          map[string]string

	onMessage    func(*InboundMessage)
	onCardAction func(*CardAction) (*callback.CardActionTriggerResponse, error)
	onBotAdded   func(*BotGroupEvent)
	onBotRemoved func(*BotGroupEvent)
	onRecall     func(*MessageRecall)
	onReaction   func(*MessageReaction)

	artifactMu              sync.Mutex
	localFileLinkStatePath  string
	localFileLinkProcessCWD string
	artifactStore           *DriveArtifactStore
	localFileLinkRewriter   *DriveLocalFileLinkRewriter

	// channelMu guards the long-connection handles. The connection itself is
	// owned by the SDK (see channel_runtime.go); these references exist for
	// startup wiring and shutdown.
	channelMu     sync.Mutex
	feishuChannel channeltypes.Channel
	wsClient      *larkws.Client

	startErr error
}

const unauthorizedBotMessage = "你没有权限使用这个机器人"

const mergeForwardMaxDepth = 3

// feishuHTTPTimeout bounds how long a Feishu HTTP request may wait for response
// headers instead of hanging. The API client has no whole-exchange deadline so
// long attachment transfers can finish; the websocket bootstrap request is
// small and gets a total deadline as well.
const feishuHTTPTimeout = 20 * time.Second

func newFeishuHTTPTransport() *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	transport.ResponseHeaderTimeout = feishuHTTPTimeout
	return transport
}

var feishuFallbackHTTPClient = &http.Client{
	Transport: newFeishuHTTPTransport(),
	Timeout:   feishuHTTPTimeout,
}

func New(cfg config.FeishuConfig) *Adapter {
	allowSet := map[string]struct{}{}
	allowAll := len(cfg.AllowFrom) == 0
	for _, v := range cfg.AllowFrom {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if v == "*" {
			allowAll = true
		}
		allowSet[v] = struct{}{}
	}
	transport := newFeishuHTTPTransport()
	// The Lark API client keeps long upload/download bodies unbounded but still
	// fails when a connection cannot produce response headers promptly. The
	// websocket client gets a whole-request deadline because its endpoint
	// bootstrap must never wedge the reconnect loop.
	larkHTTPClient := &http.Client{Transport: transport}
	websocketHTTPClient := &http.Client{Transport: transport, Timeout: feishuHTTPTimeout}
	larkClient := newFeishuLarkClient(cfg, larkHTTPClient)
	return &Adapter{
		cfg:           cfg,
		client:        larkClient,
		clientFactory: func() *lark.Client { return newFeishuLarkClient(cfg, larkHTTPClient) },
		httpClient:    websocketHTTPClient,
		allowSet:      allowSet,
		allowAll:      allowAll,
		seen:          map[string]time.Time{},
		reactions:     map[string]string{},
	}
}

func (a *Adapter) SetHandlers(onMessage func(*InboundMessage), onCardAction func(*CardAction) (*callback.CardActionTriggerResponse, error), onRecall func(*MessageRecall), onReaction func(*MessageReaction)) {
	a.onMessage = onMessage
	a.onCardAction = onCardAction
	a.onRecall = onRecall
	a.onReaction = onReaction
}

// SetGroupMessagePolicy installs the optional app-level group trigger filter.
func (a *Adapter) SetGroupMessagePolicy(policy GroupMessagePolicy) {
	if a == nil {
		return
	}
	a.groupMessagePolicy = policy
}

// BotOpenID returns this app bot's OpenID once it has been discovered during startup.
func (a *Adapter) BotOpenID() string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(a.ensureBotProfile("bot_open_id").OpenID)
}

// RefreshBotOpenID fetches this app's current bot OpenID from Feishu before
// returning it. The cached value is used only as a fallback when Feishu is
// temporarily unavailable; it is never read from application state.
func (a *Adapter) RefreshBotOpenID() string {
	if a == nil {
		return ""
	}
	if profile := a.fetchBotProfile(); strings.TrimSpace(profile.OpenID) != "" {
		return strings.TrimSpace(a.storeBotProfile(profile).OpenID)
	}
	return a.BotOpenID()
}

// BotName returns this app bot's Feishu display name once discovered during startup.
func (a *Adapter) BotName() string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(a.ensureBotProfile("bot_name").Name)
}

func (a *Adapter) ensureBotProfile(reason string) botProfile {
	if a == nil {
		return botProfile{}
	}
	profile, shouldFetch := a.cachedBotProfileForFetch()
	if !shouldFetch {
		return profile
	}
	fetched := a.fetchBotProfile()
	profile = a.storeBotProfile(fetched)
	if profile.OpenID == "" || profile.Name == "" {
		slog.Warn("feishu bot profile incomplete",
			"reason", strings.TrimSpace(reason),
			"has_open_id", profile.OpenID != "",
			"has_name", profile.Name != "",
		)
	}
	return profile
}

func (a *Adapter) cachedBotOpenID() string {
	if a == nil {
		return ""
	}
	a.botProfileMu.Lock()
	defer a.botProfileMu.Unlock()
	return strings.TrimSpace(a.botOpenID)
}

func (a *Adapter) cachedBotProfileForFetch() (botProfile, bool) {
	a.botProfileMu.Lock()
	defer a.botProfileMu.Unlock()
	profile := botProfile{
		OpenID: strings.TrimSpace(a.botOpenID),
		Name:   strings.TrimSpace(a.botName),
	}
	if profile.OpenID != "" && profile.Name != "" {
		return profile, false
	}
	if !a.botProfileLastTry.IsZero() && time.Since(a.botProfileLastTry) < 30*time.Second {
		return profile, false
	}
	a.botProfileLastTry = time.Now()
	return profile, true
}

func (a *Adapter) storeBotProfile(profile botProfile) botProfile {
	a.botProfileMu.Lock()
	defer a.botProfileMu.Unlock()
	if strings.TrimSpace(profile.OpenID) != "" {
		a.botOpenID = strings.TrimSpace(profile.OpenID)
	}
	if strings.TrimSpace(profile.Name) != "" {
		a.botName = strings.TrimSpace(profile.Name)
	}
	return botProfile{
		OpenID: strings.TrimSpace(a.botOpenID),
		Name:   strings.TrimSpace(a.botName),
	}
}

func (a *Adapter) SetBotGroupAddedHandler(handler func(*BotGroupEvent)) {
	if a == nil {
		return
	}
	a.onBotAdded = handler
}

// SetBotGroupRemovedHandler installs the handler for the app bot being removed
// from a group chat. The handler owns any binding/config cleanup; the adapter
// only converts the SDK event.
func (a *Adapter) SetBotGroupRemovedHandler(handler func(*BotGroupEvent)) {
	if a == nil {
		return
	}
	a.onBotRemoved = handler
}

func (a *Adapter) Start(ctx context.Context) error {
	a.startOnce.Do(func() {
		a.ensureBotProfile("startup")
		preflightCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := a.validateWSStartup(preflightCtx); err != nil {
			a.startErr = err
			return
		}
		var runCtx context.Context
		runCtx, a.cancel = context.WithCancel(ctx)
		a.startChannelRuntime(runCtx)
	})
	return a.startErr
}

// httpClientOr returns the injected HTTP client, falling back to a bounded
// client for Adapters built as struct literals.
func (a *Adapter) httpClientOr() larkcore.HttpClient {
	if a != nil && a.httpClient != nil {
		return a.httpClient
	}
	return feishuFallbackHTTPClient
}

func (a *Adapter) Stop() {
	if a.cancel != nil {
		a.cancel()
	}
	a.stopChannelRuntime()
}

func (a *Adapter) handleCardActionEvent(ctx context.Context, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	if a.onCardAction == nil {
		return &callback.CardActionTriggerResponse{}, nil
	}
	cardAction := cardActionFromCallbackEvent(event)
	if !a.allowed(cardAction.UserID) {
		slog.Warn("feishu unauthorized card action",
			"message_id", cardAction.MessageID,
			"chat_id", cardAction.ChatID,
			"user_id", cardAction.UserID,
			"name", cardAction.Name,
		)
		return &callback.CardActionTriggerResponse{
			Toast: &callback.Toast{Type: "warning", Content: unauthorizedBotMessage},
		}, nil
	}
	slog.Debug("feishu card action",
		"name", cardAction.Name,
		"message_id", cardAction.MessageID,
		"chat_id", cardAction.ChatID,
		"user_id", cardAction.UserID,
		"action_value", fmt.Sprintf("%v", cardAction.ActionValue),
		"form_value", fmt.Sprintf("%v", cardAction.FormValue),
	)
	return a.onCardAction(cardAction)
}

func cardActionFromCallbackEvent(event *callback.CardActionTriggerEvent) *CardAction {
	cardAction := &CardAction{
		ActionValue: map[string]any{},
		FormValue:   map[string]any{},
	}
	if event == nil || event.Event == nil {
		return cardAction
	}
	if event.Event.Action != nil {
		cardAction.ActionValue = event.Event.Action.Value
		cardAction.FormValue = event.Event.Action.FormValue
		cardAction.Name = event.Event.Action.Name
		cardAction.Option = event.Event.Action.Option
		cardAction.InputValue = event.Event.Action.InputValue
		cardAction.Options = append([]string(nil), event.Event.Action.Options...)
		cardAction.Checked = event.Event.Action.Checked
	}
	if event.Event.Operator != nil {
		cardAction.UserID = event.Event.Operator.OpenID
	}
	if event.Event.Context != nil {
		cardAction.ChatID = event.Event.Context.OpenChatID
		cardAction.MessageID = event.Event.Context.OpenMessageID
	}
	return cardAction
}

func (a *Adapter) ConfigureLocalFileLinks(statePath, processCWD string) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	a.localFileLinkStatePath = strings.TrimSpace(statePath)
	a.localFileLinkProcessCWD = strings.TrimSpace(processCWD)
	a.artifactStore = nil
	a.localFileLinkRewriter = nil
}

func logWithLevel(level slog.Level, message string, attrs ...any) {
	switch {
	case level <= slog.LevelDebug:
		slog.Debug(message, attrs...)
	case level <= slog.LevelInfo:
		slog.Info(message, attrs...)
	case level <= slog.LevelWarn:
		slog.Warn(message, attrs...)
	default:
		slog.Error(message, attrs...)
	}
}

func logFeishuFailure(message string, err error, code int, apiMsg string, attrs ...any) {
	level := slog.LevelDebug
	if isFeishuAuthOrPermissionFailure(err, apiMsg) {
		level = slog.LevelWarn
	}
	if err != nil {
		attrs = append(attrs, "error", err)
	} else {
		attrs = append(attrs, "code", code, "msg", apiMsg)
	}
	logWithLevel(level, message, attrs...)
}

func isFeishuAuthOrPermissionFailure(err error, apiMsg string) bool {
	text := strings.ToLower(strings.TrimSpace(apiMsg))
	if err != nil {
		if text != "" {
			text += " "
		}
		text += strings.ToLower(err.Error())
	}
	if text == "" {
		return false
	}
	keywords := []string{
		"unauthorized",
		"forbidden",
		"permission",
		"no permission",
		"scope",
		"access denied",
		"auth",
		"token",
		"credential",
		"tenant_access_token",
		"app_access_token",
	}
	for _, keyword := range keywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func (a *Adapter) AddReaction(ctx context.Context, messageID, emojiType string) error {
	messageID = strings.TrimSpace(messageID)
	emojiType = strings.TrimSpace(emojiType)
	if messageID == "" || emojiType == "" {
		return nil
	}
	key := reactionKey(messageID, emojiType)
	a.reactionMu.Lock()
	if a.reactions[key] != "" {
		a.reactionMu.Unlock()
		return nil
	}
	a.reactionMu.Unlock()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message_reaction.create", func(client *lark.Client) (*larkim.CreateMessageReactionResp, error) {
		return client.Im.MessageReaction.Create(ctx, larkim.NewCreateMessageReactionReqBuilder().
			MessageId(messageID).
			Body(larkim.NewCreateMessageReactionReqBodyBuilder().
				ReactionType(larkim.NewEmojiBuilder().EmojiType(emojiType).Build()).
				Build()).
			Build())
	})
	if err != nil {
		logFeishuFailure("feishu reaction failed", err, 0, "", "op", "add", "message_id", messageID, "emoji_type", emojiType)
		return wrapPermissionIssue(err, permissionIssueFromDirectError("im.message_reaction.create", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu reaction failed", nil, resp.Code, resp.Msg, "op", "add", "message_id", messageID, "emoji_type", emojiType)
		return wrapPermissionIssue(
			fmt.Errorf("feishu add reaction failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message_reaction.create", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	reactionID := ""
	if resp.Data != nil && resp.Data.ReactionId != nil {
		reactionID = *resp.Data.ReactionId
	}
	a.reactionMu.Lock()
	a.reactions[key] = reactionID
	a.reactionMu.Unlock()
	return nil
}

func (a *Adapter) RemoveReaction(ctx context.Context, messageID, emojiType string) error {
	messageID = strings.TrimSpace(messageID)
	emojiType = strings.TrimSpace(emojiType)
	if messageID == "" || emojiType == "" {
		return nil
	}
	key := reactionKey(messageID, emojiType)
	a.reactionMu.Lock()
	reactionID := a.reactions[key]
	a.reactionMu.Unlock()
	if reactionID == "" {
		return nil
	}
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message_reaction.delete", func(client *lark.Client) (*larkim.DeleteMessageReactionResp, error) {
		return client.Im.MessageReaction.Delete(ctx, larkim.NewDeleteMessageReactionReqBuilder().
			MessageId(messageID).
			ReactionId(reactionID).
			Build())
	})
	if err != nil {
		logFeishuFailure("feishu reaction failed", err, 0, "", "op", "remove", "message_id", messageID, "emoji_type", emojiType)
		return wrapPermissionIssue(err, permissionIssueFromDirectError("im.message_reaction.delete", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu reaction failed", nil, resp.Code, resp.Msg, "op", "remove", "message_id", messageID, "emoji_type", emojiType)
		return wrapPermissionIssue(
			fmt.Errorf("feishu remove reaction failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message_reaction.delete", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	a.reactionMu.Lock()
	delete(a.reactions, key)
	a.reactionMu.Unlock()
	return nil
}

func (a *Adapter) ReplyText(ctx context.Context, messageID, text string, inThread bool) error {
	content, _ := json.Marshal(map[string]string{"text": text})
	slog.Debug("feishu outbound", "op", "reply", "msg_type", "text", "reply_to", messageID, "in_thread", inThread, "preview", truncateForLog(text, 160), "text_len", len(text))
	_, err := a.replyMessageDetailed(ctx, messageID, "text", string(content), inThread)
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "reply", "msg_type", "text", "reply_to", messageID)
	}
	return err
}

func (a *Adapter) ReplyTextWithID(ctx context.Context, messageID, text string, inThread bool) (string, error) {
	content, _ := json.Marshal(map[string]string{"text": text})
	slog.Debug("feishu outbound", "op", "reply", "msg_type", "text", "reply_to", messageID, "in_thread", inThread, "preview", truncateForLog(text, 160), "text_len", len(text))
	id, err := a.replyMessageDetailed(ctx, messageID, "text", string(content), inThread)
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "reply", "msg_type", "text", "reply_to", messageID)
		return "", err
	}
	slog.Debug("feishu outbound sent", "op", "reply", "msg_type", "text", "reply_to", messageID, "message_id", id)
	return id, nil
}

func (a *Adapter) SendText(ctx context.Context, chatID, text string) error {
	content, _ := json.Marshal(map[string]string{"text": text})
	slog.Debug("feishu outbound", "op", "send", "msg_type", "text", "chat_id", chatID, "preview", truncateForLog(text, 160), "text_len", len(text))
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.CreateMessageV1ReceiveIDTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("text").
			Content(string(content)).
			Build()).
		Build()
	resp, err := a.createMessage(ctx, req)
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "send", "msg_type", "text", "chat_id", chatID)
		return wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.create", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu outbound failed", nil, resp.Code, resp.Msg, "op", "send", "msg_type", "text", "chat_id", chatID)
		return wrapPermissionIssue(
			fmt.Errorf("feishu send failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.create", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	messageID := ""
	if resp.Data != nil && resp.Data.MessageId != nil {
		messageID = *resp.Data.MessageId
	}
	slog.Debug("feishu outbound sent", "op", "send", "msg_type", "text", "chat_id", chatID, "message_id", messageID)
	return nil
}

func (a *Adapter) ReplyLocalFile(ctx context.Context, messageID, path string, inThread bool) error {
	info, err := validateLocalRegularFile(path)
	if err != nil {
		return err
	}
	if isSupportedReplyImage(path, info) {
		return a.ReplyLocalImage(ctx, messageID, path, inThread)
	}
	return a.ReplyLocalAttachment(ctx, messageID, path, inThread)
}

func (a *Adapter) ReplyLocalAttachment(ctx context.Context, messageID, path string, inThread bool) error {
	info, err := validateLocalRegularFile(path)
	if err != nil {
		return err
	}
	return a.replyLocalUploadedFile(ctx, messageID, path, info, "file", inThread)
}

func (a *Adapter) ReplyLocalImage(ctx context.Context, messageID, path string, inThread bool) error {
	if _, err := validateLocalRegularFile(path); err != nil {
		return err
	}
	if !isSupportedReplyImage(path, mustStatLocalFile(path)) {
		return fmt.Errorf("path %q is not a supported Feishu inline image", path)
	}
	return a.replyLocalImage(ctx, messageID, path, inThread)
}

func (a *Adapter) ReplyLocalVideo(ctx context.Context, messageID, path string, inThread bool) error {
	info, err := validateLocalRegularFile(path)
	if err != nil {
		return err
	}
	if info.Size() > 30*1024*1024 {
		return fmt.Errorf("path %q exceeds Feishu 30MB file upload limit", path)
	}
	if strings.ToLower(filepath.Ext(path)) != ".mp4" {
		return fmt.Errorf("path %q must be an .mp4 file for Feishu video messages", path)
	}
	fileKey, err := a.uploadLocalFile(ctx, path, "mp4")
	if err != nil {
		return err
	}
	content, _ := (&larkim.MessageMedia{FileKey: fileKey}).String()
	_, err = a.replyMessageDetailed(ctx, messageID, "media", content, inThread)
	return err
}

func (a *Adapter) ReplyCard(ctx context.Context, messageID string, card map[string]any, inThread bool) (string, error) {
	contentBytes, _ := json.Marshal(card)
	title, preview, buttonCount := summarizeCardForLog(card)
	slog.Debug("feishu outbound", "op", "reply", "msg_type", "interactive", "reply_to", messageID, "in_thread", inThread, "card_title", title, "card_preview", preview, "button_count", buttonCount, "card_size", len(contentBytes))
	req := larkim.NewReplyMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().
			MsgType("interactive").
			Content(string(contentBytes)).
			ReplyInThread(inThread).
			Build()).
		Build()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message.reply", func(client *lark.Client) (*larkim.ReplyMessageResp, error) {
		return client.Im.Message.Reply(ctx, req)
	})
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "reply", "msg_type", "interactive", "reply_to", messageID)
		return "", wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.reply", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu outbound failed", nil, resp.Code, resp.Msg, "op", "reply", "msg_type", "interactive", "reply_to", messageID, "card_title", title)
		return "", wrapPermissionIssue(
			fmt.Errorf("feishu reply card failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.reply", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		slog.Debug("feishu outbound sent", "op", "reply", "msg_type", "interactive", "reply_to", messageID, "message_id", "")
		return "", nil
	}
	slog.Debug("feishu outbound sent", "op", "reply", "msg_type", "interactive", "reply_to", messageID, "message_id", *resp.Data.MessageId, "card_title", title)
	return *resp.Data.MessageId, nil
}

func (a *Adapter) SendCard(ctx context.Context, chatID string, card map[string]any) (string, error) {
	contentBytes, _ := json.Marshal(card)
	title, preview, buttonCount := summarizeCardForLog(card)
	slog.Debug("feishu outbound", "op", "send", "msg_type", "interactive", "chat_id", chatID, "card_title", title, "card_preview", preview, "button_count", buttonCount, "card_size", len(contentBytes))
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.CreateMessageV1ReceiveIDTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chatID).
			MsgType("interactive").
			Content(string(contentBytes)).
			Build()).
		Build()
	resp, err := a.createMessage(ctx, req)
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "send", "msg_type", "interactive", "chat_id", chatID)
		return "", wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.create", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu outbound failed", nil, resp.Code, resp.Msg, "op", "send", "msg_type", "interactive", "chat_id", chatID, "card_title", title)
		return "", wrapPermissionIssue(
			fmt.Errorf("feishu send card failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.create", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		slog.Debug("feishu outbound sent", "op", "send", "msg_type", "interactive", "chat_id", chatID, "message_id", "", "card_title", title)
		return "", nil
	}
	slog.Debug("feishu outbound sent", "op", "send", "msg_type", "interactive", "chat_id", chatID, "message_id", *resp.Data.MessageId, "card_title", title)
	return *resp.Data.MessageId, nil
}

func (a *Adapter) GetGroupBotCount(ctx context.Context, chatID string) (int, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return 0, fmt.Errorf("chat_id is required")
	}
	req := larkim.NewGetChatReqBuilder().ChatId(chatID).Build()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.chat.get", func(client *lark.Client) (*larkim.GetChatResp, error) {
		return client.Im.Chat.Get(ctx, req)
	})
	if err != nil {
		logFeishuFailure("feishu get chat failed", err, 0, "", "op", "get_chat", "chat_id", chatID)
		return 0, wrapPermissionIssue(err, permissionIssueFromDirectError("im.chat.get", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu get chat failed", nil, resp.Code, resp.Msg, "op", "get_chat", "chat_id", chatID)
		return 0, wrapPermissionIssue(
			fmt.Errorf("feishu get chat failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.chat.get", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	if resp.Data == nil || resp.Data.BotCount == nil {
		return 0, fmt.Errorf("feishu get chat %s returned no bot_count", chatID)
	}
	botCount, err := strconv.Atoi(strings.TrimSpace(*resp.Data.BotCount))
	if err != nil {
		return 0, fmt.Errorf("invalid bot_count %q for chat %s", strings.TrimSpace(*resp.Data.BotCount), chatID)
	}
	return botCount, nil
}

func (a *Adapter) PatchCard(ctx context.Context, messageID string, card map[string]any) error {
	contentBytes, _ := json.Marshal(card)
	title, preview, buttonCount := summarizeCardForLog(card)
	slog.Debug("feishu outbound", "op", "patch", "msg_type", "interactive", "message_id", messageID, "card_title", title, "card_preview", preview, "button_count", buttonCount, "card_size", len(contentBytes))
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().
			Content(string(contentBytes)).
			Build()).
		Build()
	resp, err := a.patchMessage(ctx, messageID, req)
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "patch", "msg_type", "interactive", "message_id", messageID)
		return wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.patch", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu outbound failed", nil, resp.Code, resp.Msg, "op", "patch", "msg_type", "interactive", "message_id", messageID, "card_title", title)
		return wrapPermissionIssue(
			fmt.Errorf("feishu patch failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.patch", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	slog.Debug("feishu outbound sent", "op", "patch", "msg_type", "interactive", "message_id", messageID, "card_title", title)
	return nil
}

func (a *Adapter) UrgentApp(ctx context.Context, messageID, userID string) error {
	if a == nil || a.currentClient() == nil {
		return fmt.Errorf("feishu adapter not initialized")
	}
	messageID = strings.TrimSpace(messageID)
	userID = strings.TrimSpace(userID)
	if messageID == "" || userID == "" {
		return fmt.Errorf("urgent_app: message_id and user_id required")
	}
	req := larkim.NewUrgentAppMessageReqBuilder().
		MessageId(messageID).
		UserIdType(larkim.UrgentAppV1UserIDTypeOpenId).
		UrgentReceivers(larkim.NewUrgentReceiversBuilder().
			UserIdList([]string{userID}).
			Build()).
		Build()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message.urgent_app", func(client *lark.Client) (*larkim.UrgentAppMessageResp, error) {
		return client.Im.Message.UrgentApp(ctx, req)
	})
	if err != nil {
		return err
	}
	if !resp.Success() {
		return fmt.Errorf("urgent_app failed code=%d msg=%s", resp.Code, resp.Msg)
	}
	return nil
}

func (a *Adapter) LookupMessageSenderOpenID(ctx context.Context, messageID string) (string, error) {
	msg, err := a.fetchMessageByID(ctx, messageID)
	if err != nil {
		return "", err
	}
	if msg == nil || msg.Sender == nil || msg.Sender.Id == nil {
		return "", nil
	}
	if msg.Sender.SenderType != nil && strings.TrimSpace(*msg.Sender.SenderType) != "" && strings.TrimSpace(*msg.Sender.SenderType) != "user" {
		return "", nil
	}
	if msg.Sender.IdType != nil && strings.TrimSpace(*msg.Sender.IdType) != "" && strings.TrimSpace(*msg.Sender.IdType) != larkim.GetMessageContentV1UserIDTypeOpenId {
		return "", nil
	}
	return strings.TrimSpace(*msg.Sender.Id), nil
}

func (a *Adapter) replyLocalImage(ctx context.Context, messageID, path string, inThread bool) error {
	body, err := larkim.NewCreateImagePathReqBodyBuilder().
		ImageType("message").
		ImagePath(path).
		Build()
	if err != nil {
		return err
	}
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.image.create", func(client *lark.Client) (*larkim.CreateImageResp, error) {
		return client.Im.Image.Create(ctx, larkim.NewCreateImageReqBuilder().
			Body(body).
			Build())
	})
	if err != nil {
		return wrapPermissionIssue(err, permissionIssueFromDirectError("im.image.create", err))
	}
	if !resp.Success() || resp.Data == nil || resp.Data.ImageKey == nil || strings.TrimSpace(*resp.Data.ImageKey) == "" {
		return wrapPermissionIssue(
			fmt.Errorf("feishu image upload failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.image.create", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	content, _ := (&larkim.MessageImage{ImageKey: *resp.Data.ImageKey}).String()
	_, err = a.replyMessageDetailed(ctx, messageID, "image", content, inThread)
	return err
}

func (a *Adapter) replyLocalUploadedFile(ctx context.Context, messageID, path string, info fs.FileInfo, msgType string, inThread bool) error {
	if info.Size() > 30*1024*1024 {
		return fmt.Errorf("path %q exceeds Feishu 30MB file upload limit", path)
	}
	fileKey, err := a.uploadLocalFile(ctx, path, detectUploadFileType(path))
	if err != nil {
		return err
	}
	content, _ := (&larkim.MessageFile{FileKey: fileKey}).String()
	_, err = a.replyMessageDetailed(ctx, messageID, msgType, content, inThread)
	return err
}

func (a *Adapter) uploadLocalFile(ctx context.Context, path, fileType string) (string, error) {
	body, err := larkim.NewCreateFilePathReqBodyBuilder().
		FileType(fileType).
		FileName(filepath.Base(path)).
		FilePath(path).
		Build()
	if err != nil {
		return "", err
	}
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.file.create", func(client *lark.Client) (*larkim.CreateFileResp, error) {
		return client.Im.File.Create(ctx, larkim.NewCreateFileReqBuilder().
			Body(body).
			Build())
	})
	if err != nil {
		return "", wrapPermissionIssue(err, permissionIssueFromDirectError("im.file.create", err))
	}
	if !resp.Success() || resp.Data == nil || resp.Data.FileKey == nil || strings.TrimSpace(*resp.Data.FileKey) == "" {
		return "", wrapPermissionIssue(
			fmt.Errorf("feishu file upload failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.file.create", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	return strings.TrimSpace(*resp.Data.FileKey), nil
}

func (a *Adapter) replyMessageDetailed(ctx context.Context, messageID, msgType, content string, inThread bool) (string, error) {
	slog.Debug("feishu outbound raw", "op", "reply", "msg_type", msgType, "reply_to", messageID, "in_thread", inThread, "content_preview", truncateForLog(content, 200), "content_size", len(content))
	req := larkim.NewReplyMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().
			MsgType(msgType).
			Content(content).
			ReplyInThread(inThread).
			Build()).
		Build()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message.reply", func(client *lark.Client) (*larkim.ReplyMessageResp, error) {
		return client.Im.Message.Reply(ctx, req)
	})
	if err != nil {
		logFeishuFailure("feishu outbound failed", err, 0, "", "op", "reply", "msg_type", msgType, "reply_to", messageID)
		return "", wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.reply", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu outbound failed", nil, resp.Code, resp.Msg, "op", "reply", "msg_type", msgType, "reply_to", messageID)
		return "", wrapPermissionIssue(
			fmt.Errorf("feishu reply failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.reply", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		slog.Debug("feishu outbound sent", "op", "reply", "msg_type", msgType, "reply_to", messageID, "message_id", "")
		return "", nil
	}
	slog.Debug("feishu outbound sent", "op", "reply", "msg_type", msgType, "reply_to", messageID, "message_id", *resp.Data.MessageId)
	return *resp.Data.MessageId, nil
}

func (a *Adapter) DownloadMessageResource(ctx context.Context, messageID string, attachment Attachment, dir string) (string, string, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return "", "", fmt.Errorf("missing message id for message resource download")
	}
	kind := strings.TrimSpace(attachment.Kind)
	if kind != "image" && kind != "file" && kind != "audio" && kind != "media" {
		return "", "", fmt.Errorf("unsupported attachment kind %q", attachment.Kind)
	}
	resourceKey := strings.TrimSpace(attachment.ResourceKey)
	if resourceKey == "" {
		return "", "", fmt.Errorf("missing resource key for message resource download")
	}

	req := larkim.NewGetMessageResourceReqBuilder().
		MessageId(messageID).
		FileKey(resourceKey).
		Type(resourceTypeForAttachment(kind)).
		Build()
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message_resource.get", func(client *lark.Client) (*larkim.GetMessageResourceResp, error) {
		return client.Im.MessageResource.Get(ctx, req)
	})
	if err != nil {
		return "", "", wrapPermissionIssue(err, permissionIssueFromDirectError("im.message_resource.get", err))
	}
	if resp == nil || resp.File == nil {
		if resp != nil {
			return "", "", wrapPermissionIssue(
				fmt.Errorf("feishu resource download failed code=%d msg=%s", resp.Code, resp.Msg),
				permissionIssueFromCodeError("im.message_resource.get", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
			)
		}
		return "", "", fmt.Errorf("feishu resource download returned empty response")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}

	fileName := resolveDownloadedFileName(resp, attachment)
	path := uniqueDownloadPath(dir, fileName)
	f, err := os.Create(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.File); err != nil {
		return "", "", err
	}
	return path, filepath.Base(path), nil
}

func (a *Adapter) SimpleStatusCard(title, color, body string, buttons []Button) map[string]any {
	return SimpleStatusCard(title, color, body, buttons)
}

// SimpleStatusCard is a pure renderer shared by transport adapters.
func SimpleStatusCard(title, color, body string, buttons []Button) map[string]any {
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"wide_screen_mode": true,
			"update_multi":     true,
		},
		"header": map[string]any{
			"title": map[string]any{
				"tag":     "plain_text",
				"content": title,
			},
			"template": color,
		},
		"body": map[string]any{
			"elements": []map[string]any{
				{"tag": "markdown", "content": body},
			},
		},
	}
	if len(buttons) > 0 {
		bodyMap, _ := card["body"].(map[string]any)
		elements, _ := bodyMap["elements"].([]map[string]any)
		elements = append(elements, buildV2ButtonRows(buttons, 1)...)
		bodyMap["elements"] = elements
	}
	return card
}

func buildV2ButtonRows(buttons []Button, rowSize int) []map[string]any {
	if len(buttons) == 0 {
		return nil
	}
	buttons = BackButtonsLast(buttons)
	if rowSize <= 0 {
		rowSize = len(buttons)
	}
	rows := make([]map[string]any, 0, (len(buttons)+rowSize-1)/rowSize)
	for len(buttons) > 0 {
		n := rowSize
		if len(buttons) < n {
			n = len(buttons)
		}
		rows = append(rows, buildV2ButtonRow(buttons[:n]))
		buttons = buttons[n:]
	}
	return rows
}

func buildV2ButtonRow(buttons []Button) map[string]any {
	columns := make([]map[string]any, 0, len(buttons))
	for _, btn := range buttons {
		columns = append(columns, map[string]any{
			"tag":    "column",
			"width":  "weighted",
			"weight": 1,
			"elements": []map[string]any{
				buildV2ButtonElement(btn),
			},
		})
	}
	return map[string]any{
		"tag":                "column_set",
		"horizontal_spacing": "8px",
		"columns":            columns,
	}
}

func buildV2ButtonElement(btn Button) map[string]any {
	btnType := strings.TrimSpace(btn.Type)
	if btnType == "" {
		btnType = "default"
	}
	element := map[string]any{
		"tag":  "button",
		"type": btnType,
		"text": map[string]any{
			"tag":     "plain_text",
			"content": btn.Text,
		},
		"behaviors": []map[string]any{{
			"type":  "callback",
			"value": btn.Value,
		}},
	}
	if strings.TrimSpace(btn.Name) != "" {
		element["name"] = btn.Name
	}
	return element
}

type Button struct {
	Text  string
	Type  string
	Name  string
	Value map[string]any
}

func (a *Adapter) convertMessage(event *larkim.P2MessageReceiveV1) *InboundMessage {
	if event == nil || event.Event == nil || event.Event.Message == nil || event.Event.Sender == nil {
		return nil
	}
	msg := event.Event.Message
	sender := event.Event.Sender
	if msg.MessageType == nil {
		return nil
	}
	messageType := strings.TrimSpace(*msg.MessageType)
	userID := ""
	if sender.SenderId != nil && sender.SenderId.OpenId != nil {
		userID = *sender.SenderId.OpenId
	}
	if !a.allowed(userID) {
		return nil
	}
	messageID := stringValue(msg.MessageId)
	chatID := stringValue(msg.ChatId)
	chatType := stringValue(msg.ChatType)
	rootMessageID := stringValue(msg.RootId)
	parentMessageID := stringValue(msg.ParentId)
	policyRootMessageID := groupPolicyRootMessageID(messageID, rootMessageID, parentMessageID)
	selfOpenID := a.cachedBotOpenID()
	mentionedSelf := selfOpenID != "" && mentioned(msg.Mentions, selfOpenID)
	rawText := ""
	if messageType == "text" {
		rawText = extractText(msg.Content)
	}
	mentions := mentionsInText(rawText, msg.Mentions)
	mentionedOpenIDs := mentionOpenIDs(mentions)
	mentionedAny := hasMentionEvents(msg.Mentions)
	mentionAll := mentionsAll(msg.Mentions, rawText)
	synthesizedPrimaryCommand := messageType == "text" && mentionOnlyPrimaryOnCommand(rawText, msg.Mentions, mentionedOpenIDs)
	effectiveText := rawText
	if synthesizedPrimaryCommand {
		effectiveText = "/primary on"
	}
	// All group messages are converted here and, when configured, routed by the
	// app-level policy. The adapter itself does not apply product routing rules.
	if chatType == "group" {
		if a.groupMessagePolicy != nil {
			if !a.groupMessagePolicy(GroupMessagePolicyInput{
				MessageID:        messageID,
				ChatID:           chatID,
				RootMessageID:    policyRootMessageID,
				ParentMessageID:  parentMessageID,
				Text:             effectiveText,
				Mentions:         mentions,
				MentionedOpenIDs: mentionedOpenIDs,
				MentionedAny:     mentionedAny,
				MentionedSelf:    mentionedSelf,
				MentionAll:       mentionAll,
			}) {
				return nil
			}
		}
	}
	out := &InboundMessage{
		UserID:           userID,
		MessageID:        messageID,
		ChatID:           chatID,
		ChatType:         chatType,
		RootMessageID:    rootMessageID,
		ParentMessageID:  parentMessageID,
		Mentions:         mentions,
		MentionedOpenIDs: mentionedOpenIDs,
		MentionedAny:     mentionedAny,
		MentionedSelf:    mentionedSelf,
		MentionAll:       mentionAll,
	}
	if out.MessageID != "" && a.duplicate(out.MessageID) {
		slog.Debug("feishu duplicate message ignored", "message_id", out.MessageID)
		return nil
	}
	if out.RootMessageID == "" && out.MessageID != "" && out.ChatType == "group" {
		out.RootMessageID = out.MessageID
	}
	if msg.ThreadId != nil {
		out.ThreadID = *msg.ThreadId
	}
	if msg.CreateTime != nil {
		out.CreatedAt = parseUnixMillis(*msg.CreateTime)
	}
	var (
		text        string
		attachments []Attachment
	)
	switch messageType {
	case "text":
		text = stripMentionPlaceholders(extractText(msg.Content), msg.Mentions)
		if mentionAll {
			// @所有人 has no mention entry at all, so the strip above cannot see
			// it — it arrives as a bare "@_all" in the text.
			text = stripMentionAllPlaceholder(text)
		}
	case "post":
		var ok bool
		text, attachments, ok = extractPostMessage(msg.Content)
		if !ok {
			return nil
		}
		attachments = attachmentsWithSource(attachments, out.MessageID)
	case "image":
		attachment, ok := extractImageAttachment(msg.Content)
		if !ok {
			slog.Warn("feishu image message missing image key")
			return nil
		}
		attachments = append(attachments, attachmentWithSource(attachment, out.MessageID))
	case "file":
		attachment, ok := extractFileAttachment(msg.Content)
		if !ok {
			slog.Warn("feishu file message missing file key")
			return nil
		}
		attachments = append(attachments, attachmentWithSource(attachment, out.MessageID))
	case "audio":
		attachment, ok := extractAudioAttachment(msg.Content)
		if !ok {
			slog.Warn("feishu audio message missing file key")
			return nil
		}
		attachments = append(attachments, attachmentWithSource(attachment, out.MessageID))
	case "media":
		attachment, ok := extractMediaAttachment(msg.Content)
		if !ok {
			slog.Warn("feishu media message missing file key")
			return nil
		}
		attachments = append(attachments, attachmentWithSource(attachment, out.MessageID))
	case "merge_forward":
		ids, ok := extractMergeForwardMessageIDs(msg.Content)
		if !ok {
			return nil
		}
		out.MergeForwardMessageIDs = ids
	default:
		return nil
	}
	if synthesizedPrimaryCommand {
		slog.Debug("feishu mention-only message synthesized as primary command",
			"app_id", strings.TrimSpace(a.cfg.AppID),
			"message_id", messageID,
			"chat_id", chatID,
			"chat_type", chatType,
			"mentioned_self", mentionedSelf,
			"mention_count", len(mentionedOpenIDs),
			"mentioned_any", mentionedAny,
			"raw_text", rawText,
		)
		text = "/primary on"
	}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 && len(out.MergeForwardMessageIDs) == 0 {
		return nil
	}
	out.Text = text
	out.Attachments = attachments
	return out
}

func groupPolicyRootMessageID(messageID, rootMessageID, parentMessageID string) string {
	messageID = strings.TrimSpace(messageID)
	rootMessageID = strings.TrimSpace(rootMessageID)
	parentMessageID = strings.TrimSpace(parentMessageID)
	if parentMessageID == "" && rootMessageID != "" && rootMessageID == messageID {
		return ""
	}
	return rootMessageID
}

// convertBotGroupRemoved projects the SDK bot-removed event into the stable
// transport-neutral shape the app layer receives. A payload without a chat id
// is not actionable and is dropped.
func (a *Adapter) convertBotGroupRemoved(event *larkim.P2ChatMemberBotDeletedV1) *BotGroupEvent {
	if event == nil || event.Event == nil || event.Event.ChatId == nil {
		return nil
	}
	chatID := strings.TrimSpace(*event.Event.ChatId)
	if chatID == "" {
		return nil
	}
	chatName := ""
	if event.Event.Name != nil {
		chatName = strings.TrimSpace(*event.Event.Name)
	}
	return &BotGroupEvent{ChatID: chatID, ChatName: chatName}
}

// convertChatDisbanded projects the SDK group-disbanded event into the same
// BotGroupEvent shape so disbanded groups clean up their workspace binding and
// announcement membership identically to bot removal.
func (a *Adapter) convertChatDisbanded(event *larkim.P2ChatDisbandedV1) *BotGroupEvent {
	if event == nil || event.Event == nil || event.Event.ChatId == nil {
		return nil
	}
	chatID := strings.TrimSpace(*event.Event.ChatId)
	if chatID == "" {
		return nil
	}
	chatName := ""
	if event.Event.Name != nil {
		chatName = strings.TrimSpace(*event.Event.Name)
	}
	return &BotGroupEvent{ChatID: chatID, ChatName: chatName}
}

func (a *Adapter) convertMessageRecall(event *larkim.P2MessageRecalledV1) *MessageRecall {
	if event == nil || event.Event == nil || event.Event.MessageId == nil {
		return nil
	}
	messageID := strings.TrimSpace(*event.Event.MessageId)
	if messageID == "" {
		return nil
	}
	recall := &MessageRecall{MessageID: messageID}
	if event.Event.ChatId != nil {
		recall.ChatID = strings.TrimSpace(*event.Event.ChatId)
	}
	return recall
}

func (a *Adapter) convertMessageReaction(event *larkim.P2MessageReactionCreatedV1) *MessageReaction {
	if event == nil || event.Event == nil || event.Event.MessageId == nil || event.Event.ReactionType == nil {
		return nil
	}
	if event.Event.OperatorType != nil && strings.TrimSpace(*event.Event.OperatorType) != "" && !strings.EqualFold(strings.TrimSpace(*event.Event.OperatorType), "user") {
		return nil
	}
	messageID := strings.TrimSpace(*event.Event.MessageId)
	emojiType := ""
	if event.Event.ReactionType.EmojiType != nil {
		emojiType = strings.TrimSpace(*event.Event.ReactionType.EmojiType)
	}
	userID := parseReactionUserID(event.Event.UserId)
	if messageID == "" || emojiType == "" {
		return nil
	}
	if !a.allowed(userID) {
		return nil
	}
	reaction := &MessageReaction{
		MessageID: messageID,
		UserID:    userID,
		EmojiType: emojiType,
	}
	return reaction
}

func (a *Adapter) allowed(userID string) bool {
	if a.allowAll {
		return true
	}
	_, ok := a.allowSet[userID]
	return ok
}

func (a *Adapter) duplicate(messageID string) bool {
	a.seenMu.Lock()
	defer a.seenMu.Unlock()
	now := time.Now()
	for id, ts := range a.seen {
		if now.Sub(ts) > 10*time.Minute {
			delete(a.seen, id)
		}
	}
	if _, ok := a.seen[messageID]; ok {
		return true
	}
	a.seen[messageID] = now
	return false
}

func extractText(raw *string) string {
	if raw == nil {
		return ""
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return ""
	}
	return body.Text
}

type postMessageBody struct {
	Title   string               `json:"title"`
	Content [][]postMessageBlock `json:"content"`
}

type postMessageBlock struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserName string `json:"user_name"`
	ImageKey string `json:"image_key"`
}

func extractPostMessage(raw *string) (string, []Attachment, bool) {
	if raw == nil {
		return "", nil, false
	}

	var direct postMessageBody
	if err := json.Unmarshal([]byte(*raw), &direct); err == nil && postMessageBodyNonEmpty(direct) {
		return renderPostMessageBody(direct)
	}

	var localized map[string]postMessageBody
	if err := json.Unmarshal([]byte(*raw), &localized); err != nil {
		return "", nil, false
	}
	for _, body := range localized {
		if !postMessageBodyNonEmpty(body) {
			continue
		}
		return renderPostMessageBody(body)
	}
	return "", nil, false
}

func postMessageBodyNonEmpty(body postMessageBody) bool {
	return strings.TrimSpace(body.Title) != "" || len(body.Content) > 0
}

func renderPostMessageBody(body postMessageBody) (string, []Attachment, bool) {
	lines := make([]string, 0, len(body.Content)+2)
	attachments := make([]Attachment, 0, 4)
	if title := strings.TrimSpace(body.Title); title != "" {
		lines = append(lines, title)
	}
	for _, row := range body.Content {
		var line strings.Builder
		for _, block := range row {
			switch strings.TrimSpace(block.Tag) {
			case "text":
				line.WriteString(block.Text)
			case "a":
				line.WriteString(firstNonEmptyString(strings.TrimSpace(block.Text), strings.TrimSpace(block.Href)))
			case "at":
				name := strings.TrimSpace(block.UserName)
				if name != "" && !strings.HasPrefix(name, "@") {
					name = "@" + name
				}
				line.WriteString(firstNonEmptyString(name, strings.TrimSpace(block.Text)))
			case "img":
				if key := strings.TrimSpace(block.ImageKey); key != "" {
					attachments = append(attachments, Attachment{Kind: "image", ResourceKey: key})
				}
			default:
				if text := strings.TrimSpace(block.Text); text != "" {
					line.WriteString(text)
				}
			}
		}
		if rendered := strings.TrimSpace(line.String()); rendered != "" {
			lines = append(lines, rendered)
		}
	}
	text := strings.TrimSpace(strings.Join(lines, "\n"))
	if text == "" && len(attachments) == 0 {
		return "", nil, false
	}
	return text, attachments, true
}

func attachmentWithSource(attachment Attachment, messageID string) Attachment {
	if strings.TrimSpace(attachment.SourceMessageID) == "" {
		attachment.SourceMessageID = strings.TrimSpace(messageID)
	}
	return attachment
}

func attachmentsWithSource(attachments []Attachment, messageID string) []Attachment {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]Attachment, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, attachmentWithSource(attachment, messageID))
	}
	return out
}

func extractMergeForwardMessageIDs(raw *string) ([]string, bool) {
	if raw == nil {
		return nil, false
	}
	var body struct {
		MessageIDList []string `json:"message_id_list"`
	}
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return nil, false
	}
	ids := make([]string, 0, len(body.MessageIDList))
	for _, id := range body.MessageIDList {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, false
	}
	return ids, true
}

func (a *Adapter) ResolveMergeForward(ctx context.Context, _ string, messageIDs []string) (string, []Attachment, error) {
	text, attachments, err := a.resolveMergeForwardMessages(ctx, messageIDs, 0, map[string]int{})
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		if err != nil {
			return "", nil, err
		}
		return "", nil, fmt.Errorf("merge_forward resolved empty content")
	}
	return text, attachments, err
}

func (a *Adapter) resolveMergeForwardMessages(ctx context.Context, ids []string, depth int, path map[string]int) (string, []Attachment, error) {
	parts := make([]string, 0, len(ids))
	attachments := make([]Attachment, 0, len(ids))
	var firstErr error
	for _, id := range ids {
		text, nestedAttachments, err := a.resolveForwardedMessage(ctx, strings.TrimSpace(id), depth, path)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if strings.TrimSpace(text) != "" {
			parts = append(parts, strings.TrimSpace(text))
		}
		if len(nestedAttachments) > 0 {
			attachments = append(attachments, nestedAttachments...)
		}
	}
	return strings.Join(parts, "\n\n"), attachments, firstErr
}

func (a *Adapter) resolveForwardedMessage(ctx context.Context, messageID string, depth int, path map[string]int) (string, []Attachment, error) {
	if strings.TrimSpace(messageID) == "" {
		return "", nil, nil
	}
	if path[messageID] > 0 {
		return "Forwarded merge message (cycle detected).", nil, nil
	}
	path[messageID]++
	defer func() {
		path[messageID]--
		if path[messageID] <= 0 {
			delete(path, messageID)
		}
	}()

	msg, err := a.fetchMessageByID(ctx, messageID)
	if err != nil {
		return "", nil, err
	}
	if msg == nil {
		return "", nil, fmt.Errorf("feishu get message returned no items for %s", messageID)
	}
	return a.resolveFetchedMessage(ctx, msg, depth, path)
}

func (a *Adapter) fetchMessageByID(ctx context.Context, messageID string) (*larkim.Message, error) {
	if a == nil || a.currentClient() == nil {
		return nil, fmt.Errorf("feishu adapter not initialized")
	}
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return nil, fmt.Errorf("message_id required")
	}
	resp, err := withFeishuTenantTokenRefreshRetry(ctx, a, "im.message.get", func(client *lark.Client) (*larkim.GetMessageResp, error) {
		return client.Im.Message.Get(ctx, larkim.NewGetMessageReqBuilder().
			MessageId(messageID).
			UserIdType(larkim.GetMessageContentV1UserIDTypeOpenId).
			Build())
	})
	if err != nil {
		logFeishuFailure("feishu message get failed", err, 0, "", "message_id", messageID)
		return nil, wrapPermissionIssue(err, permissionIssueFromDirectError("im.message.get", err))
	}
	if !resp.Success() {
		logFeishuFailure("feishu message get failed", nil, resp.Code, resp.Msg, "message_id", messageID)
		return nil, wrapPermissionIssue(
			fmt.Errorf("feishu get message failed code=%d msg=%s", resp.Code, resp.Msg),
			permissionIssueFromCodeError("im.message.get", resp.Code, resp.Msg, &resp.CodeError, resp.ApiResp, nil),
		)
	}
	if resp.Data == nil || len(resp.Data.Items) == 0 || resp.Data.Items[0] == nil {
		return nil, nil
	}
	return resp.Data.Items[0], nil
}

func (a *Adapter) resolveFetchedMessage(ctx context.Context, msg *larkim.Message, depth int, path map[string]int) (string, []Attachment, error) {
	if msg == nil || msg.MsgType == nil {
		return "", nil, nil
	}
	messageID := ""
	if msg.MessageId != nil {
		messageID = strings.TrimSpace(*msg.MessageId)
	}
	content := messageBodyContent(msg.Body)
	switch strings.TrimSpace(*msg.MsgType) {
	case "text":
		return strings.TrimSpace(extractText(content)), nil, nil
	case "post":
		text, attachments, ok := extractPostMessage(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded post message %s", messageID)
		}
		return text, attachmentsWithSource(attachments, messageID), nil
	case "image":
		attachment, ok := extractImageAttachment(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded image message %s", messageID)
		}
		return "", []Attachment{attachmentWithSource(attachment, messageID)}, nil
	case "file":
		attachment, ok := extractFileAttachment(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded file message %s", messageID)
		}
		return "", []Attachment{attachmentWithSource(attachment, messageID)}, nil
	case "audio":
		attachment, ok := extractAudioAttachment(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded audio message %s", messageID)
		}
		return "", []Attachment{attachmentWithSource(attachment, messageID)}, nil
	case "media":
		attachment, ok := extractMediaAttachment(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded media message %s", messageID)
		}
		return "", []Attachment{attachmentWithSource(attachment, messageID)}, nil
	case "merge_forward":
		if depth >= mergeForwardMaxDepth {
			return "Forwarded messages (nested merge depth limit reached).", nil, nil
		}
		ids, ok := extractMergeForwardMessageIDs(content)
		if !ok {
			return "", nil, fmt.Errorf("invalid forwarded merge message %s", messageID)
		}
		return a.resolveMergeForwardMessages(ctx, ids, depth+1, path)
	default:
		return fmt.Sprintf("Forwarded %s message (not expanded).", strings.TrimSpace(*msg.MsgType)), nil, nil
	}
}

func messageBodyContent(body *larkim.MessageBody) *string {
	if body == nil {
		return nil
	}
	return body.Content
}

func parseUnixMillis(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return v / 1000
}

func extractImageAttachment(raw *string) (Attachment, bool) {
	if raw == nil {
		return Attachment{}, false
	}
	var body larkim.MessageImage
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return Attachment{}, false
	}
	if strings.TrimSpace(body.ImageKey) == "" {
		return Attachment{}, false
	}
	return Attachment{Kind: "image", ResourceKey: strings.TrimSpace(body.ImageKey)}, true
}

func extractFileAttachment(raw *string) (Attachment, bool) {
	if raw == nil {
		return Attachment{}, false
	}
	var body larkim.MessageFile
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return Attachment{}, false
	}
	if strings.TrimSpace(body.FileKey) == "" {
		return Attachment{}, false
	}
	return Attachment{Kind: "file", ResourceKey: strings.TrimSpace(body.FileKey)}, true
}

func extractAudioAttachment(raw *string) (Attachment, bool) {
	if raw == nil {
		return Attachment{}, false
	}
	var body larkim.MessageAudio
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return Attachment{}, false
	}
	if strings.TrimSpace(body.FileKey) == "" {
		return Attachment{}, false
	}
	return Attachment{Kind: "audio", ResourceKey: strings.TrimSpace(body.FileKey)}, true
}

func extractMediaAttachment(raw *string) (Attachment, bool) {
	if raw == nil {
		return Attachment{}, false
	}
	var body larkim.MessageMedia
	if err := json.Unmarshal([]byte(*raw), &body); err != nil {
		return Attachment{}, false
	}
	if strings.TrimSpace(body.FileKey) == "" {
		return Attachment{}, false
	}
	return Attachment{Kind: "media", ResourceKey: strings.TrimSpace(body.FileKey)}, true
}

// firstNonEmptyString returns the first value that is not blank after
// trimming, preserving the original (untrimmed) string.
func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// stripMentionPlaceholders removes every mention placeholder from the text.
//
// The platform inserts one placeholder per @-mention — "@_user_1", "@_user_2" —
// and they are client artifacts rather than user content; the addressed
// identities travel separately in MentionedOpenIDs. Stripping only this bot's
// own placeholder (the previous behaviour) left the others behind, so a message
// addressing two bots reached each of them as "@_user_2 /menu": it never entered
// the router's command branch, which requires text starting with "/", and the
// agent saw "@_user_2 hi" instead of "hi".
//
// Note this also removes mentions of other people. The placeholder was
// unreadable to the agent anyway, so the previous text was no more informative,
// but a message that mentions a third party as content — "ask @someone to
// confirm" — now reads "ask to confirm".
func stripMentionPlaceholders(text string, mentions []*larkim.MentionEvent) string {
	for _, mention := range mentions {
		if mention == nil || mention.Key == nil {
			continue
		}
		text = strings.ReplaceAll(text, *mention.Key, "")
	}
	return strings.TrimSpace(text)
}

func mentionOnlyPrimaryOnCommand(text string, mentions []*larkim.MentionEvent, mentionedOpenIDs []string) bool {
	if len(mentionedOpenIDs) != 1 {
		return false
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	for _, mention := range mentions {
		if mention == nil || mention.Key == nil {
			continue
		}
		text = strings.ReplaceAll(text, *mention.Key, "")
	}
	return strings.TrimSpace(text) == ""
}

func mentioned(mentions []*larkim.MentionEvent, botOpenID string) bool {
	for _, mention := range mentions {
		if mention == nil || mention.Id == nil || mention.Id.OpenId == nil {
			continue
		}
		if strings.TrimSpace(*mention.Id.OpenId) == strings.TrimSpace(botOpenID) {
			return true
		}
	}
	return false
}

func mentionedOpenIDsInText(rawText string, mentions []*larkim.MentionEvent) []string {
	return mentionOpenIDs(mentionsInText(rawText, mentions))
}

func mentionsInText(rawText string, mentions []*larkim.MentionEvent) []application.Mention {
	if len(mentions) == 0 {
		return nil
	}
	type indexedMention struct {
		pos     int
		order   int
		mention application.Mention
	}
	items := make([]indexedMention, 0, len(mentions))
	for i, mention := range mentions {
		if mention == nil || mention.Id == nil || mention.Id.OpenId == nil {
			continue
		}
		openID := strings.TrimSpace(*mention.Id.OpenId)
		if openID == "" {
			continue
		}
		key := ""
		if mention.Key != nil {
			key = strings.TrimSpace(*mention.Key)
		}
		unionID := ""
		if mention.Id.UnionId != nil {
			unionID = strings.TrimSpace(*mention.Id.UnionId)
		}
		name := ""
		if mention.Name != nil {
			name = strings.TrimSpace(*mention.Name)
		}
		pos := len(rawText) + i
		if rawText != "" && key != "" {
			if idx := strings.Index(rawText, key); idx >= 0 {
				pos = idx
			}
		}
		items = append(items, indexedMention{
			pos:   pos,
			order: i,
			mention: application.Mention{
				Key:     key,
				OpenID:  openID,
				UnionID: unionID,
				Name:    name,
			},
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].pos != items[j].pos {
			return items[i].pos < items[j].pos
		}
		return items[i].order < items[j].order
	})
	seen := map[string]struct{}{}
	out := make([]application.Mention, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item.mention.OpenID]; ok {
			continue
		}
		seen[item.mention.OpenID] = struct{}{}
		out = append(out, item.mention)
	}
	return out
}

func mentionOpenIDs(mentions []application.Mention) []string {
	if len(mentions) == 0 {
		return nil
	}
	out := make([]string, 0, len(mentions))
	for _, m := range mentions {
		if oid := strings.TrimSpace(m.OpenID); oid != "" {
			out = append(out, oid)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mentionsAll reports whether the message is an "@所有人".
//
// The text is the authoritative signal: measured on a live tenant, an @所有人
// message arrives with an empty mentions[] and the placeholder "@_all" in its
// text. The mention-key check is kept because the SDK's own channel parser also
// looks for it; it is inert against the tenants seen so far.
func mentionsAll(mentions []*larkim.MentionEvent, text string) bool {
	for _, mention := range mentions {
		if mention == nil || mention.Key == nil {
			continue
		}
		switch strings.TrimSpace(*mention.Key) {
		case "@_all", "@all":
			return true
		}
	}
	return strings.Contains(text, "@_all") || strings.Contains(text, "@all")
}

// stripMentionAllPlaceholder removes the client-generated @所有人 placeholder.
// The same markers mentionsAll matches on are removed, so detection and
// stripping stay in step.
func stripMentionAllPlaceholder(text string) string {
	for _, marker := range []string{"@_all", "@all"} {
		text = strings.ReplaceAll(text, marker, "")
	}
	return strings.TrimSpace(text)
}

func hasMentionEvents(mentions []*larkim.MentionEvent) bool {
	for _, mention := range mentions {
		if mention != nil {
			return true
		}
	}
	return false
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func parseReactionUserID(value *larkim.UserId) string {
	if value == nil {
		return ""
	}
	switch {
	case value.OpenId != nil && strings.TrimSpace(*value.OpenId) != "":
		return strings.TrimSpace(*value.OpenId)
	case value.UserId != nil && strings.TrimSpace(*value.UserId) != "":
		return strings.TrimSpace(*value.UserId)
	case value.UnionId != nil && strings.TrimSpace(*value.UnionId) != "":
		return strings.TrimSpace(*value.UnionId)
	default:
		return ""
	}
}

func resolveDownloadedFileName(resp *larkim.GetMessageResourceResp, attachment Attachment) string {
	if resp != nil {
		if fileName := sanitizeDownloadedFileName(resp.FileName); fileName != "" {
			return fileName
		}
	}
	ext := defaultAttachmentExt(attachment.Kind)
	if resp != nil && resp.ApiResp != nil {
		if contentType := strings.TrimSpace(resp.Header.Get("Content-Type")); contentType != "" {
			if exts, err := mime.ExtensionsByType(contentType); err == nil && len(exts) > 0 {
				ext = preferredExtension(contentType, exts)
			}
		}
	}
	return fmt.Sprintf("%s-%s%s", attachment.Kind, sanitizeAttachmentKey(attachment.ResourceKey), ext)
}

func preferredExtension(contentType string, exts []string) string {
	if strings.EqualFold(contentType, "image/jpeg") {
		for _, ext := range exts {
			if ext == ".jpg" || ext == ".jpeg" {
				return ext
			}
		}
	}
	return exts[0]
}

func truncateForLog(text string, limit int) string {
	text = strings.TrimSpace(text)
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return text[:limit] + "..."
}

func summarizeCardForLog(card map[string]any) (title string, preview string, buttonCount int) {
	if card == nil {
		return "", "", 0
	}
	if header, ok := card["header"].(map[string]any); ok {
		if titleObj, ok := header["title"].(map[string]any); ok {
			if content, ok := titleObj["content"].(string); ok {
				title = strings.TrimSpace(content)
			}
		}
	}
	summarizeCardElementsForLog(card["elements"], &preview, &buttonCount)
	if body, ok := card["body"].(map[string]any); ok {
		summarizeCardElementsForLog(body["elements"], &preview, &buttonCount)
	}
	return strings.TrimSpace(title), strings.TrimSpace(preview), buttonCount
}

func summarizeCardElementsForLog(raw any, preview *string, buttonCount *int) {
	elements, ok := raw.([]map[string]any)
	if !ok {
		return
	}
	for _, elem := range elements {
		summarizeCardElementForLog(elem, preview, buttonCount)
	}
}

func summarizeCardElementForLog(elem map[string]any, preview *string, buttonCount *int) {
	tag, _ := elem["tag"].(string)
	switch tag {
	case "markdown":
		if content, ok := elem["content"].(string); ok && strings.TrimSpace(*preview) == "" {
			*preview = truncateForLog(content, 160)
		}
	case "div":
		if text, ok := elem["text"].(map[string]any); ok && strings.TrimSpace(*preview) == "" {
			if content, ok := text["content"].(string); ok {
				*preview = truncateForLog(content, 160)
			}
		}
	case "action":
		if actions, ok := elem["actions"].([]map[string]any); ok {
			*buttonCount += len(actions)
		}
	case "column_set":
		columns, _ := elem["columns"].([]map[string]any)
		for _, column := range columns {
			if columnElems, ok := column["elements"].([]map[string]any); ok {
				for _, child := range columnElems {
					if childTag, _ := child["tag"].(string); childTag == "button" {
						*buttonCount++
						continue
					}
					summarizeCardElementForLog(child, preview, buttonCount)
				}
			}
		}
	}
}

func sanitizeDownloadedFileName(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\x00", ""))
	if name == "" {
		return ""
	}
	name = filepath.Base(name)
	if name == "." || name == string(filepath.Separator) {
		return ""
	}
	return name
}

func uniqueDownloadPath(dir, fileName string) string {
	fileName = sanitizeDownloadedFileName(fileName)
	if fileName == "" {
		fileName = "attachment.bin"
	}
	path := filepath.Join(dir, fileName)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(fileName)
	base := strings.TrimSuffix(fileName, ext)
	if base == "" {
		base = "attachment"
	}
	for i := 2; ; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s-%d%s", base, i, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func defaultAttachmentExt(kind string) string {
	if kind == "image" {
		return ".png"
	}
	if kind == "audio" {
		return ".opus"
	}
	if kind == "media" {
		return ".mp4"
	}
	return ".bin"
}

func resourceTypeForAttachment(kind string) string {
	if kind == "image" {
		return "image"
	}
	return "file"
}

func isSupportedReplyImage(path string, info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 10*1024*1024 {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".tiff", ".tif", ".bmp", ".ico":
		return true
	default:
		return false
	}
}

func validateLocalRegularFile(path string) (fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("path %q is not a regular file", path)
	}
	if info.Size() <= 0 {
		return nil, fmt.Errorf("path %q is empty", path)
	}
	return info, nil
}

func mustStatLocalFile(path string) fs.FileInfo {
	info, _ := os.Stat(path)
	return info
}

func detectUploadFileType(path string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	switch ext {
	case "opus":
		return "opus"
	case "mp4":
		return "mp4"
	case "pdf":
		return "pdf"
	case "doc", "docx":
		return "doc"
	case "xls", "xlsx":
		return "xls"
	case "ppt", "pptx":
		return "ppt"
	default:
		return "stream"
	}
}

func sanitizeAttachmentKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "attachment"
	}
	var b strings.Builder
	b.Grow(len(key))
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "attachment"
	}
	return b.String()
}

func reactionKey(messageID, emojiType string) string {
	return strings.TrimSpace(messageID) + ":" + strings.TrimSpace(emojiType)
}

type botProfile struct {
	OpenID string
	Name   string
}

func (a *Adapter) fetchBotOpenID() string {
	return a.fetchBotProfile().OpenID
}

func (a *Adapter) fetchBotProfile() botProfile {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]string{
		"app_id":     a.cfg.AppID,
		"app_secret": a.cfg.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.OpenBaseURL()+"/open-apis/auth/v3/tenant_access_token/internal", strings.NewReader(string(body)))
	if err != nil {
		return botProfile{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpClientOr().Do(req)
	if err != nil {
		return botProfile{}
	}
	defer resp.Body.Close()
	var tokenResp struct {
		Code              int    `json:"code"`
		TenantAccessToken string `json:"tenant_access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil || tokenResp.Code != 0 || tokenResp.TenantAccessToken == "" {
		return botProfile{}
	}
	infoReq, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.OpenBaseURL()+"/open-apis/bot/v3/info", nil)
	if err != nil {
		return botProfile{}
	}
	infoReq.Header.Set("Authorization", "Bearer "+tokenResp.TenantAccessToken)
	infoResp, err := a.httpClientOr().Do(infoReq)
	if err != nil {
		return botProfile{}
	}
	defer infoResp.Body.Close()
	var info struct {
		Code int `json:"code"`
		Bot  struct {
			OpenID  string `json:"open_id"`
			AppName string `json:"app_name"`
			Name    string `json:"name"`
			BotName string `json:"bot_name"`
		} `json:"bot"`
	}
	if err := json.NewDecoder(infoResp.Body).Decode(&info); err != nil || info.Code != 0 {
		return botProfile{}
	}
	return botProfile{
		OpenID: strings.TrimSpace(info.Bot.OpenID),
		Name:   firstNonEmptyString(info.Bot.AppName, info.Bot.Name, info.Bot.BotName),
	}
}

type InboundMessage = application.InboundMessage
type Attachment = application.Attachment
