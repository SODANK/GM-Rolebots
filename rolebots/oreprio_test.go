package rolebots

import (
	"reflect"
	"testing"
)

// testOreVals is a small yield table: mineral units per ore unit and m³ per unit, per family.
func testOreVals() map[int64]oreValue {
	ore := func(id int64, group string, vol float64, per map[int64]float64) oreValue {
		return oreValue{TypeID: id, Name: group, Group: group, Volume: vol, PerUnit: per}
	}
	return map[int64]oreValue{
		1: ore(1, "Veldspar", 0.1, map[int64]float64{typeTritanium: 3}),
		2: ore(2, "Scordite", 0.15, map[int64]float64{typeTritanium: 2.5, typePyerite: 1.25}),
		3: ore(3, "Pyroxeres", 0.3, map[int64]float64{typeTritanium: 2.5, typePyerite: 0.2, typeMexallon: 0.4, typeNocxium: 0.04}),
		4: ore(4, "Plagioclase", 0.35, map[int64]float64{typeTritanium: 0.75, typePyerite: 1.5, typeMexallon: 0.75}),
		5: ore(5, "Arkonor", 16, map[int64]float64{typeTritanium: 1, typeZydrine: 0.5, typeMegacyte: 1}),
		6: ore(6, "Bistot", 16, map[int64]float64{typePyerite: 1, typeZydrine: 1, typeMegacyte: 0.5}),
		7: ore(7, "Mercoxit", 40, map[int64]float64{typeMorphite: 1, typeMegacyte: 30}),
	}
}

func TestMineralOrePriority(t *testing.T) {
	vals := testOreVals()
	for _, c := range []struct {
		name     string
		minerals []int64
		canMerc  bool
		want     []string
	}{
		{"Tritanium first is Veldspar first", []int64{typeTritanium}, false, []string{"Veldspar", "Scordite", "Pyroxeres"}},
		{"Mexallon first, then Tritanium, each family once", []int64{typeMexallon, typeTritanium}, false,
			[]string{"Plagioclase", "Pyroxeres", "Veldspar", "Scordite"}},
		{"Megacyte without a deep core miner", []int64{typeMegacyte}, false, []string{"Arkonor", "Bistot"}},
		{"Megacyte with one: Mercoxit dwarfs the rest", []int64{typeMegacyte}, true, []string{"Mercoxit"}},
		{"a mineral no ore yields", []int64{typeMorphite}, false, nil},
	} {
		if got := mineralOrePriority(vals, c.minerals, c.canMerc); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMineralsByNeed(t *testing.T) {
	price := func(id int64) float64 { return fleetMineralValue[id] }
	short := map[int64]int64{typeTritanium: 100_000, typeMexallon: 5_000, typeMegacyte: 50, typeMorphite: 10, 691: 3}
	// 400k, 150k, 90k: by what the missing units are worth; Morphite and a hull are not dug.
	if got, want := mineralsByNeed(short, price), []int64{typeTritanium, typeMexallon, typeMegacyte}; !reflect.DeepEqual(got, want) {
		t.Errorf("by need: %v, want %v", got, want)
	}
	if got, want := opsMineralOrder(short, price), []int64{typeMegacyte, typeTritanium, typeMexallon}; !reflect.DeepEqual(got, want) {
		t.Errorf("the desk's order: %v, want %v", got, want)
	}
	if got := withRestOf([]int64{typeIsogen}); len(got) != len(fleetMinerals) || got[0] != typeIsogen || got[1] != typeTritanium {
		t.Errorf("the rest after it: %v", got)
	}
	if got := mineralListWords([]int64{typeZydrine, typeMorphite, typePyerite}); !reflect.DeepEqual(got, []string{"Zydrine", "Pyerite"}) {
		t.Errorf("named: %v", got)
	}
}

func TestSiteOre(t *testing.T) {
	veld, scord, ark := oreFamilyID("Veldspar"), oreFamilyID("Scordite"), oreFamilyID("Arkonor")
	merc := oreFamilyID(oreMercoxit)
	avail := map[int64]int64{veld: 100, scord: 5000, ark: 10, merc: 99999}
	if got := siteOre(ark, avail, nil); got != ark {
		t.Errorf("the planned ore that is there: %d", got)
	}
	if got := siteOre(0, avail, []string{"Pyroxeres", "Veldspar", "Scordite"}); got != veld {
		t.Errorf("the first of the list the belts hold: %d, want Veldspar", got)
	}
	if got := siteOre(0, avail, nil); got != scord {
		t.Errorf("no list: the fattest seam that is not Mercoxit: %d, want Scordite", got)
	}
	if got := siteOre(0, map[int64]int64{merc: 5}, nil); got != 0 {
		t.Errorf("only Mercoxit: %d, want nothing", got)
	}
}

func TestOreShareChoices(t *testing.T) {
	for f, want := range map[float64]string{0: "0", 0.1: "0", 0.2: "25", 0.5: "50", 0.8: "75", 1: "100", 3: "100"} {
		if got := oreShareStep(f); got != want {
			t.Errorf("oreShareStep(%v) = %s, want %s", f, got, want)
		}
	}
	if oreShareWords(0) != "ore sold" || oreShareWords(1) != "all ore kept" || oreShareWords(0.5) != "50% of ore kept" {
		t.Error("ore share words")
	}
}

func TestOpTopUpWant(t *testing.T) {
	now := int64(1_000_000)
	op := func(mut func(*Gang)) *Gang {
		g := &Gang{GangID: 1, Enabled: true, Activity: ActMining, ExpiresAt: now + 3600,
			State: GangState{OpPhase: gangOpLive, OrderID: 7, OrderSize: 10}}
		if mut != nil {
			mut(g)
		}
		return g
	}
	for _, c := range []struct {
		name    string
		g       *Gang
		members int
		want    int
	}{
		{"a live op short of its order", op(nil), 4, 6},
		{"full", op(nil), 10, 0},
		{"still mustering", op(func(g *Gang) { g.State.OpPhase = gangOpMuster }), 4, 0},
		{"winding down", op(func(g *Gang) { g.State.OpPhase = gangOpWindDown }), 4, 0},
		{"nearly over", op(func(g *Gang) { g.ExpiresAt = now + 60 }), 4, 0},
		{"not the chair's", op(func(g *Gang) { g.State.OrderID = 0 }), 4, 0},
		{"a patrol", op(func(g *Gang) { g.Activity = ActSecurity }), 4, 0},
	} {
		if got := opTopUpWant(c.g, c.members, now); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestRetiredKinds(t *testing.T) {
	for _, k := range []string{cmdKindOreDrop, cmdKindOreDesk, cmdKindStanding} {
		if renewable(k) || againable(k) || repeatKinds[k] {
			t.Errorf("%s may still be renewed, repeated or given again", k)
		}
	}
	if !renewable(cmdKindDirective) || !againable(cmdKindFleet) || !repeatKinds[cmdKindFleet] {
		t.Error("the kinds still given lost their instructions")
	}
}

func TestMiningEscortWant(t *testing.T) {
	for _, c := range []struct{ miners, guns, want int }{
		{1, 0, 1}, {4, 0, 1}, {5, 0, 2}, {8, 0, 2}, {9, 0, 3}, {40, 0, miningEscortMax},
		{6, 1, 1}, {6, 2, 0}, {6, 5, 0}, {0, 0, 0},
	} {
		if got := miningEscortWant(c.miners, c.guns); got != c.want {
			t.Errorf("miningEscortWant(%d, %d) = %d, want %d", c.miners, c.guns, got, c.want)
		}
	}
	picks := []gangRecruitPick{{role: RoleMiner}, {role: RoleHauler}, {role: RoleCombat}, {role: RoleEscort}}
	if got := recruitGuns(picks); got != 2 {
		t.Errorf("guns among the picks: %d, want 2", got)
	}
	if got := escortQuota(ActMining, []gangRecruitPick{{role: RoleMiner}, {role: RoleEscort}}, 10); got != 0 {
		t.Errorf("a Security escort covers the op, yet it asks the bloc for %d", got)
	}
}

func TestOreWorkSeatBarred(t *testing.T) {
	for _, c := range []struct {
		act, role string
		arm       corpArm
		want      bool
	}{
		{ActMining, RoleMiner, armSecurity, true},
		{ActMining, RoleHauler, armSecurity, true},
		{ActIndMining, RoleMiner, armSecurity, true},
		{ActMining, RoleCombat, armSecurity, false},
		{ActMining, RoleEscort, armSecurity, false},
		{ActMining, RoleMiner, armMining, false},
		{ActMining, RoleMiner, "", false},
		{ActCombat, RoleHunter, armSecurity, false},
	} {
		if got := oreWorkSeatBarred(c.act, c.role, c.arm); got != c.want {
			t.Errorf("oreWorkSeatBarred(%s, %s, %q) = %v, want %v", c.act, c.role, c.arm, got, c.want)
		}
	}
}

func TestOpTopUpLive(t *testing.T) {
	now := int64(1_000_000)
	g := &Gang{Enabled: true, Activity: ActMining, ExpiresAt: now + 3600, State: GangState{OpPhase: gangOpLive}}
	if !opTopUpLive(g, now) {
		t.Error("a bot CEO's working op takes escorts")
	}
	if opTopUpWant(g, 2, now) != 0 {
		t.Error("a bot CEO's op takes no extra mining pilots")
	}
}

func TestSeatArm(t *testing.T) {
	for _, c := range []struct {
		act, role string
		want      corpArm
	}{
		{ActMining, RoleMiner, armMining},
		{ActMining, RoleHauler, armMining},
		{ActIndMining, RoleMiner, armMining},
		{ActMining, RoleCombat, armSecurity},
		{ActMining, RoleEscort, armSecurity},
		{ActCombat, RoleHunter, armSecurity},
		{ActCombat, RoleLogi, armSecurity},
		{ActSecurity, RoleTackler, armSecurity},
		{ActPiracy, RoleCombat, armSecurity},
	} {
		if got := seatArm(c.act, c.role); got != c.want {
			t.Errorf("seatArm(%s, %s) = %q, want %q", c.act, c.role, got, c.want)
		}
	}
}

func TestSeatKeyDivisionFirst(t *testing.T) {
	inArm := seatKey{free: true, arm: true}
	if !inArm.beats(seatKey{free: true, hull: true, aff: 9}) {
		t.Error("a free pilot of the seat's division lost to a free pilot of another")
	}
	if inArm.beats(seatKey{free: true, arm: true, aff: 1}) {
		t.Error("division should not settle a tie between two of its own pilots")
	}
	if (seatKey{arm: true, hull: true, aff: 9}).beats(seatKey{free: true}) {
		t.Error("a busy pilot of the seat's division beat a free one: the op would set out short")
	}
}
