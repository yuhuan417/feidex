package application

import (
	"testing"

	"feidex/internal/domain/identity"
)

func TestSessionActorKeyUnifiesAllSessionInputs(t *testing.T) {
	const (
		frontend = identity.FrontendID("bot-agy")
		chatID   = "oc_test_chat_1"
		want     = "session:feishu:frontend:bot-agy:chat:oc_test_chat_1"
	)

	cases := []struct {
		name  string
		input Input
	}{
		{
			name: "message_received_by_chat",
			input: MessageReceived{
				Frontend: frontend,
				Chat:     identity.ChatRef{Type: identity.ChatType("group"), ID: chatID},
				Message:  InboundMessage{ChatID: chatID, ChatType: "group"},
			},
		},
		{
			name: "message_received_legacy_session_key",
			input: MessageReceived{
				Frontend: frontend,
				Chat:     identity.ChatRef{Type: identity.ChatType("group"), ID: chatID},
				Message:  InboundMessage{ChatID: chatID, ChatType: "group", SessionKey: "feishu:chat:" + chatID},
			},
		},
		{
			name: "message_recalled",
			input: MessageRecalled{
				Frontend:  frontend,
				ChatID:    chatID,
				MessageID: "om_1",
			},
		},
		{
			name: "message_reacted",
			input: MessageReacted{
				Frontend:  frontend,
				ChatID:    chatID,
				MessageID: "om_1",
				EmojiType: "ThumbsDown",
			},
		},
		{
			name: "card_action_by_chat",
			input: CardActionReceived{
				Frontend: frontend,
				Action:   CardAction{ChatID: chatID},
			},
		},
		{
			name: "card_action_by_session_key",
			input: CardActionReceived{
				Frontend: frontend,
				Action: CardAction{
					ChatID:      chatID,
					ActionValue: ValuesFromMap(map[string]any{"session_key": "feishu:chat:" + chatID}),
				},
			},
		},
		{
			name: "backend_event_canonical_key",
			input: BackendEventReceived{
				Frontend:   frontend,
				SessionKey: identity.SessionKey("feishu:frontend:bot-agy:chat:" + chatID),
			},
		},
		{
			name: "backend_event_legacy_key",
			input: BackendEventReceived{
				Frontend:   frontend,
				SessionKey: identity.SessionKey("feishu:chat:" + chatID),
			},
		},
		{
			name: "retry_timer_fired",
			input: RetryTimerFired{
				Frontend:   frontend,
				SessionKey: identity.SessionKey("feishu:chat:" + chatID),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SessionActorKey(tc.input); got != want {
				t.Fatalf("SessionActorKey(%s) = %q, want %q", tc.name, got, want)
			}
		})
	}
}
