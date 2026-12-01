package agy

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"feidex/internal/application/backendops"
	"feidex/internal/domain/history"
	appruntime "feidex/internal/runtime"
)

type SessionReadClient interface {
	ReadSession(ctx context.Context, sessionID, cwd string) (appruntime.AGYSessionSnapshot, error)
}

type HistoryReader struct {
	Client     func() SessionReadClient
	ResolveCWD func(sessionID string) string
}

func (r HistoryReader) ReadConversationHistory(ctx context.Context, id string) (backendops.ThreadHistory, error) {
	if err := ctx.Err(); err != nil {
		return backendops.ThreadHistory{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return backendops.ThreadHistory{}, fmt.Errorf("missing agy session id")
	}
	if r.Client == nil {
		return backendops.ThreadHistory{}, fmt.Errorf("agy backend not initialized")
	}
	client := r.Client()
	if client == nil {
		return backendops.ThreadHistory{}, fmt.Errorf("agy backend not initialized")
	}
	cwd := ""
	if r.ResolveCWD != nil {
		cwd = strings.TrimSpace(r.ResolveCWD(id))
	}
	snap, err := client.ReadSession(ctx, id, cwd)
	if err != nil {
		return backendops.ThreadHistory{}, err
	}
	return BuildThreadHistory(snap), nil
}

func BuildThreadHistory(snap appruntime.AGYSessionSnapshot) backendops.ThreadHistory {
	out := backendops.ThreadHistory{
		ID:   strings.TrimSpace(snap.SessionID),
		Name: strings.TrimSpace(snap.Title),
		Cwd:  strings.TrimSpace(snap.CWD),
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

	for idx, msg := range snap.Messages {
		entryID := strconv.Itoa(idx + 1)
		switch msg.Role {
		case "user":
			text := strings.TrimSpace(msg.Text)
			if text == "" {
				continue
			}
			flush()
			ordinal := len(turns) + 1
			current = &backendops.HistoryTurn{
				Ordinal:      ordinal,
				ID:           fmt.Sprintf("agy-turn-%s-%d", out.ID, ordinal),
				Status:       "completed",
				InputPreview: historyPreview(text),
				Inputs:       []string{text},
				Records: []history.Record{{
					EntryID:   entryID,
					EntryType: "user",
					Preview:   historyPreview(text),
					Details:   []string{text},
				}},
			}
			if out.Preview == "" {
				out.Preview = historyPreview(text)
			}
		case "assistant":
			text := strings.TrimSpace(msg.Text)
			if text == "" {
				continue
			}
			if current == nil {
				ordinal := len(turns) + 1
				current = &backendops.HistoryTurn{
					Ordinal: ordinal,
					ID:      fmt.Sprintf("agy-turn-%s-%d", out.ID, ordinal),
					Status:  "completed",
				}
			}
			current.Outputs = append(current.Outputs, text)
			current.Records = append(current.Records, history.Record{
				EntryID:   entryID,
				EntryType: "assistant",
				Preview:   historyPreview(text),
				Details:   []string{text},
			})
		case "tool":
			if current == nil {
				ordinal := len(turns) + 1
				current = &backendops.HistoryTurn{
					Ordinal: ordinal,
					ID:      fmt.Sprintf("agy-turn-%s-%d", out.ID, ordinal),
					Status:  "completed",
				}
			}
			label := strings.TrimSpace(msg.ToolName)
			if label == "" {
				label = "tool"
			}
			title := strings.TrimSpace(msg.ToolTitle)
			if title == "" {
				title = label
			}
			current.Records = append(current.Records, history.Record{
				EntryID:   entryID,
				EntryType: "tool:" + label,
				Preview:   historyPreview(title),
				Details:   []string{title},
			})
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
