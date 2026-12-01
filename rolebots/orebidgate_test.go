package rolebots

import (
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
	if oreBidGated(veldspar) || oreBidGated(kernite) || oreBidGated(pyroxeres) {
		t.Error("low-tier rock must be left to the bid")
	}
}
