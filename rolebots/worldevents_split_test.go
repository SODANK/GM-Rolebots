package rolebots

import "testing"

func TestSplitKillsByDamage(t *testing.T) {
	count := func(ids []int64) map[int64]int {
		m := map[int64]int{}
		for _, id := range ids {
			m[id]++
		}
		return m
	}
	parts := []bountyShare{{CharID: 1, Weight: 50}, {CharID: 2, Weight: 30}, {CharID: 3, Weight: 20}}
	got := splitKillsByDamage(parts, 10)
	if len(got) != 10 {
		t.Fatalf("len = %d, want 10", len(got))
	}
	if c := count(got); c[1] != 5 || c[2] != 3 || c[3] != 2 {
		t.Fatalf("split = %v, want 5/3/2", c)
	}
	// Remainders go to the largest fraction: 4 kills at 50/30/20 -> 2.0/1.2/0.8 -> 2/1/1.
	if c := count(splitKillsByDamage(parts, 4)); c[1] != 2 || c[2] != 1 || c[3] != 1 {
		t.Fatalf("split of 4 = %v, want 2/1/1", c)
	}
	// One kill goes to the heaviest hitter.
	if got := splitKillsByDamage(parts, 1); len(got) != 1 || got[0] != 1 {
		t.Fatalf("split of 1 = %v, want [1]", got)
	}
	// No weight at all: everything to the first participant.
	zero := []bountyShare{{CharID: 7}, {CharID: 8}}
	if c := count(splitKillsByDamage(zero, 3)); c[7] != 3 {
		t.Fatalf("zero-weight split = %v, want all to 7", c)
	}
	// A participant with no damage gets nothing.
	mixed := []bountyShare{{CharID: 1, Weight: 10}, {CharID: 2, Weight: 0}}
	if c := count(splitKillsByDamage(mixed, 3)); c[1] != 3 || c[2] != 0 {
		t.Fatalf("mixed split = %v, want 3/0", c)
	}
	if got := splitKillsByDamage(nil, 3); len(got) != 0 {
		t.Fatalf("no parts = %v, want empty", got)
	}
	if got := splitKillsByDamage(parts, 0); len(got) != 0 {
		t.Fatalf("n=0 = %v, want empty", got)
	}
}
