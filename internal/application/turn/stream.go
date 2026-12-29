package turn

import "strings"

type StreamSummary struct {
	SawFinal                bool
	SawPlanItem             bool
	PlanCompleted           bool
	PlanMarkdown            string
	PlanMessageID           string
	ShouldUsePlanExitPrompt bool
	LastError               string
	WorkingMessageID        string
	FinalText               string
	DeliveredFinalText      string
	FinalReuseMessageID     string
}

func (s StreamSummary) EffectiveFinalText() string {
	if text := strings.TrimSpace(s.DeliveredFinalText); text != "" {
		return text
	}
	return strings.TrimSpace(s.FinalText)
}
