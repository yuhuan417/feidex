package feishu

import (
	"testing"

	"feidex/internal/application"
	"feidex/internal/config"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestConvertMessageUsesGroupPolicyAndPreservesMentions(t *testing.T) {
	a := New(config.FeishuConfig{})
	a.botOpenID = "bot-self"
	var captured struct {
		chatID, rootID, parentID string
		text                     string
		mentions                 []string
		any                      bool
		self                     bool
	}
	a.SetGroupMessagePolicy(func(input GroupMessagePolicyInput) bool {
		captured.chatID = input.ChatID
		captured.rootID = input.RootMessageID
		captured.parentID = input.ParentMessageID
		captured.text = input.Text
		captured.mentions = append([]string(nil), input.MentionedOpenIDs...)
		captured.any = input.MentionedAny
		captured.self = input.MentionedSelf
		return true
	})

	messageID := "policy-msg"
	chatID := "chat-1"
	chatType := "group"
	messageType := "text"
	rootID := "root-1"
	parentID := "parent-1"
	userID := "user-1"
	otherBotID := "bot-other"
	otherKey := "@other"
	content := `{"text":"@other hello"}`
	msg := a.convertMessage(&larkim.P2MessageReceiveV1{
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &userID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &messageType,
				RootId:      &rootID,
				ParentId:    &parentID,
				Content:     &content,
				Mentions:    []*larkim.MentionEvent{{Key: &otherKey, Id: &larkim.UserId{OpenId: &otherBotID}}},
			},
		},
	})
	if msg == nil {
		t.Fatal("convertMessage() returned nil")
	}
	if captured.chatID != chatID || captured.rootID != rootID || captured.parentID != parentID || captured.text != "@other hello" || captured.self || !captured.any || len(captured.mentions) != 1 || captured.mentions[0] != otherBotID {
		t.Fatalf("group policy args = %+v", captured)
	}
	if len(msg.MentionedOpenIDs) != 1 || msg.MentionedOpenIDs[0] != otherBotID || !msg.MentionedAny || msg.MentionedSelf {
		t.Fatalf("inbound mention metadata = %+v", msg)
	}
}

func TestConvertMessageNormalizesDefaultedTopLevelRootForGroupPolicy(t *testing.T) {
	a := New(config.FeishuConfig{})
	a.botOpenID = "bot-self"
	var capturedRootID string
	a.SetGroupMessagePolicy(func(input GroupMessagePolicyInput) bool {
		capturedRootID = input.RootMessageID
		return input.ChatID == "chat-1" && input.RootMessageID == "" && input.ParentMessageID == "" && !input.MentionedAny && !input.MentionedSelf && len(input.MentionedOpenIDs) == 0
	})

	messageID := "msg-top"
	chatID := "chat-1"
	chatType := "group"
	messageType := "text"
	userID := "user-1"
	content := `{"text":"/menu"}`
	msg := a.convertMessage(&larkim.P2MessageReceiveV1{
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &userID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &messageType,
				RootId:      &messageID,
				Content:     &content,
			},
		},
	})
	if msg == nil {
		t.Fatal("convertMessage() returned nil")
	}
	if capturedRootID != "" {
		t.Fatalf("group policy root id = %q, want normalized empty top-level root", capturedRootID)
	}
	if msg.RootMessageID != messageID || msg.Text != "/menu" {
		t.Fatalf("inbound message = %+v, want original root preserved and slash text", msg)
	}
}

func TestConvertMessageSynthesizesEmptySelfMentionAsPrimaryCommand(t *testing.T) {
	a := New(config.FeishuConfig{})
	a.botOpenID = "bot-self"

	msgType := "text"
	chatType := "group"
	messageID := "msg-empty-at"
	chatID := "chat-empty-at"
	userID := "user-1"
	mentionKey := "@bot"
	content := `{"text":"@bot"}`

	got := a.convertMessage(&larkim.P2MessageReceiveV1{
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &userID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &msgType,
				Content:     &content,
				Mentions:    []*larkim.MentionEvent{{Key: &mentionKey, Id: &larkim.UserId{OpenId: strPtr("bot-self")}}},
			},
		},
	})
	if got == nil {
		t.Fatal("convertMessage() returned nil for empty self mention")
	}
	if got.Text != "/primary on" || !got.MentionedSelf || len(got.MentionedOpenIDs) != 1 || got.MentionedOpenIDs[0] != "bot-self" {
		t.Fatalf("convertMessage(empty self mention) = %+v, want synthesized primary command", got)
	}
}

func TestConvertMessageSynthesizesEmptyOtherBotMentionForGroupPolicy(t *testing.T) {
	a := New(config.FeishuConfig{})
	a.botOpenID = "bot-self"
	var captured GroupMessagePolicyInput
	a.SetGroupMessagePolicy(func(input GroupMessagePolicyInput) bool {
		captured = input
		return input.Text == "/primary on"
	})

	msgType := "text"
	chatType := "group"
	messageID := "msg-empty-other-at"
	chatID := "chat-empty-other-at"
	userID := "user-1"
	mentionKey := "@other-bot"
	otherBotID := "bot-other"
	content := `{"text":"@other-bot"}`

	got := a.convertMessage(&larkim.P2MessageReceiveV1{
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &userID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &msgType,
				Content:     &content,
				Mentions:    []*larkim.MentionEvent{{Key: &mentionKey, Id: &larkim.UserId{OpenId: &otherBotID}}},
			},
		},
	})
	if got == nil {
		t.Fatal("convertMessage() returned nil for empty other-bot mention")
	}
	if got.Text != "/primary on" || got.MentionedSelf || len(got.MentionedOpenIDs) != 1 || got.MentionedOpenIDs[0] != otherBotID {
		t.Fatalf("convertMessage(empty other-bot mention) = %+v, want synthesized primary handoff", got)
	}
	if captured.Text != "/primary on" || captured.MentionedSelf || len(captured.MentionedOpenIDs) != 1 || captured.MentionedOpenIDs[0] != otherBotID {
		t.Fatalf("group policy input(empty other-bot mention) = %+v, want primary handoff", captured)
	}
}

func TestMentionedOpenIDsSortedByTextOrder(t *testing.T) {
	k1, k2 := "@_user_1", "@_user_2"
	id1, id2 := "ou_lead", "ou_worker"
	mentions := []*larkim.MentionEvent{
		// Deliberately reversed compared to appearance in raw text.
		{Key: &k2, Id: &larkim.UserId{OpenId: &id2}},
		{Key: &k1, Id: &larkim.UserId{OpenId: &id1}},
	}
	got := mentionedOpenIDsInText("/team start @_user_1 @_user_2", mentions)
	if len(got) != 2 || got[0] != "ou_lead" || got[1] != "ou_worker" {
		t.Fatalf("mentionedOpenIDsInText() = %v, want [ou_lead ou_worker]", got)
	}
}

func TestMentionsInTextAndConvertMessagePopulateMentions(t *testing.T) {
	a := New(config.FeishuConfig{})
	a.botOpenID = "ou_lead"
	var captured GroupMessagePolicyInput
	a.SetGroupMessagePolicy(func(input GroupMessagePolicyInput) bool {
		captured = input
		return true
	})

	msgType := "text"
	chatType := "group"
	messageID := "msg-team-start"
	chatID := "chat-team"
	userID := "user-1"
	k1, k2 := "@_user_1", "@_user_2"
	id1, id2 := "ou_lead", "ou_worker_in_lead"
	u1, u2 := "on_lead", "on_worker"
	n1, n2 := "agy", "dsh"
	content := `{"text":"/team start @_user_1 @_user_2"}`

	got := a.convertMessage(&larkim.P2MessageReceiveV1{
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &userID}},
			Message: &larkim.EventMessage{
				MessageId:   &messageID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &msgType,
				Content:     &content,
				Mentions: []*larkim.MentionEvent{
					// Reversed order to verify stable sorting by text offset.
					{Key: &k2, Name: &n2, Id: &larkim.UserId{OpenId: &id2, UnionId: &u2}},
					{Key: &k1, Name: &n1, Id: &larkim.UserId{OpenId: &id1, UnionId: &u1}},
				},
			},
		},
	})
	if got == nil {
		t.Fatal("convertMessage() returned nil")
	}
	if captured.MessageID != messageID {
		t.Fatalf("captured.MessageID = %q, want %q", captured.MessageID, messageID)
	}
	for _, tc := range []struct {
		label string
		got   []application.Mention
	}{
		{"policy input", captured.Mentions},
		{"inbound message", got.Mentions},
	} {
		if len(tc.got) != 2 {
			t.Fatalf("%s Mentions len = %d, want 2: %+v", tc.label, len(tc.got), tc.got)
		}
		if tc.got[0] != (application.Mention{Key: "@_user_1", OpenID: "ou_lead", UnionID: "on_lead", Name: "agy"}) {
			t.Fatalf("%s Mentions[0] = %+v", tc.label, tc.got[0])
		}
		if tc.got[1] != (application.Mention{Key: "@_user_2", OpenID: "ou_worker_in_lead", UnionID: "on_worker", Name: "dsh"}) {
			t.Fatalf("%s Mentions[1] = %+v", tc.label, tc.got[1])
		}
	}
	if len(got.MentionedOpenIDs) != 2 || got.MentionedOpenIDs[0] != "ou_lead" || got.MentionedOpenIDs[1] != "ou_worker_in_lead" {
		t.Fatalf("MentionedOpenIDs = %v, want [ou_lead ou_worker_in_lead]", got.MentionedOpenIDs)
	}
}
