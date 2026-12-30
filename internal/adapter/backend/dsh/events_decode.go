package dsh

import (
	"encoding/json"
	"fmt"
	"strings"

	"feidex/internal/dshrpc"
)

// DecodedTurnStart is the payload of a DSH `turn/start` event.
type DecodedTurnStart struct {
	Turn int `json:"turn"`
}

// DecodedTurnEnd is the payload of a DSH `turn/end` event.
type DecodedTurnEnd struct {
	Turn   int `json:"turn"`
	Reason struct {
		Kind  string `json:"kind"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error,omitempty"`
	} `json:"reason"`
}

// DecodedLLMRetryFailure is the provider or transport failure snapshot on an
// `llm/retry` event.
type DecodedLLMRetryFailure struct {
	Message              string `json:"message"`
	Code                 string `json:"code"`
	Status               int    `json:"status,omitempty"`
	ProviderRetryAfterMs int    `json:"providerRetryAfterMs,omitempty"`
}

// DecodedLLMRetry is the payload of a DSH `llm/retry` event. Normal mode
// carries maxRetries; always mode retries without a finite budget.
type DecodedLLMRetry struct {
	RetryID    string                  `json:"retryId"`
	Turn       int                     `json:"turn"`
	Step       int                     `json:"step"`
	Provider   string                  `json:"provider"`
	Mode       string                  `json:"mode"`
	PolicyKey  string                  `json:"policyKey"`
	Retry      int                     `json:"retry"`
	MaxRetries int                     `json:"maxRetries,omitempty"`
	DelayMs    int                     `json:"delayMs"`
	Failure    *DecodedLLMRetryFailure `json:"failure,omitempty"`
}

// FailureReason returns the most useful human-readable description of the
// failure that scheduled this retry.
func (r DecodedLLMRetry) FailureReason() string {
	if r.Failure == nil {
		return ""
	}
	if msg := strings.TrimSpace(r.Failure.Message); msg != "" {
		return msg
	}
	if code := strings.TrimSpace(r.Failure.Code); code != "" {
		return code
	}
	if r.Failure.Status > 0 {
		return fmt.Sprintf("HTTP %d", r.Failure.Status)
	}
	return ""
}

// DecodedUserMessage is the payload of a DSH `user/message` event.
type DecodedUserMessage struct {
	ID      string `json:"id"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text,omitempty"`
	} `json:"content"`
	Source struct {
		Kind   string `json:"kind"`
		RPCID  string `json:"rpcId,omitempty"`
		CallID string `json:"callId,omitempty"`
		GoalID string `json:"goalId,omitempty"`
		Round  int    `json:"round,omitempty"`
	} `json:"source"`
}

// DecodedAssistantBlock is one block inside a DSH `assistant/message`.
type DecodedAssistantBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// DecodedAssistantUsage holds per-step token accounting from DSH.
type DecodedAssistantUsage struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// DecodedAssistantMessage is the payload of a DSH `assistant/message` event.
type DecodedAssistantMessage struct {
	Turn    int `json:"turn"`
	Step    int `json:"step"`
	Message struct {
		ID      string                  `json:"id"`
		Content []DecodedAssistantBlock `json:"content"`
	} `json:"message"`
	Usage       *DecodedAssistantUsage `json:"usage,omitempty"`
	Interrupted bool                   `json:"interrupted,omitempty"`
}

// DecodedToolCall is the payload of a DSH `tool/call` event.
type DecodedToolCall struct {
	Turn      int    `json:"turn"`
	Step      int    `json:"step"`
	CallID    string `json:"callId"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// DecodedToolResult is the payload of a DSH `tool/result` event.
type DecodedToolResult struct {
	Turn    int `json:"turn"`
	Step    int `json:"step"`
	Message struct {
		ToolCallID string `json:"toolCallId"`
		ToolName   string `json:"toolName"`
		IsError    bool   `json:"isError"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text,omitempty"`
		} `json:"content"`
	} `json:"message"`
	Error *struct {
		Name   string `json:"name"`
		Code   string `json:"code"`
		Reason string `json:"reason,omitempty"`
	} `json:"error,omitempty"`
}

// DecodeTurnStart parses a `turn/start` event.
func DecodeTurnStart(ev dshrpc.SessionEventWire) (DecodedTurnStart, bool) {
	if ev.Type != "turn/start" || len(ev.Data) == 0 {
		return DecodedTurnStart{}, false
	}
	var out DecodedTurnStart
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedTurnStart{}, false
	}
	return out, true
}

// DecodeTurnEnd parses a `turn/end` event.
func DecodeTurnEnd(ev dshrpc.SessionEventWire) (DecodedTurnEnd, bool) {
	if ev.Type != "turn/end" || len(ev.Data) == 0 {
		return DecodedTurnEnd{}, false
	}
	var out DecodedTurnEnd
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedTurnEnd{}, false
	}
	return out, true
}

// DecodeLLMRetry parses an `llm/retry` event.
func DecodeLLMRetry(ev dshrpc.SessionEventWire) (DecodedLLMRetry, bool) {
	if ev.Type != "llm/retry" || len(ev.Data) == 0 {
		return DecodedLLMRetry{}, false
	}
	var out DecodedLLMRetry
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedLLMRetry{}, false
	}
	return out, true
}

// DecodeUserMessage parses a `user/message` event.
func DecodeUserMessage(ev dshrpc.SessionEventWire) (DecodedUserMessage, bool) {
	if ev.Type != "user/message" || len(ev.Data) == 0 {
		return DecodedUserMessage{}, false
	}
	var out DecodedUserMessage
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedUserMessage{}, false
	}
	return out, true
}

// IsExternalTurnTrigger reports whether a DSH user-message source kind can
// begin a turn on its own outside a Feidex submission. These are the trigger
// sources the DSH Web UI presents as notifications that started a reply, so a
// Feishu frontend must adopt the turn to mirror it. Internal context injections
// (time-context, skill-catalog, compact-checkpoint, and so on) are not triggers.
func IsExternalTurnTrigger(kind string) bool {
	switch strings.TrimSpace(kind) {
	case "user", "retry", "goal", "agent-message", "team-message", "subagent-settled",
		"webhook", "schedule", "tool-jobs", "cordis-host-runner":
		return true
	default:
		return false
	}
}

// IsUserVisibleMessage reports whether a DSH user-message source belongs in
// conversation history. It keeps trigger sources and direct question replies
// while dropping internal context injections.
func IsUserVisibleMessage(kind string) bool {
	return IsExternalTurnTrigger(kind) || strings.TrimSpace(kind) == "user-question-reply"
}

// ExtractUserMessageText joins all text content blocks of a user message.
func ExtractUserMessageText(msg DecodedUserMessage) string {
	var parts []string
	for _, block := range msg.Content {
		if block.Type == "text" {
			if t := strings.TrimSpace(block.Text); t != "" {
				parts = append(parts, t)
			}
		} else if block.Type == "image" {
			parts = append(parts, "[图片]")
		} else if block.Type == "file" {
			parts = append(parts, "[文件]")
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// DecodeAssistantMessage parses an `assistant/message` event.
func DecodeAssistantMessage(ev dshrpc.SessionEventWire) (DecodedAssistantMessage, bool) {
	if ev.Type != "assistant/message" || len(ev.Data) == 0 {
		return DecodedAssistantMessage{}, false
	}
	var out DecodedAssistantMessage
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedAssistantMessage{}, false
	}
	return out, true
}

// ExtractAssistantParts separates text, reasoning, and whether any tool calls are present.
func ExtractAssistantParts(msg DecodedAssistantMessage) (text, reasoning string, hasToolCall bool) {
	var textParts, reasonParts []string
	for _, b := range msg.Message.Content {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				textParts = append(textParts, t)
			}
		case "reasoning", "thinking":
			if t := strings.TrimSpace(b.Text); t != "" {
				reasonParts = append(reasonParts, t)
			}
		case "tool-call":
			hasToolCall = true
		}
	}
	return strings.TrimSpace(strings.Join(textParts, "\n\n")), strings.TrimSpace(strings.Join(reasonParts, "\n")), hasToolCall
}

// DecodeToolCall parses a `tool/call` event.
func DecodeToolCall(ev dshrpc.SessionEventWire) (DecodedToolCall, bool) {
	if ev.Type != "tool/call" || len(ev.Data) == 0 {
		return DecodedToolCall{}, false
	}
	var out DecodedToolCall
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedToolCall{}, false
	}
	return out, true
}

// DecodeToolResult parses a `tool/result` event.
func DecodeToolResult(ev dshrpc.SessionEventWire) (DecodedToolResult, bool) {
	if ev.Type != "tool/result" || len(ev.Data) == 0 {
		return DecodedToolResult{}, false
	}
	var out DecodedToolResult
	if err := json.Unmarshal(ev.Data, &out); err != nil {
		return DecodedToolResult{}, false
	}
	return out, true
}

// ExtractToolResultText flattens tool result content blocks to displayable text.
func ExtractToolResultText(res DecodedToolResult) string {
	var parts []string
	for _, block := range res.Message.Content {
		if t := strings.TrimSpace(block.Text); t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) == 0 && res.Error != nil {
		if strings.TrimSpace(res.Error.Reason) != "" {
			parts = append(parts, strings.TrimSpace(res.Error.Reason))
		} else if strings.TrimSpace(res.Error.Code) != "" {
			parts = append(parts, strings.TrimSpace(res.Error.Code))
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// MapTurnEndStatus converts a DSH turn/end reason kind to Feidex canonical turn status.
func MapTurnEndStatus(end DecodedTurnEnd) (status, errText string) {
	switch strings.ToLower(strings.TrimSpace(end.Reason.Kind)) {
	case "completed", "max-tokens":
		return "completed", ""
	case "aborted", "interrupted":
		return "interrupted", ""
	case "blocked":
		return "failed", "Turn blocked"
	case "error":
		if end.Reason.Error != nil {
			if msg := strings.TrimSpace(end.Reason.Error.Message); msg != "" {
				return "failed", msg
			}
			if code := strings.TrimSpace(end.Reason.Error.Code); code != "" {
				return "failed", code
			}
		}
		return "failed", ""
	default:
		return "completed", ""
	}
}
