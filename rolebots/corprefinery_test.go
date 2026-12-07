package rolebots

import "testing"

func TestOreHoldPlanFreeUnitsAreNotKeptTwice(t *testing.T) {
	now := int64(1_000_000)
	// 1000 arrived after a refinery stop took the kept share: all 1000 are free, none kept.
	list, keep, release := oreHoldPlan(1000, 0, 1000, 0.2, 0, now)
	if list != 1000 || keep != 0 || release {
		t.Fatalf("pre-split arrival: list %d keep %d release %v, want 1000 0 false", list, keep, release)
	}
	// 500 kept from before, 300 free, 200 fresh: keep 500 + 20% of 200.
	list, keep, _ = oreHoldPlan(1000, 500, 300, 0.2, now-60, now)
	if keep != 540 || list != 460 {
		t.Fatalf("mixed stack: list %d keep %d, want 460 540", list, keep)
	}
	// Free larger than what is not kept is clamped: nothing fresh arrived.
	list, keep, _ = oreHoldPlan(1000, 500, 900, 0.2, now-60, now)
	if keep != 500 || list != 500 {
		t.Fatalf("clamped free: list %d keep %d, want 500 500", list, keep)
	}
	// Without free units the old behaviour stands.
	list, keep, _ = oreHoldPlan(1000, 0, 0, 0.2, 0, now)
	if keep != 200 || list != 800 {
		t.Fatalf("plain arrival: list %d keep %d, want 800 200", list, keep)
	}
	// Aged and zero-share stacks still sell whole.
	if list, keep, release = oreHoldPlan(1000, 500, 100, 0.2, now-corpOreHoldDays*86400, now); list != 1000 || keep != 0 || !release {
		t.Fatalf("aged: list %d keep %d release %v", list, keep, release)
	}
	if list, _, release = oreHoldPlan(1000, 0, 100, 0, 0, now); list != 1000 || !release {
		t.Fatalf("share 0: list %d release %v", list, release)
	}
}

func TestWingKeepShare(t *testing.T) {
	cases := []struct {
		tags []string
		arm  int
		want float64
	}{
		{[]string{"mining"}, 0, 0},                 // career miner: sells raw
		{[]string{"mining"}, 1, oreWingShare},      // mining house with an industry wing
		{[]string{"mining", "industry"}, 3, 0},     // has a desk: the desk decides
		{[]string{"industry"}, 3, 0},               // industry house: the desk decides
		{[]string{"combat"}, 2, 0},                 // not a mining house
	}
	for _, c := range cases {
		if got := wingKeepShare(c.tags, hasIndustryDesk(c.tags), c.arm); got != c.want {
			t.Errorf("wingKeepShare(%v, %d) = %v, want %v", c.tags, c.arm, got, c.want)
		}
	}
	if corpKeepsOre([]string{"mining"}, false, 0) {
		t.Error("a career mining house keeps no ore")
	}
	if !corpKeepsOre([]string{"mining"}, false, 1) || !corpKeepsOre([]string{"industry"}, true, 0) {
		t.Error("a wing house and an industry house keep ore")
	}
}

func TestRefineryWinsAndWanted(t *testing.T) {
	if !refineryWins(0.75, 0, false) {
		t.Error("no refiner: the array always wins")
	}
	if refineryWins(0.75, 0.9, true) || !refineryWins(0.75, 0.6, true) {
		t.Error("with a refiner the array must out-yield the station net")
	}
	if refineryWanted(true, 0, false, true) != 0 {
		t.Error("a house that keeps no ore wants no refinery")
	}
	if refineryWanted(true, 0, true, false) != 0 {
		t.Error("a refinery that loses to the station is not wanted")
	}
	if refineryWanted(true, 0, true, true) != refineryNeed(true, 0) {
		t.Error("a keeping house whose refinery wins has the mining house's need")
	}
}

func TestKeptShares(t *testing.T) {
	shares := map[int64]int64{1: 1000, 2: 501, 3: 400, 9: 99} // 9 is the hauler, 3 not a member
	member := func(id int64) bool { return id != 3 }
	got := keptShares(shares, member, 0.2)
	want := map[int64]int64{1: 200, 2: 100, 9: 19}
	if len(got) != len(want) {
		t.Fatalf("keptShares = %v, want %v", got, want)
	}
	for id, n := range want {
		if got[id] != n {
			t.Fatalf("keptShares[%d] = %d, want %d (all %v)", id, got[id], n, got)
		}
	}
	if len(keptShares(shares, member, 0)) != 0 {
		t.Error("share 0 keeps nothing")
	}
}

func TestMineralSurplusPlan(t *testing.T) {
	now := int64(10_000_000)
	// Under cover: nothing listed, row forgotten.
	if list, surplus, _ := mineralSurplusPlan(1000, 600, 0, now); list != 0 || surplus != 0 {
		t.Fatalf("under cover: list %d surplus %d", list, surplus)
	}
	// Surplus seen for the first time: recorded, not listed yet.
	list, surplus, since := mineralSurplusPlan(1000, 300, 0, now)
	if list != 0 || surplus != 400 || since != now {
		t.Fatalf("fresh surplus: list %d surplus %d since %d", list, surplus, since)
	}
	// Aged surplus: listed.
	if list, _, _ = mineralSurplusPlan(1000, 300, now-corpOreHoldDays*86400, now); list != 400 {
		t.Fatalf("aged surplus: list %d, want 400", list)
	}
	// Nothing on the board: everything is surplus.
	if _, surplus, _ = mineralSurplusPlan(1000, 0, 0, now); surplus != 1000 {
		t.Fatalf("empty board: surplus %d", surplus)
	}
	if !mineralMarginOK(10, 9) || mineralMarginOK(8, 9) || !mineralMarginOK(5, 0) || mineralMarginOK(0, 0) {
		t.Error("mineralMarginOK")
	}
}
