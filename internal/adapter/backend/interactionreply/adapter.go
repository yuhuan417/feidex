package interactionreply

import (
	"encoding/json"
	interactionapp "feidex/internal/application/interaction"
	"feidex/internal/domain/interaction"
	"fmt"
	"strings"

	"feidex/internal/adapter/feishu/claudesupport"
	"feidex/internal/adapter/feishu/pendingforms"
	"feidex/internal/dshrpc"
	appruntime "feidex/internal/runtime"
	"feidex/internal/state"
)

// CodexReplyClient is the narrow interface for Codex RPC reply operations.
type CodexReplyClient interface {
	Reply(json.RawMessage, any) error
	ReplyError(json.RawMessage, int, string) error
}

// ClaudeReplyClient is the narrow interface for Claude pending operations.
type ClaudeReplyClient interface {
	ResolveApproval(string, appruntime.ClaudeApprovalResolution) error
	ResolveUserInput(string, map[string]string) error
	CancelPending(string, string) error
}

// DSHReplyClient is the narrow interface for DSH bridge pending operations.
type DSHReplyClient interface {
	ResolveApproval(requestID, outcome string) error
	ResolveUserInput(requestID string, answers []dshrpc.AskUserQuestionAnswerItem) error
	CancelPending(requestID, reason string) error
}

// AGYReplyClient is the narrow interface for AGY ACP pending operations.
type AGYReplyClient interface {
	ResolveApproval(requestID, decision string) error
	ResolveUserInput(requestID string, answers map[string]string) error
	CancelPending(requestID, reason string) error
}

// ---------- Unsupported ----------

type unsupportedAdapter struct {
	backend string
}

// NewUnsupportedAdapter returns a interactionapp.BackendReply that returns errors for all methods.
func NewUnsupportedAdapter(backend string) interactionapp.BackendReply {
	return unsupportedAdapter{backend: strings.TrimSpace(backend)}
}

func (u unsupportedAdapter) Kind() string { return strings.TrimSpace(u.backend) }

func (u unsupportedAdapter) err() error {
	backend := strings.TrimSpace(u.backend)
	if backend == "" {
		return fmt.Errorf("backend not configured")
	}
	return fmt.Errorf("unsupported backend %q", backend)
}

func (u unsupportedAdapter) ReplyApproval(*state.PendingRequest, string, json.RawMessage) error {
	return u.err()
}
func (u unsupportedAdapter) ReplyQuickUserInput(*state.PendingRequest, interaction.ToolUserInputPayload, string, string) (string, error) {
	return "", u.err()
}
func (u unsupportedAdapter) ReplyFormUserInput(*state.PendingRequest, interaction.ToolUserInputPayload, map[string]string) (string, error) {
	return "", u.err()
}
func (u unsupportedAdapter) ReplyTextUserInput(*state.PendingRequest, interaction.ToolUserInputPayload, string) (string, error) {
	return "", u.err()
}
func (u unsupportedAdapter) ReplyElicitationAction(*state.PendingRequest, string) error {
	return u.err()
}
func (u unsupportedAdapter) ReplyElicitationContent(*state.PendingRequest, map[string]any) error {
	return u.err()
}
func (u unsupportedAdapter) ReplyElicitationForm(*state.PendingRequest, interaction.ElicitationFormPayload, string) (string, error) {
	return "", u.err()
}
func (u unsupportedAdapter) ReplyElicitationURL(*state.PendingRequest, string) (string, error) {
	return "", u.err()
}
func (u unsupportedAdapter) CancelPending(*state.PendingRequest) error {
	return u.err()
}

// ---------- Codex ----------

type codexAdapter struct {
	client CodexReplyClient
	kind_  string
}

// NewCodexAdapter returns a interactionapp.BackendReply for the Codex backend.
func NewCodexAdapter(client CodexReplyClient, backendKind string) interactionapp.BackendReply {
	return codexAdapter{client: client, kind_: backendKind}
}

func (c codexAdapter) Kind() string { return c.kind_ }

func (c codexAdapter) ReplyApproval(pending *state.PendingRequest, _ string, replyPayload json.RawMessage) error {
	var value any
	if err := json.Unmarshal(replyPayload, &value); err != nil {
		return err
	}
	return c.client.Reply(pendingRequestIDRaw(pending), value)
}

func (c codexAdapter) ReplyQuickUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, questionID, answer string) (string, error) {
	replyPayload := map[string]any{
		"answers": map[string]any{
			questionID: map[string]any{
				"answers": []string{answer},
			},
		},
	}
	summary := strings.TrimSpace(answer)
	for _, q := range payload.Questions {
		if strings.TrimSpace(q.ID) == strings.TrimSpace(questionID) {
			summary = pendingforms.ToolUserInputSummaryText(q, []string{answer}, q.IsSecret)
			break
		}
	}
	return summary, c.client.Reply(pendingRequestIDRaw(pending), replyPayload)
}

func (c codexAdapter) ReplyFormUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, selections map[string]string) (string, error) {
	replyPayload, summary, err := pendingforms.BuildToolUserInputResponseFromSelections(payload, selections)
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	return summary, c.client.Reply(pendingRequestIDRaw(pending), replyPayload)
}

func (c codexAdapter) ReplyTextUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, text string) (string, error) {
	replyPayload, summary, err := pendingforms.ParseToolUserInputResponse(strings.TrimSpace(text), payload)
	if err != nil {
		return "", err
	}
	return summary, c.client.Reply(pendingRequestIDRaw(pending), replyPayload)
}

func (c codexAdapter) ReplyElicitationAction(pending *state.PendingRequest, action string) error {
	action = strings.TrimSpace(action)
	switch action {
	case "accept", "decline", "cancel":
		return c.client.Reply(pendingRequestIDRaw(pending), map[string]any{"action": action})
	default:
		return fmt.Errorf("unsupported elicitation action %q", action)
	}
}

func (c codexAdapter) ReplyElicitationContent(pending *state.PendingRequest, content map[string]any) error {
	return c.client.Reply(pendingRequestIDRaw(pending), map[string]any{
		"action":  "accept",
		"content": content,
	})
}

func (c codexAdapter) ReplyElicitationForm(pending *state.PendingRequest, payload interaction.ElicitationFormPayload, text string) (string, error) {
	content, summary, err := pendingforms.ParseElicitationFormResponse(strings.TrimSpace(text), payload)
	if err != nil {
		return "", err
	}
	return summary, c.ReplyElicitationContent(pending, content)
}

func (c codexAdapter) ReplyElicitationURL(pending *state.PendingRequest, actionName string) (string, error) {
	decision := "cancel"
	switch strings.TrimSpace(actionName) {
	case "elicitation_url.accept":
		decision = "accept"
	case "elicitation_url.decline":
		decision = "decline"
	}
	return decision, c.ReplyElicitationAction(pending, decision)
}

func (c codexAdapter) CancelPending(pending *state.PendingRequest) error {
	switch pending.Kind {
	case "tool_request_user_input_form":
		return c.client.ReplyError(pendingRequestIDRaw(pending), -32800, "cancelled by user")
	case "mcp_elicitation_form":
		return c.client.Reply(pendingRequestIDRaw(pending), map[string]any{"action": "cancel"})
	default:
		return nil
	}
}

// ---------- Claude ----------

type claudeAdapter struct {
	client ClaudeReplyClient
	kind_  string
}

// NewClaudeAdapter returns a interactionapp.BackendReply for the Claude backend.
func NewClaudeAdapter(client ClaudeReplyClient, backendKind string) interactionapp.BackendReply {
	return claudeAdapter{client: client, kind_: backendKind}
}

func (c claudeAdapter) Kind() string { return c.kind_ }

func (c claudeAdapter) ReplyApproval(pending *state.PendingRequest, actionName string, _ json.RawMessage) error {
	resolution, resolutionWarning := claudesupport.ClaudeApprovalResolutionForAction(actionName)
	if strings.TrimSpace(resolutionWarning) != "" {
		return interactionapp.Warning{Message: resolutionWarning}
	}
	return c.client.ResolveApproval(strings.TrimSpace(pending.ID), resolution)
}

func (c claudeAdapter) ReplyQuickUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, questionID, answer string) (string, error) {
	answers, _, err := claudesupport.ClaudeAnswersFromSelections(payload, map[string]string{
		strings.TrimSpace(questionID): strings.TrimSpace(answer),
	})
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	summary := strings.TrimSpace(answer)
	for _, q := range payload.Questions {
		if strings.TrimSpace(q.ID) == strings.TrimSpace(questionID) {
			summary = pendingforms.ToolUserInputSummaryText(q, []string{answer}, q.IsSecret)
			break
		}
	}
	return summary, c.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (c claudeAdapter) ReplyFormUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, selections map[string]string) (string, error) {
	answers, summary, err := claudesupport.ClaudeAnswersFromSelections(payload, selections)
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	return summary, c.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (c claudeAdapter) ReplyTextUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, text string) (string, error) {
	answers, summary, err := claudesupport.ParseClaudeToolUserInputResponse(strings.TrimSpace(text), payload)
	if err != nil {
		return "", err
	}
	return summary, c.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (claudeAdapter) ReplyElicitationAction(*state.PendingRequest, string) error {
	return fmt.Errorf("claude backend does not support elicitation form replies")
}

func (claudeAdapter) ReplyElicitationContent(*state.PendingRequest, map[string]any) error {
	return fmt.Errorf("claude backend does not support elicitation form replies")
}

func (claudeAdapter) ReplyElicitationForm(*state.PendingRequest, interaction.ElicitationFormPayload, string) (string, error) {
	return "", fmt.Errorf("claude backend does not support elicitation form replies")
}

func (claudeAdapter) ReplyElicitationURL(*state.PendingRequest, string) (string, error) {
	return "", fmt.Errorf("claude backend does not support elicitation url replies")
}

func (c claudeAdapter) CancelPending(pending *state.PendingRequest) error {
	switch pending.Kind {
	case "tool_request_user_input_form", "mcp_elicitation_form", "claude_exit_plan_mode":
		return c.client.CancelPending(strings.TrimSpace(pending.ID), "cancelled by user")
	default:
		return nil
	}
}

// ---------- DSH ----------

type dshAdapter struct {
	client DSHReplyClient
	kind_  string
}

// NewDSHAdapter returns a interactionapp.BackendReply for the DSH backend.
func NewDSHAdapter(client DSHReplyClient, backendKind string) interactionapp.BackendReply {
	return dshAdapter{client: client, kind_: backendKind}
}

func (d dshAdapter) Kind() string { return d.kind_ }

func (d dshAdapter) ReplyApproval(pending *state.PendingRequest, actionName string, _ json.RawMessage) error {
	var outcome string
	switch strings.TrimSpace(actionName) {
	case "approve", "approval.command.accept", "approval.file.accept", "approval.permissions.accept_turn":
		outcome = "allowed-once"
	case "approve_session", "approval.command.accept_session", "approval.file.accept_session", "approval.permissions.accept_session":
		return interactionapp.Warning{Message: "DSH 不支持单工具会话级放行；请点击「允许一次」或通过 `/session permissions` 调整权限预设。"}
	case "decline", "approval.command.decline", "approval.file.decline", "approval.permissions.decline":
		outcome = "rejected"
	case "cancel", "approval.command.cancel", "approval.file.cancel":
		outcome = "cancelled"
	default:
		return fmt.Errorf("unsupported dsh approval action %q", actionName)
	}
	return d.client.ResolveApproval(strings.TrimSpace(pending.ID), outcome)
}

func (d dshAdapter) ReplyQuickUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, questionID, answer string) (string, error) {
	summary := strings.TrimSpace(answer)
	for _, q := range payload.Questions {
		if strings.TrimSpace(q.ID) == strings.TrimSpace(questionID) {
			summary = pendingforms.ToolUserInputSummaryText(q, []string{answer}, q.IsSecret)
			break
		}
	}
	items := buildDSHUserQuestionAnswers(payload, map[string]string{
		strings.TrimSpace(questionID): strings.TrimSpace(answer),
	})
	return summary, d.client.ResolveUserInput(strings.TrimSpace(pending.ID), items)
}

func (d dshAdapter) ReplyFormUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, selections map[string]string) (string, error) {
	answers, summary, err := claudesupport.ClaudeAnswersFromSelections(payload, selections)
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	items := buildDSHUserQuestionAnswers(payload, answers)
	return summary, d.client.ResolveUserInput(strings.TrimSpace(pending.ID), items)
}

func (d dshAdapter) ReplyTextUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, text string) (string, error) {
	answers, summary, err := claudesupport.ParseClaudeToolUserInputResponse(strings.TrimSpace(text), payload)
	if err != nil {
		return "", err
	}
	items := buildDSHUserQuestionAnswers(payload, answers)
	return summary, d.client.ResolveUserInput(strings.TrimSpace(pending.ID), items)
}

func (dshAdapter) ReplyElicitationAction(*state.PendingRequest, string) error {
	return fmt.Errorf("dsh backend does not support elicitation form replies")
}

func (dshAdapter) ReplyElicitationContent(*state.PendingRequest, map[string]any) error {
	return fmt.Errorf("dsh backend does not support elicitation form replies")
}

func (dshAdapter) ReplyElicitationForm(*state.PendingRequest, interaction.ElicitationFormPayload, string) (string, error) {
	return "", fmt.Errorf("dsh backend does not support elicitation form replies")
}

func (dshAdapter) ReplyElicitationURL(*state.PendingRequest, string) (string, error) {
	return "", fmt.Errorf("dsh backend does not support elicitation url replies")
}

func (d dshAdapter) CancelPending(pending *state.PendingRequest) error {
	return d.client.CancelPending(strings.TrimSpace(pending.ID), "cancelled by user")
}

// ---------- AGY ----------

type agyAdapter struct {
	client AGYReplyClient
	kind_  string
}

// NewAGYAdapter returns a interactionapp.BackendReply for the AGY backend.
func NewAGYAdapter(client AGYReplyClient, backendKind string) interactionapp.BackendReply {
	return agyAdapter{client: client, kind_: backendKind}
}

func (a agyAdapter) Kind() string { return a.kind_ }

func (a agyAdapter) ReplyApproval(pending *state.PendingRequest, actionName string, _ json.RawMessage) error {
	switch strings.TrimSpace(actionName) {
	case "approve", "approval.command.accept", "approval.file.accept", "approval.permissions.accept_turn":
		return a.client.ResolveApproval(strings.TrimSpace(pending.ID), "allow_once")
	case "approve_session", "approval.command.accept_session", "approval.file.accept_session", "approval.permissions.accept_session":
		return a.client.ResolveApproval(strings.TrimSpace(pending.ID), "allow_always")
	case "decline", "approval.command.decline", "approval.file.decline", "approval.permissions.decline":
		return a.client.ResolveApproval(strings.TrimSpace(pending.ID), "reject_once")
	case "cancel", "approval.command.cancel", "approval.file.cancel":
		return a.client.ResolveApproval(strings.TrimSpace(pending.ID), "cancel")
	default:
		return fmt.Errorf("unsupported agy approval action %q", actionName)
	}
}

func (a agyAdapter) ReplyQuickUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, questionID, answer string) (string, error) {
	answers, _, err := claudesupport.ClaudeAnswersFromSelections(payload, map[string]string{
		strings.TrimSpace(questionID): strings.TrimSpace(answer),
	})
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	summary := strings.TrimSpace(answer)
	for _, q := range payload.Questions {
		if strings.TrimSpace(q.ID) == strings.TrimSpace(questionID) {
			summary = pendingforms.ToolUserInputSummaryText(q, []string{answer}, q.IsSecret)
			break
		}
	}
	return summary, a.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (a agyAdapter) ReplyFormUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, selections map[string]string) (string, error) {
	answers, summary, err := claudesupport.ClaudeAnswersFromSelections(payload, selections)
	if err != nil {
		return "", interactionapp.Warning{Message: err.Error()}
	}
	return summary, a.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (a agyAdapter) ReplyTextUserInput(pending *state.PendingRequest, payload interaction.ToolUserInputPayload, text string) (string, error) {
	answers, summary, err := claudesupport.ParseClaudeToolUserInputResponse(strings.TrimSpace(text), payload)
	if err != nil {
		return "", err
	}
	return summary, a.client.ResolveUserInput(strings.TrimSpace(pending.ID), answers)
}

func (agyAdapter) ReplyElicitationAction(*state.PendingRequest, string) error {
	return fmt.Errorf("agy backend does not support elicitation form replies")
}

func (agyAdapter) ReplyElicitationContent(*state.PendingRequest, map[string]any) error {
	return fmt.Errorf("agy backend does not support elicitation form replies")
}

func (agyAdapter) ReplyElicitationForm(*state.PendingRequest, interaction.ElicitationFormPayload, string) (string, error) {
	return "", fmt.Errorf("agy backend does not support elicitation form replies")
}

func (agyAdapter) ReplyElicitationURL(*state.PendingRequest, string) (string, error) {
	return "", fmt.Errorf("agy backend does not support elicitation url replies")
}

func (a agyAdapter) CancelPending(pending *state.PendingRequest) error {
	return a.client.CancelPending(strings.TrimSpace(pending.ID), "cancelled by user")
}

func buildDSHUserQuestionAnswers(payload interaction.ToolUserInputPayload, byQuestion map[string]string) []dshrpc.AskUserQuestionAnswerItem {
	items := make([]dshrpc.AskUserQuestionAnswerItem, 0, len(payload.Questions))
	for _, q := range payload.Questions {
		qid := strings.TrimSpace(q.ID)
		raw := strings.TrimSpace(byQuestion[qid])
		if raw == "" {
			raw = strings.TrimSpace(byQuestion[strings.TrimSpace(q.Question)])
		}
		if raw == "" {
			items = append(items, dshrpc.AskUserQuestionAnswerItem{ID: qid, Selected: []string{}})
			continue
		}
		// Match against declared option labels; otherwise treat as custom free-text answer.
		matchedOption := false
		for _, opt := range q.Options {
			if strings.EqualFold(strings.TrimSpace(opt.Label), raw) {
				items = append(items, dshrpc.AskUserQuestionAnswerItem{
					ID:       qid,
					Selected: []string{strings.TrimSpace(opt.Label)},
				})
				matchedOption = true
				break
			}
		}
		if !matchedOption {
			items = append(items, dshrpc.AskUserQuestionAnswerItem{
				ID:       qid,
				Selected: []string{},
				Custom:   raw,
			})
		}
	}
	if len(items) == 0 {
		for k, v := range byQuestion {
			items = append(items, dshrpc.AskUserQuestionAnswerItem{
				ID:       strings.TrimSpace(k),
				Selected: []string{strings.TrimSpace(v)},
			})
		}
	}
	return items
}

func pendingRequestIDRaw(pending *state.PendingRequest) json.RawMessage {
	if pending == nil {
		return nil
	}
	if raw := strings.TrimSpace(pending.RequestIDRaw); raw != "" {
		return json.RawMessage(raw)
	}
	value := strings.TrimSpace(pending.ID)
	if value == "" {
		return nil
	}
	encoded, _ := json.Marshal(value)
	return encoded
}
