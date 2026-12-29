// Package teamcmd handles /team slash commands and team card rendering.
package teamcmd

import (
	"fmt"
	"strconv"
	"strings"

	appmenuutil "feidex/internal/adapter/feishu/menuutil"
	teamapp "feidex/internal/application/team"
	domainteam "feidex/internal/domain/team"
	"feidex/internal/feishu"
)

// RenderTeamPageCard renders the /team menu page for either p2p (info-only)
// or group (onboarding / active team dashboard) scope.
func RenderTeamPageCard(sessionKey, chatType, chatID string, snap *domainteam.ChatSnapshot, candidates []teamapp.FrontendInfo, selectedLead string, selectedWorkers map[string]bool) map[string]any {
	if strings.ToLower(strings.TrimSpace(chatType)) != "group" {
		return appmenuutil.PageCard{
			Node:       "menu.team",
			SessionKey: sessionKey,
			Title:      "团队协作",
			Color:      "blue",
			Body:       "团队协作仅支持在群聊中使用。\n\n请在包含多个机器人的飞书群里发送 `/team` 或 `/team start @Lead @Worker` 组建团队。",
		}.Render()
	}

	if snap == nil || snap.Team == nil || snap.Team.State == domainteam.TeamStateDisbanded {
		return renderOnboardingCard(sessionKey, candidates, selectedLead, selectedWorkers)
	}
	return renderActiveTeamCard(sessionKey, snap, candidates)
}

func renderOnboardingCard(sessionKey string, candidates []teamapp.FrontendInfo, selectedLead string, selectedWorkers map[string]bool) map[string]any {
	var lines []string
	lines = append(lines, "当前群尚未组建 Agent Team。")
	lines = append(lines, "可直接使用命令：`/team start @Lead @Worker1 [@Worker2 ...]`")
	lines = append(lines, "")
	if len(candidates) == 0 {
		lines = append(lines, "当前进程暂无在线机器人。")
		return appmenuutil.PageCard{
			Node:       "menu.team",
			SessionKey: sessionKey,
			Title:      "团队协作 · 组建团队",
			Color:      "blue",
			Body:       strings.Join(lines, "\n"),
		}.Render()
	}

	lines = append(lines, "本进程在线机器人：")
	var controls []feishu.Button
	for _, info := range candidates {
		wsState := "未绑定工作区"
		if strings.TrimSpace(info.WorkspaceID) != "" {
			wsState = "工作区: `" + info.WorkspaceID + "`"
		}
		backend := strings.TrimSpace(info.Backend)
		if backend == "" {
			backend = "unset"
		}
		name := firstNonEmpty(info.DisplayName, info.FrontendID)
		roleTag := ""
		if info.FrontendID == selectedLead {
			roleTag = " [Lead]"
		} else if selectedWorkers[info.FrontendID] {
			roleTag = " [Worker]"
		}
		lines = append(lines, fmt.Sprintf("- **%s** (`%s` / `%s`) — %s%s", name, info.FrontendID, backend, wsState, roleTag))
		if info.FrontendID != selectedLead {
			checked := selectedWorkers[info.FrontendID]
			label := "勾选 Worker: " + name
			style := "default"
			if checked {
				label = "已选 Worker: " + name
				style = "primary"
			}
			controls = append(controls, feishu.Button{
				Text: label,
				Type: style,
				Value: map[string]any{
					"action":      "team.start.toggle_worker",
					"session_key": sessionKey,
					"frontend_id": info.FrontendID,
				},
			})
		}
	}

	var leadControls []feishu.Button
	for _, info := range candidates {
		name := firstNonEmpty(info.DisplayName, info.FrontendID)
		style := "default"
		label := "设为 Lead: " + name
		if info.FrontendID == selectedLead {
			style = "primary"
			label = "当前 Lead: " + name
		}
		leadControls = append(leadControls, feishu.Button{
			Text: label,
			Type: style,
			Value: map[string]any{
				"action":      "team.start.select_lead",
				"session_key": sessionKey,
				"frontend_id": info.FrontendID,
			},
		})
	}

	allButtons := append([]feishu.Button{}, leadControls...)
	allButtons = append(allButtons, controls...)
	if selectedLead != "" && len(selectedWorkers) > 0 {
		workerIDs := make([]string, 0, len(selectedWorkers))
		for id, on := range selectedWorkers {
			if on && id != selectedLead {
				workerIDs = append(workerIDs, id)
			}
		}
		if len(workerIDs) > 0 {
			allButtons = append(allButtons, feishu.Button{
				Text: "组建团队 (/team start)",
				Type: "primary",
				Value: map[string]any{
					"action":      "team.start.confirm",
					"session_key": sessionKey,
					"lead_id":     selectedLead,
					"worker_ids":  strings.Join(workerIDs, ","),
				},
			})
		}
	}

	return appmenuutil.PageCard{
		Node:       "menu.team",
		SessionKey: sessionKey,
		Title:      "团队协作 · 组建团队",
		Color:      "blue",
		Body:       strings.Join(lines, "\n"),
		Buttons:    allButtons,
	}.Render()
}

func renderActiveTeamCard(sessionKey string, snap *domainteam.ChatSnapshot, candidates []teamapp.FrontendInfo) map[string]any {
	tm := snap.Team
	busyByID := map[string]bool{}
	for _, c := range candidates {
		busyByID[c.FrontendID] = c.Busy
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("状态: `%s` | 审批策略: `%s` | 默认最大轮次: `%d` | 配置版本: `v%d`",
		tm.State, tm.ApprovalPolicy, tm.MaxRounds, tm.ConfigVersion))
	lines = append(lines, "")
	lines = append(lines, "成员:")
	for _, m := range tm.Members {
		stateLabel := "空闲"
		if busyByID[m.FrontendID] {
			stateLabel = "执行中"
		}
		backend := firstNonEmpty(m.Backend, "unset")
		ws := firstNonEmpty(m.WorkspaceID, "unbound")
		desc := ""
		if strings.TrimSpace(m.Description) != "" {
			desc = " — " + strings.TrimSpace(m.Description)
		}
		lines = append(lines, fmt.Sprintf("- **@%s** (`%s` / `%s` / ws=`%s`) · %s%s", m.Handle, m.Role, backend, ws, stateLabel, desc))
	}

	var buttons []feishu.Button
	if tm.State == domainteam.TeamStateActive {
		buttons = append(buttons, feishu.Button{
			Text: "暂停团队 (/team pause)",
			Type: "default",
			Value: map[string]any{
				"action":      "team.pause",
				"session_key": sessionKey,
			},
		})
	} else {
		buttons = append(buttons, feishu.Button{
			Text: "恢复团队 (/team resume)",
			Type: "primary",
			Value: map[string]any{
				"action":      "team.resume",
				"session_key": sessionKey,
			},
		})
	}
	nextPolicy := string(domainteam.ApprovalPolicyHuman)
	policyLabel := "切为全人工审批 (/team approval human)"
	if tm.ApprovalPolicy == domainteam.ApprovalPolicyHuman {
		nextPolicy = string(domainteam.ApprovalPolicyLead)
		policyLabel = "切为 Lead 代理审批 (/team approval lead)"
	}
	buttons = append(buttons, feishu.Button{
		Text: policyLabel,
		Type: "default",
		Value: map[string]any{
			"action":      "team.approval.set",
			"session_key": sessionKey,
			"policy":      nextPolicy,
		},
	})
	nextRounds := tm.MaxRounds + 1
	if nextRounds > domainteam.MaxAllowedRounds {
		nextRounds = domainteam.DefaultMaxRounds
	}
	buttons = append(buttons, feishu.Button{
		Text: fmt.Sprintf("默认轮次改为 %d (/team rounds %d)", nextRounds, nextRounds),
		Type: "default",
		Value: map[string]any{
			"action":      "team.rounds.set",
			"session_key": sessionKey,
			"rounds":      strconv.Itoa(nextRounds),
		},
	})
	buttons = append(buttons, feishu.Button{
		Text: "解散团队 (/team disband)",
		Type: "danger",
		Value: map[string]any{
			"action":      "team.disband",
			"session_key": sessionKey,
		},
	})

	if len(snap.Tasks) > 0 {
		lines = append(lines, "")
		lines = append(lines, "近期任务:")
		start := 0
		if len(snap.Tasks) > 6 {
			start = len(snap.Tasks) - 6
		}
		for _, task := range snap.Tasks[start:] {
			if task == nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("- **%s** `%s` (r%d/%d) — %s", task.ID, task.Status, task.Round, task.MaxRounds, task.Title))
			if task.Status == domainteam.TaskPausedRoundLimit {
				buttons = append(buttons, feishu.Button{
					Text: fmt.Sprintf("追加 2 轮 (%s)", task.ID),
					Type: "primary",
					Value: map[string]any{
						"action":      "team.task.extend",
						"session_key": sessionKey,
						"task_id":     task.ID,
						"delta":       "2",
					},
				})
			}
			if task.Status == domainteam.TaskRunning {
				buttons = append(buttons, feishu.Button{
					Text: fmt.Sprintf("取消任务 (%s)", task.ID),
					Type: "danger",
					Value: map[string]any{
						"action":      "team.task.cancel",
						"session_key": sessionKey,
						"task_id":     task.ID,
					},
				})
			}
		}
	}
	if len(snap.Audit) > 0 {
		var autoCount, leadCount, humanCount int
		for _, entry := range snap.Audit {
			switch entry.Tier {
			case domainteam.TierLevel0Auto:
				autoCount++
			case domainteam.TierLevel1Lead:
				leadCount++
			case domainteam.TierLevel2Human:
				humanCount++
			}
		}
		lines = append(lines, "")
		lines = append(lines, fmt.Sprintf("审批审计: 自动放行 %d · Lead 代理 %d · 人类兜底 %d", autoCount, leadCount, humanCount))
	}

	color := "blue"
	if tm.State == domainteam.TeamStatePaused {
		color = "orange"
	}
	return appmenuutil.PageCard{
		Node:       "menu.team",
		SessionKey: sessionKey,
		Title:      "团队协作 · 管理",
		Color:      color,
		Body:       strings.Join(lines, "\n"),
		Buttons:    buttons,
	}.Render()
}

// RenderWorkerAnchorCard renders the visible Feishu anchor card sent by the
// worker bot itself when accepting a dispatched task.
func RenderWorkerAnchorCard(req teamapp.WorkerTaskEnqueueRequest) map[string]any {
	title := fmt.Sprintf("接单 [%s · 第 %d/%d 轮]（来自 @%s）", req.TaskID, req.Round, req.MaxRounds, req.LeadHandle)
	var lines []string
	if strings.TrimSpace(req.Title) != "" {
		lines = append(lines, "**"+strings.TrimSpace(req.Title)+"**")
	}
	if instr := strings.TrimSpace(req.Instruction); instr != "" {
		lines = append(lines, instr)
	}
	if acc := strings.TrimSpace(req.AcceptanceCriteria); acc != "" {
		lines = append(lines, "", "验收标准: "+acc)
	}
	return feishu.SimpleStatusCard(title, "blue", strings.Join(lines, "\n"), nil)
}

// RenderRoundLimitCard notifies the group when a task hits MaxRounds.
func RenderRoundLimitCard(sessionKey string, task *domainteam.Task) map[string]any {
	if task == nil {
		return nil
	}
	title := fmt.Sprintf("团队任务连续 %d 轮未完成 · 需要人类介入", task.Round)
	reason := strings.TrimSpace(task.PauseReason)
	if reason == "" && task.LastResult != nil {
		reason = strings.TrimSpace(task.LastResult.LastError)
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("任务 **%s**（%s）已连续 `%d/%d` 轮未完成，Worker 可能已陷入牛角尖，自动派单已暂停。", task.ID, task.Title, task.Round, task.MaxRounds))
	if reason != "" {
		lines = append(lines, "", "最近卡点："+reason)
	}
	lines = append(lines, "", "你可以直接在群里回复指导思路，或点击下方按钮追加轮次 / 取消任务。")
	buttons := []feishu.Button{
		{
			Text: fmt.Sprintf("追加 2 轮 (%s)", task.ID),
			Type: "primary",
			Value: map[string]any{
				"action":      "team.task.extend",
				"session_key": sessionKey,
				"task_id":     task.ID,
				"delta":       "2",
			},
		},
		{
			Text: fmt.Sprintf("取消任务 (%s)", task.ID),
			Type: "danger",
			Value: map[string]any{
				"action":      "team.task.cancel",
				"session_key": sessionKey,
				"task_id":     task.ID,
			},
		},
	}
	return feishu.SimpleStatusCard(title, "orange", strings.Join(lines, "\n"), buttons)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
