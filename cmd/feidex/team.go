package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"feidex/internal/adapter/teamhub"
	teamapp "feidex/internal/application/team"
)

func runTeam(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printTeamUsage()
		return 0
	}
	fs := flag.NewFlagSet("team", flag.ContinueOnError)
	socketPath := fs.String("socket", "", "path to team.sock (defaults to $FEIDEX_TEAM_SOCKET or .feidex-data/team.sock)")
	scopeToken := fs.String("scope", "", "team scope token (defaults to $FEIDEX_TEAM_TOKEN)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	rest := fs.Args()
	if len(rest) == 0 {
		printTeamUsage()
		return 1
	}
	sub := rest[0]
	subArgs := rest[1:]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printTeamUsage()
		return 0
	}

	sock := strings.TrimSpace(*socketPath)
	if sock == "" {
		sock = strings.TrimSpace(os.Getenv("FEIDEX_TEAM_SOCKET"))
	}
	if sock == "" {
		sock = filepath.Join(".feidex-data", teamhub.SocketFileName)
	}
	token := strings.TrimSpace(*scopeToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("FEIDEX_TEAM_TOKEN"))
	}
	if token == "" {
		fmt.Fprintln(os.Stderr, "feidex team: missing --scope token (or FEIDEX_TEAM_TOKEN)")
		return 1
	}
	client := teamhub.NewClient(sock, token)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var (
		out any
		err error
	)
	switch sub {
	case "roster":
		out, err = client.Roster(ctx)
	case "dispatch":
		dfs := flag.NewFlagSet("team dispatch", flag.ContinueOnError)
		to := dfs.String("to", "", "target worker handle")
		title := dfs.String("title", "", "task title (required for new task)")
		instruction := dfs.String("instruction", "", "task instruction")
		acceptance := dfs.String("acceptance", "", "acceptance criteria")
		taskID := dfs.String("task", "", "existing task id for redispatch")
		expectedRev := dfs.Uint64("rev", 0, "expected task revision (optional CAS)")
		fresh := dfs.Bool("fresh", false, "start worker on a fresh session")
		scopes := dfs.String("preapprove", "", "comma-separated preapproved scopes")
		if parseErr := dfs.Parse(subArgs); parseErr != nil {
			return 1
		}
		var scopeList []string
		for _, part := range strings.Split(*scopes, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				scopeList = append(scopeList, trimmed)
			}
		}
		out, err = client.Dispatch(ctx, teamapp.DispatchRequest{
			To:                 *to,
			Title:              *title,
			Instruction:        *instruction,
			AcceptanceCriteria: *acceptance,
			TaskID:             *taskID,
			ExpectedRevision:   *expectedRev,
			FreshSession:       *fresh,
			PreapproveScopes:   scopeList,
		})
	case "status":
		sfs := flag.NewFlagSet("team status", flag.ContinueOnError)
		taskID := sfs.String("task", "", "optional task id")
		if parseErr := sfs.Parse(subArgs); parseErr != nil {
			return 1
		}
		out, err = client.Status(ctx, *taskID)
	case "complete":
		cfs := flag.NewFlagSet("team complete", flag.ContinueOnError)
		taskID := cfs.String("task", "", "task id")
		expectedRev := cfs.Uint64("rev", 0, "expected task revision (optional CAS)")
		summary := cfs.String("summary", "", "optional final acceptance summary")
		if parseErr := cfs.Parse(subArgs); parseErr != nil {
			return 1
		}
		out, err = client.Complete(ctx, *taskID, *expectedRev, *summary)
	case "cancel":
		xfs := flag.NewFlagSet("team cancel", flag.ContinueOnError)
		taskID := xfs.String("task", "", "task id")
		reason := xfs.String("reason", "", "cancellation reason")
		if parseErr := xfs.Parse(subArgs); parseErr != nil {
			return 1
		}
		out, err = client.Cancel(ctx, *taskID, *reason)
	case "approval":
		if len(subArgs) == 0 || subArgs[0] != "decide" {
			printTeamUsage()
			return 1
		}
		afs := flag.NewFlagSet("team approval decide", flag.ContinueOnError)
		requestID := afs.String("request", "", "pending approval request id")
		decision := afs.String("decision", "", "allow_once|allow_for_task|deny|escalate")
		pattern := afs.String("pattern", "", "optional safe rule pattern for allow_for_task")
		answersRaw := afs.String("answers", "", "optional JSON map[string][]string for user input questions")
		reason := afs.String("reason", "", "optional decision reason")
		if parseErr := afs.Parse(subArgs[1:]); parseErr != nil {
			return 1
		}
		var answers map[string][]string
		if trimmed := strings.TrimSpace(*answersRaw); trimmed != "" {
			if unmarshalErr := json.Unmarshal([]byte(trimmed), &answers); unmarshalErr != nil {
				fmt.Fprintf(os.Stderr, "feidex team approval decide: invalid --answers JSON: %v\n", unmarshalErr)
				return 1
			}
		}
		out, err = client.DecideApproval(ctx, teamapp.ApprovalDecideRequest{
			RequestID:   *requestID,
			Decision:    *decision,
			RulePattern: *pattern,
			Answers:     answers,
			Reason:      *reason,
		})
	default:
		printTeamUsage()
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "feidex team %s failed: %v\n", sub, err)
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(os.Stderr, "encode output: %v\n", err)
		return 1
	}
	return 0
}

func printTeamUsage() {
	fmt.Println(`Usage:
  feidex team [--socket PATH] [--scope TOKEN] roster
  feidex team [--socket PATH] [--scope TOKEN] dispatch --to HANDLE --instruction TEXT [--title TITLE] [--task ID] [--rev N] [--fresh] [--acceptance TEXT] [--preapprove a,b]
  feidex team [--socket PATH] [--scope TOKEN] status [--task ID]
  feidex team [--socket PATH] [--scope TOKEN] complete --task ID [--rev N] [--summary TEXT]
  feidex team [--socket PATH] [--scope TOKEN] cancel --task ID [--reason TEXT]
  feidex team [--socket PATH] [--scope TOKEN] approval decide --request ID --decision allow_once|allow_for_task|deny|escalate [--pattern TEXT] [--answers JSON] [--reason TEXT]`)
}
