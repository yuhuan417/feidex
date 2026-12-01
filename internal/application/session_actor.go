package application

import (
	"feidex/internal/domain/identity"
	"strings"
)

// SessionActorKey returns the serialization key for an input. All inputs
// targeting the same frontend chat/session resolve to the same canonical
// session actor key so inbound messages, recalls, reactions, card actions,
// retry timers, and backend lifecycle events serialize cleanly without races.
func SessionActorKey(input Input) string {
	const transportPrefix = "transport:"
	switch event := input.(type) {
	case MessageReceived:
		chatID := strings.TrimSpace(event.Chat.ID)
		if chatID == "" {
			chatID = strings.TrimSpace(event.Message.ChatID)
		}
		if key := canonicalActorSessionKey(event.Frontend, event.Message.SessionKey, chatID); key != "" {
			return "session:" + key
		}
		return transportPrefix + string(event.Chat.Type) + ":" + chatID
	case CardActionReceived:
		sessionKey, _ := event.Action.ActionValue.String("session_key")
		if key := canonicalActorSessionKey(event.Frontend, sessionKey, event.Action.ChatID); key != "" {
			return "session:" + key
		}
		return transportPrefix + strings.TrimSpace(event.Action.ChatID)
	case BackendEventReceived:
		if key := canonicalActorSessionKey(event.Frontend, string(event.SessionKey), ""); key != "" {
			return "session:" + key
		}
		return transportPrefix + "backend"
	case RetryTimerFired:
		if key := canonicalActorSessionKey(event.Frontend, string(event.SessionKey), ""); key != "" {
			return "session:" + key
		}
		return transportPrefix + "retry"
	case MessageRecalled:
		if key := canonicalActorSessionKey(event.Frontend, "", event.ChatID); key != "" {
			return "session:" + key
		}
		return transportPrefix + strings.TrimSpace(event.ChatID)
	case MessageReacted:
		if key := canonicalActorSessionKey(event.Frontend, "", event.ChatID); key != "" {
			return "session:" + key
		}
		return transportPrefix + strings.TrimSpace(event.ChatID)
	default:
		return transportPrefix + "unknown"
	}
}

func canonicalActorSessionKey(frontend identity.FrontendID, sessionKey, chatID string) string {
	frontendID := strings.TrimSpace(string(frontend))
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey != "" {
		if canonical := identity.CanonicalSessionKey(frontendID, sessionKey); canonical != "" {
			return canonical
		}
		return sessionKey
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ""
	}
	if frontendID != "" {
		return "feishu:frontend:" + frontendID + ":chat:" + chatID
	}
	return "feishu:chat:" + chatID
}
