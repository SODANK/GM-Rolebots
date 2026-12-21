package rolebots

import (
	"strings"
	"testing"
)

// A pilot the recruiter would turn away brings nothing of its own; a kit still counts for it.
func TestSiegeUnreadyPilotCountsOnlyKit(t *testing.T) {
	ps := []siegePilot{
		{CharID: 1, OwnedDPS: 300, Answer: 1},
		{CharID: 2, OwnedDPS: 0, Unready: "no ship for the seat", Answer: 1},
		{CharID: 3, OwnedDPS: 0, KitDPS: 200, Unready: "its ship is missing 2x Gun — over budget", Answer: 1},
		{CharID: 4, Unready: "pacifist", Answer: 0},
	}
	c := sumSiegeCapacity(ps)
	if c.Owned != 300 || c.WithKits != 500 || c.Pilots != 2 {
		t.Fatalf("capacity = %+v", c)
	}
	note := siegeUnreadyNote(ps)
	if !strings.HasPrefix(note, "3 not seat-ready: ") {
		t.Fatalf("note = %q", note)
	}
	for _, want := range []string{"no ship for the seat 1", "its ship is missing parts 1", "pacifist 1"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note %q lacks %q", note, want)
		}
	}
	if siegeUnreadyNote(ps[:1]) != "" {
		t.Fatal("no unready pilots, no note")
	}
	line := siegeShortLine("a tower", 500, 1400, ps)
	if !strings.Contains(line, "not seat-ready") {
		t.Fatalf("short line = %q", line)
	}
}

func TestSiegeAbandonWhy(t *testing.T) {
	noteSiegeFormRefusal(77, "commander not seat-ready (no ship for the seat)")
	got := siegeAbandonWhy(77, siegeNeverFormed)
	if !strings.Contains(got, "last refusal: commander not seat-ready") {
		t.Fatalf("got %q", got)
	}
	if siegeAbandonWhy(77, siegeNeverFormed) != siegeNeverFormed {
		t.Fatal("refusal must be dropped once read")
	}
	noteSiegeFormRefusal(78, "x")
	if got := siegeAbandonWhy(78, "the bash overran"); got != "the bash overran" {
		t.Fatalf("other abandons unchanged, got %q", got)
	}
}
