package main

import (
	"slices"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/session"
)

// Modern starting resources (DESIGN_SESSIONS_AI_SAVE "Modern starting
// resources"): the lobby's Resources button offers only what the room's
// rules allow, and a room composes the host's choice within them, so a
// switch back to Modern finds the choice again.
func TestOnlineResourcesFollowTheRoomsRules(t *testing.T) {
	strict := session.StrictSeats{}.MaxStartingResources()
	modern := session.ModernSeats{}.MaxStartingResources()
	cycle := func(most int) []int {
		var seen []int
		v := session.SkirmishDefaultMetal
		for range onlineResourceSteps {
			v = onlineNextResources(v, most)
			seen = append(seen, v)
		}
		return seen
	}
	if got, want := cycle(strict), []int{2000, 5000, 10000, 1000, 2000, 5000}; !slices.Equal(got, want) {
		t.Fatalf("strict cycle %v, want %v", got, want)
	}
	if got, want := cycle(modern), []int{2000, 5000, 10000, 20000, 50000, 1000}; !slices.Equal(got, want) {
		t.Fatalf("modern cycle %v, want %v", got, want)
	}
	if got := onlineNextResources(50000, strict); got != session.SkirmishDefaultMetal {
		t.Fatalf("strict next after 50000 = %d, want the default", got)
	}
	set := onlineSettings{rules: session.StrictRuleSetName, resources: 50000}
	if got := onlineRoomResources(set); got != strict {
		t.Fatalf("strict room composes %d, want %d", got, strict)
	}
	set.rules = session.ModernRuleSetName
	if got := onlineRoomResources(set); got != 50000 {
		t.Fatalf("modern room composes %d, want 50000", got)
	}
}
