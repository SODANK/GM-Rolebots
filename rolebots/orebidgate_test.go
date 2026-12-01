package rolebots

import (
	"math"
	"testing"

	evedb "gurimoon/db"
)

func TestOreSellCut(t *testing.T) {
	npc, bot := int64(evedb.SeederCharID), int64(938000001)
	cases := []struct {
		name            string
		bids            []reachBid
		dumpFloor, fair float64
		want            float64
	}{
		{"npc under fair refused", []reachBid{{CharID: npc, Price: 1800}}, 900, 3000, 0},
		{"npc over fair taken", []reachBid{{CharID: npc, Price: 3200}}, 900, 3000, 3200},
		{"player under fair taken", []reachBid{{CharID: bot, Price: 2500}}, 900, 3000, 2500},
		{"player then npc stops at npc",
			[]reachBid{{CharID: bot, Price: 2500}, {CharID: npc, Price: 1800}, {CharID: bot, Price: 1700}},
			900, 3000, 2500},
		{"npc over fair then player under it",
			[]reachBid{{CharID: npc, Price: 3100}, {CharID: bot, Price: 2900}, {CharID: npc, Price: 2000}},
			900, 3000, 2900},
		{"dump floor still bounds", []reachBid{{CharID: bot, Price: 800}}, 900, 3000, 0},
		{"no gate (fair 0) behaves as dump floor",
			[]reachBid{{CharID: npc, Price: 1800}, {CharID: npc, Price: 1000}, {CharID: npc, Price: 500}},
			900, 0, 1000},
	}
	for _, c := range cases {
		if got := oreSellCut(c.bids, c.dumpFloor, c.fair); got != c.want {
			t.Errorf("%s: got %.2f want %.2f", c.name, got, c.want)
		}
	}
}

func TestOreBidGated(t *testing.T) {
	crokite := oreValue{PerUnit: map[int64]float64{34: 1.3, 38: 1.3, 39: 2.6}}
	veldspar := oreValue{PerUnit: map[int64]float64{34: 1}}
	kernite := oreValue{PerUnit: map[int64]float64{34: 1, 36: 2, 37: 1}}
	pyroxeres := oreValue{PerUnit: map[int64]float64{34: 0.9, 35: 0.15, 36: 0.3, 38: 0.01}}
	if !oreBidGated(crokite) {
		t.Error("Crokite carries Zydrine and must be gated")
	}
	// Every rock that refines is judged by value now; the share decides how strict.
	if !oreBidGated(veldspar) || !oreBidGated(kernite) || !oreBidGated(pyroxeres) {
		t.Error("common rock must be behind the value gate too")
	}
	if oreBidGated(oreValue{PerUnit: map[int64]float64{}}) {
		t.Error("rock that refines into nothing has nothing to gate")
	}
	if oreGateShare(crokite) != oreBidMinRefinedShare {
		t.Error("scarce-mineral rock takes the strict share")
	}
	if oreGateShare(kernite) != oreBidMinRefinedShareCommon {
		t.Error("common rock takes the common share")
	}
}

func TestOreGateMineralPrice(t *testing.T) {
	cases := []struct {
		name            string
		bid, norm, base float64
		want            float64
	}{
		{"a live bid wins", 30, 25, 10, 30},
		{"no bid: norm, capped at base", 0, 25, 10, 10},
		{"no bid: norm under base", 0, 8, 10, 8},
		{"no bid, no history: the stable floor", 0, 0, 10, 10 * askFloorFraction},
		{"no base: norm", 0, 8, 0, 8},
	}
	for _, c := range cases {
		if got := oreGateMineralPrice(c.bid, c.norm, c.base); got != c.want {
			t.Errorf("%s: got %.4f want %.4f", c.name, got, c.want)
		}
	}
}

func TestOreGateFloor(t *testing.T) {
	kernite := map[int64]float64{34: 1, 36: 2, 37: 1}
	prices := map[int64]float64{34: 2, 36: 50, 37: 200}
	// (1x2 + 2x50 + 1x200) x 0.5 net x 0.7 share
	if got, want := oreGateFloor(kernite, prices, 0.5, 0.7), 302*0.5*0.7; math.Abs(got-want) > 1e-9 {
		t.Errorf("got %.4f want %.4f", got, want)
	}
	if got := oreGateFloor(kernite, map[int64]float64{}, 0.5, 0.7); got != 0 {
		t.Errorf("unpriced metal must not gate, got %.4f", got)
	}
}

func TestMineralAskCeiling(t *testing.T) {
	if got := mineralAskCeiling(10); got != 10*mineralAskMaxOverBase {
		t.Errorf("got %.4f", got)
	}
	if mineralAskCeiling(0) != 0 {
		t.Error("an unknown base must not cap")
	}
	const trit = int64(34)
	if got := overMineralCap(false, 0, trit, 30, 10); got != 25 {
		t.Errorf("an over-cap refined ask must be cut to 2.5x base, got %.2f", got)
	}
	if overMineralCap(false, 0, trit, 25, 10) != 0 {
		t.Error("an ask at the cap needs no cut")
	}
	if overMineralCap(true, 0, trit, 30, 10) != 0 {
		t.Error("a bid is not an ask")
	}
	if overMineralCap(false, 5, trit, 30, 10) != 0 {
		t.Error("a trader's merchandise (a cost basis) is not refined stock")
	}
	if overMineralCap(false, 0, 587, 30, 10) != 0 {
		t.Error("a non-mineral is not capped")
	}
}
