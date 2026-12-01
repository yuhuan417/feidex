package dsh

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"feidex/internal/application/backendops"
	"feidex/internal/domain/history"
	"feidex/internal/dshrpc"
)

// SessionReadClient is the narrow client surface required by HistoryReader.
type SessionReadClient interface {
	ReadSession(ctx context.Context, sessionID string) (dshrpc.SessionReadResult, error)
}

// HistoryReader reads durable DSH session logs through the Web bridge plugin.
type HistoryReader struct {
	Client func() SessionReadClient
}

func (r HistoryReader) ReadConversationHistory(ctx context.Context, id string) (backendops.ThreadHistory, error) {
	if err := ctx.Err(); err != nil {
		return backendops.ThreadHistory{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return backendops.ThreadHistory{}, fmt.Errorf("missing dsh session id")
	}
	if r.Client == nil {
		return backendops.ThreadHistory{}, fmt.Errorf("dsh backend not initialized")
	}
	client := r.Client()
	if client == nil {
		return backendops.ThreadHistory{}, fmt.Errorf("dsh backend not initialized")
	}
	readRes, err := client.ReadSession(ctx, id)
	if err != nil {
		return backendops.ThreadHistory{}, err
	}
	return BuildThreadHistory(readRes), nil
}

// BuildThreadHistory converts a DSH durable event log into Feidex ThreadHistory turns.
func BuildThreadHistory(res dshrpc.SessionReadResult) backendops.ThreadHistory {
	out := backendops.ThreadHistory{
		ID:   strings.TrimSpace(res.SessionID),
		Name: strings.TrimSpace(res.Projections.Title),
		Cwd:  strings.TrimSpace(res.Header.CWD),
	}
	if out.Cwd == "" {
		out.Cwd = strings.TrimSpace(res.Projections.WorkingDirectory)
	}

	var current *backendops.HistoryTurn
	var turns []backendops.HistoryTurn
	flush := func() {
		if current == nil {
			return
		}
		if current.InputPreview == "" && len(current.Inputs) > 0 {
			current.InputPreview = historyPreview(current.Inputs[0])
		}
		turns = append(turns, *current)
		current = nil
	}

	for _, ev := range res.Events {
		switch ev.Type {
		case "turn/start":
			flush()
			if ts, ok := DecodeTurnStart(ev); ok {
				ordinal := ts.Turn
				if ordinal <= 0 {
					ordinal = len(turns) + 1
				}
				current = &backendops.HistoryTurn{
					Ordinal: ordinal,
					ID:      fmt.Sprintf("dsh-turn-%s-%d", out.ID, ordinal),
					Status:  "in_progress",
				}
			}
		case "user/message":
			msg, ok := DecodeUserMessage(ev)
			if !ok {
				continue
			}
			if msg.Source.Kind != "user" && msg.Source.Kind != "goal" && msg.Source.Kind != "user-question-reply" {
				continue
			}
			text := ExtractUserMessageText(msg)
			if text == "" {
				continue
			}
			if current == nil {
				ordinal := len(turns) + 1
				current = &backendops.HistoryTurn{
					Ordinal: ordinal,
					ID:      fmt.Sprintf("dsh-turn-%s-%d", out.ID, ordinal),
					Status:  "completed",
				}
			}
			current.Inputs = append(current.Inputs, text)
			current.Records = append(current.Records, history.Record{
				EntryID:   strconv.Itoa(ev.Seq),
				EntryType: "user",
				Timestamp: formatEventTime(ev.Time),
				MessageID: msg.ID,
				Preview:   historyPreview(text),
				Details:   []string{text},
			})
			if out.Preview == "" {
				out.Preview = historyPreview(text)
			}
		case "assistant/message":
			msg, ok := DecodeAssistantMessage(ev)
			if !ok {
				continue
			}
			text, _, _ := ExtractAssistantParts(msg)
			if text == "" {
				continue
			}
			if current == nil {
				ordinal := len(turns) + 1
				current = &backendops.HistoryTurn{
					Ordinal: ordinal,
					ID:      fmt.Sprintf("dsh-turn-%s-%d", out.ID, ordinal),
					Status:  "completed",
				}
			}
			current.Outputs = append(current.Outputs, text)
			current.Records = append(current.Records, history.Record{
				EntryID:   strconv.Itoa(ev.Seq),
				EntryType: "assistant",
				Timestamp: formatEventTime(ev.Time),
				MessageID: msg.Message.ID,
				Preview:   historyPreview(text),
				Details:   []string{text},
			})
		case "tool/call":
			tc, ok := DecodeToolCall(ev)
			if !ok || current == nil {
				continue
			}
			label := strings.TrimSpace(tc.Name)
			if label == "" {
				label = "tool"
			}
			current.Records = append(current.Records, history.Record{
				EntryID:   strconv.Itoa(ev.Seq),
				EntryType: "tool:" + label,
				Timestamp: formatEventTime(ev.Time),
				MessageID: tc.CallID,
				Preview:   historyPreview(label + " " + strings.TrimSpace(tc.Arguments)),
				Details:   []string{strings.TrimSpace(tc.Arguments)},
			})
		case "turn/end":
			if end, ok := DecodeTurnEnd(ev); ok && current != nil {
				status, errText := MapTurnEndStatus(end)
				current.Status = status
				current.ErrorText = errText
			}
			flush()
		}
	}
	flush()

	out.Turns = turns
	if out.Name == "" {
		out.Name = out.Preview
	}
	return out
}

func historyPreview(text string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(text)
	if len(runes) <= 80 {
		return text
	}
	return string(runes[:79]) + "…"
}

func formatEventTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}
