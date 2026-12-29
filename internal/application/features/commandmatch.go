// Command matchers define the supported local syntax for each capability.
package features

import (
	"fmt"
	"strconv"
	"strings"

	appworkspace "feidex/internal/application/workspace"
	"feidex/internal/release"
)

func ExactCommand(fields []string) bool {
	return len(fields) == 1
}

func ExactOrSingleArgCommand(fields []string, allowed ...string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) != 2 {
		return false
	}
	return CommandArgInSet(fields[1], allowed...)
}

func MatchBackendCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) == 2 && strings.TrimSpace(fields[1]) == "retry" {
		return true
	}
	if len(fields) != 3 || strings.TrimSpace(fields[1]) != "retry" {
		return false
	}
	return CommandArgInSet(fields[2], "status", "on", "off")
}

func CommandArgInSet(value string, allowed ...string) bool {
	value = strings.TrimSpace(value)
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}

func MatchReviewCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "uncommitted", "uncommittedChanges":
		return len(fields) == 2
	case "base", "commit":
		return len(fields) == 2 || len(fields) == 3
	case "custom":
		return len(fields) >= 2
	default:
		return false
	}
}

func MatchGoalCommand(fields []string) bool {
	return len(fields) >= 1
}

func MatchTeamCommand(fields []string) bool {
	if len(fields) == 0 || strings.TrimSpace(fields[0]) != "/team" {
		return false
	}
	if len(fields) == 1 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(fields[1])) {
	case "start", "add", "remove", "role", "approval", "rounds", "pause", "resume", "disband", "status":
		return true
	default:
		return false
	}
}

func MatchHistoryCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) != 3 || strings.TrimSpace(fields[1]) != "detail" {
		return false
	}
	value, err := strconv.Atoi(strings.TrimSpace(fields[2]))
	return err == nil && value > 0
}

func MatchModelCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch len(fields) {
	case 2:
		return strings.TrimSpace(fields[1]) == "plan"
	case 3:
		switch strings.TrimSpace(fields[1]) {
		case "set", "effort":
			return strings.TrimSpace(fields[2]) != ""
		default:
			return false
		}
	case 4:
		if strings.TrimSpace(fields[1]) == "subagent" {
			return (strings.TrimSpace(fields[2]) == "set" || strings.TrimSpace(fields[2]) == "effort") && strings.TrimSpace(fields[3]) != ""
		}
		role := strings.TrimSpace(fields[1])
		if role == "plan" || role == "review" || role == "small" {
			verb := strings.TrimSpace(fields[2])
			return (verb == "set" || (role == "plan" && verb == "effort")) && strings.TrimSpace(fields[3]) != ""
		}
		if strings.TrimSpace(fields[1]) == "option" {
			switch strings.TrimSpace(fields[2]) {
			case "add", "remove", "delete", "rm":
				return strings.TrimSpace(fields[3]) != ""
			default:
				return false
			}
		}
		if strings.TrimSpace(fields[1]) != "plan" {
			return false
		}
		switch strings.TrimSpace(fields[2]) {
		case "set", "effort":
			return strings.TrimSpace(fields[3]) != ""
		default:
			return false
		}
	default:
		return false
	}
}

func MatchEffortCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	return len(fields) == 2 && strings.TrimSpace(fields[1]) != ""
}

func MatchThreadCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "list":
		return len(fields) == 2 || (len(fields) == 3 && strings.TrimSpace(fields[2]) == "all")
	case "new", "fork":
		return len(fields) == 2
	case "resume":
		return len(fields) == 3
	case "sandbox", "policy", "multiagent":
		return len(fields) == 2 || len(fields) == 3
	default:
		return false
	}
}

func MatchSessionCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "list":
		return len(fields) == 2 || (len(fields) == 3 && strings.TrimSpace(fields[2]) == "all")
	case "new", "fork":
		return len(fields) == 2
	case "resume":
		return len(fields) == 3
	case "permissions":
		return len(fields) == 2 || len(fields) == 3
	default:
		return false
	}
}

func MatchUpgradeCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "dev", "local":
		return len(fields) == 2
	case "path":
		return len(fields) >= 3
	default:
		if len(fields) != 2 {
			return false
		}
		_, err := NormalizeUpgradeVersion(fields[1])
		return err == nil
	}
}

func MatchCodexCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) != 2 {
		return false
	}
	return CommandArgInSet(fields[1], "check", "upgrade", "restart")
}

func MatchClaudeCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) != 2 {
		return false
	}
	return CommandArgInSet(fields[1], "check", "upgrade", "restart")
}

func MatchDSHCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) == 2 {
		return CommandArgInSet(fields[1], "check", "reconnect", "upgrade", "restart")
	}
	return len(fields) == 3 && strings.TrimSpace(fields[1]) == "upgrade" && strings.TrimSpace(fields[2]) == "check"
}

func MatchAGYCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	if len(fields) == 2 {
		return CommandArgInSet(fields[1], "check", "reconnect", "upgrade", "restart")
	}
	return len(fields) == 3 && strings.TrimSpace(fields[1]) == "upgrade" && strings.TrimSpace(fields[2]) == "check"
}

func MatchWorkspaceCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "list", "choose", "unbind":
		return len(fields) == 2
	case "new":
		if len(fields) >= 3 && strings.TrimSpace(fields[2]) == "worktree" {
			_, _, err := appworkspace.ParseWorktreeArgs(fields[1:])
			return err == nil
		}
		return len(fields) == 2
	case "delete":
		_, _, err := appworkspace.ParseDeleteArgs(fields[2:])
		return err == nil
	case "sandbox", "policy", "permissions", "multiagent":
		return len(fields) == 2 || len(fields) == 3
	case "clone":
		if len(fields) == 2 {
			return true
		}
		_, _, _, err := appworkspace.ParseCloneArgs(fields[1:])
		return err == nil
	case "use":
		return len(fields) == 3
	default:
		return false
	}
}

func MatchClaudeWorkspaceCommand(fields []string) bool {
	if len(fields) == 1 {
		return true
	}
	switch strings.TrimSpace(fields[1]) {
	case "list", "choose", "unbind":
		return len(fields) == 2
	case "new":
		if len(fields) >= 3 && strings.TrimSpace(fields[2]) == "worktree" {
			_, _, err := appworkspace.ParseWorktreeArgs(fields[1:])
			return err == nil
		}
		return len(fields) == 2
	case "delete":
		_, _, err := appworkspace.ParseDeleteArgs(fields[2:])
		return err == nil
	case "clone":
		if len(fields) == 2 {
			return true
		}
		_, _, _, err := appworkspace.ParseCloneArgs(fields[1:])
		return err == nil
	case "use":
		return len(fields) == 3
	case "permissions":
		return len(fields) == 2 || len(fields) == 3
	default:
		return false
	}
}

func NormalizeUpgradeVersion(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("missing version")
	}
	if _, err := release.ParseVersion(raw); err != nil {
		return "", err
	}
	return "v" + strings.TrimPrefix(raw, "v"), nil
}
