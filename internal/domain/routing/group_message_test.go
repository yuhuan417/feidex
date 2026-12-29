package routing

import "testing"

func TestAcceptGroupMessage(t *testing.T) {
	tests := []struct {
		name string
		in   GroupMessageInput
		want bool
	}{
		{name: "mention all", in: GroupMessageInput{MentionAll: true}, want: true},
		{name: "mention self", in: GroupMessageInput{MentionedSelf: true, MentionedAny: true}, want: true},
		{name: "other mention", in: GroupMessageInput{MentionedAny: true, IsPrimary: true}, want: false},
		{name: "owned reply", in: GroupMessageInput{InReplyChain: true, HasLocalLink: true}, want: true},
		{name: "foreign reply", in: GroupMessageInput{InReplyChain: true, IsPrimary: true}, want: false},
		{name: "primary root", in: GroupMessageInput{IsPrimary: true}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := AcceptGroupMessage(test.in); got != test.want {
				t.Fatalf("AcceptGroupMessage(%+v) = %t, want %t", test.in, got, test.want)
			}
		})
	}
}

func TestProbeGroupPrimary(t *testing.T) {
	if !ProbeGroupPrimary(GroupMessageInput{}) {
		t.Fatal("uninitialized root message should probe primary state")
	}
	if ProbeGroupPrimary(GroupMessageInput{HasPrimaryState: true}) {
		t.Fatal("initialized group should not probe primary state")
	}
	if !ProbeGroupPrimary(GroupMessageInput{MentionedSelf: true, InReplyChain: true}) {
		t.Fatal("mentioning self should probe even from a reply")
	}
	if ProbeGroupPrimary(GroupMessageInput{MentionedAny: true}) {
		t.Fatal("mentioning another target should not probe")
	}
}

func TestParseTeamStartCommandAndRouting(t *testing.T) {
	leadID, ok := ParseTeamStartCommand("/team start @AGY @DSH", []string{"ou_agy", "ou_dsh"})
	if !ok || leadID != "ou_agy" {
		t.Fatalf("ParseTeamStartCommand() = (%q, %v), want (ou_agy, true)", leadID, ok)
	}
	if _, ok := ParseTeamStartCommand("@AGY /team start @DSH", []string{"ou_agy", "ou_dsh"}); !ok {
		t.Fatal("expected mention-prefixed /team start to match")
	}
	if _, ok := ParseTeamStartCommand("/team start @AGY", []string{"ou_agy"}); ok {
		t.Fatal("single-mention /team start should not trigger multi-mention lead election")
	}
	for _, cmd := range []string{"/team add @DSH", "/team remove @DSH", "/team role @DSH worker"} {
		target, ok := ParseTeamStartCommand(cmd, []string{"ou_agy", "ou_dsh"})
		if !ok || target != "ou_agy" {
			t.Fatalf("ParseTeamStartCommand(%q) = (%q, %v), want (ou_agy, true)", cmd, target, ok)
		}
	}
	if _, ok := ParseTeamStartCommand("/team status @AGY @DSH", []string{"ou_agy", "ou_dsh"}); ok {
		t.Fatal("/team status should not match multi-mention team mutator routing")
	}

	other := GroupDeliveryInput{
		GroupMessageInput: GroupMessageInput{MentionedSelf: true, MentionedAny: true, IsPrimary: true, TeamStartForOther: true},
		Text:              "/team start @AGY @DSH",
		MentionedOpenIDs:  []string{"ou_agy", "ou_dsh"},
	}
	if DeliverGroupMessage(other) || AcceptGroupMessage(other.GroupMessageInput) {
		t.Fatal("non-lead frontend must drop multi-mention /team start")
	}
	lead := other
	lead.TeamStartForOther = false
	if !DeliverGroupMessage(lead) || !AcceptGroupMessage(lead.GroupMessageInput) {
		t.Fatal("lead frontend must accept multi-mention /team start")
	}
}
