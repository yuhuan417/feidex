package routing

import "testing"

func TestOnboardingCommandAllowsTeam(t *testing.T) {
	for _, cmd := range []string{"/team", "/team start @AGY @DSH", "/TEAM status"} {
		if !OnboardingCommand(cmd) {
			t.Fatalf("OnboardingCommand(%q) = false, want true", cmd)
		}
	}
	if OnboardingCommand("hello team") {
		t.Fatal("plain chat message must not bypass onboarding gate")
	}
}
