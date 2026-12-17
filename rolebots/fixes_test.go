package rolebots

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	evedb "gurimoon/db"
)

// A clone is worth a trip only when the wallet can pay for one better than the pilot wears.
func TestCloneWorthBuying(t *testing.T) {
	grades := []cloneGrade{
		{TypeID: 1, SP: 900_000, Price: 0},
		{TypeID: 2, SP: 1_500_000, Price: 1_000_000},
		{TypeID: 3, SP: 3_000_000, Price: 10_000_000},
	}
	need := &grades[2]
	full, part := balanceNeededFor(grades[2].Price)+1, balanceNeededFor(grades[1].Price)+1
	for _, c := range []struct {
		name    string
		balance float64
		wears   int64
		want    int64 // typeID, 0 for nil
	}{
		{"pays in full", full, 900_000, 3},
		{"partial cover beats what it wears", part, 900_000, 2},
		{"partial cover no better than worn", part, 1_500_000, 0},
		{"too poor", 1000, 900_000, 0},
		{"already at the top", full, 3_000_000, 0},
	} {
		var got int64
		if g := cloneWorthBuying(grades, need, c.balance, c.wears); g != nil {
			got = g.TypeID
		}
		if got != c.want {
			t.Errorf("%s: grade %d, want %d", c.name, got, c.want)
		}
	}
	if cloneWorthBuying(grades, nil, full, 0) != nil {
		t.Error("no needed grade, yet something to buy")
	}
}

func TestKeepRookieFloor(t *testing.T) {
	hull := func(id int64, c HullClass) rankedHull { return rankedHull{h: &HullProfile{TypeID: id, Class: c}} }
	all := []rankedHull{hull(10, ClassFrigate), hull(11, ClassCruiser), hull(588, ClassRookie)}
	if got := keepRookieFloor(all, all[:2], 588); len(got) != 3 || got[2].h.TypeID != 588 {
		t.Errorf("the starter hull was not put back: %d hulls", len(got))
	}
	if all[2].h.TypeID != 588 || len(keepRookieFloor(all, all, 588)) != 3 {
		t.Error("a list that has the starter hull was changed")
	}
	if got := keepRookieFloor(all[:2], all[:2], 588); len(got) != 2 {
		t.Error("a hull that cannot do the job was added")
	}

	classes := map[int64]HullClass{588: ClassRookie, 11129: ClassShuttle, 587: ClassFrigate}
	classOf := func(id int64) (HullClass, bool) { c, ok := classes[id]; return c, ok }
	for _, c := range []struct {
		owned map[int64]bool
		want  bool
	}{
		{map[int64]bool{588: true}, true},
		{map[int64]bool{588: true, 11129: true}, true},
		{map[int64]bool{588: true, 587: true}, false},
		{map[int64]bool{588: true, 999: true}, false}, // an unknown hull may be a real one
		{map[int64]bool{11129: true}, false},
	} {
		if got := onlyWorksInRookie(c.owned, 588, classOf); got != c.want {
			t.Errorf("onlyWorksInRookie(%v) = %v", c.owned, got)
		}
	}
}

func TestShelvedBuilds(t *testing.T) {
	const pilot, other, now = int64(-51), int64(-52), int64(5_000_000)
	defer forgetShelvedBuilds(pilot)
	cands := []indCandidate{{TypeID: 1}, {TypeID: 2}, {TypeID: 3}}
	shelveBuild(pilot, 2, now)
	shelveBuild(pilot, 0, now)
	if got, n := withoutShelvedBuilds(pilot, cands, now+60); n != 1 || len(got) != 2 || got[0].TypeID != 1 || got[1].TypeID != 3 {
		t.Errorf("shelved build still in the book: %v (%d)", got, n)
	}
	if _, n := withoutShelvedBuilds(other, cands, now+60); n != 0 {
		t.Error("one pilot's shelf leaked to another")
	}
	if _, n := withoutShelvedBuilds(pilot, cands, now+shelvedBuildTTL); n != 0 {
		t.Error("a shelved build outlived its TTL")
	}
	forgetShelvedBuilds(pilot)
	if _, n := withoutShelvedBuilds(pilot, cands, now+60); n != 0 {
		t.Error("a forgotten pilot kept its shelf")
	}
}

func TestBuildPriceGated(t *testing.T) {
	if buildPriceGated(evidenceLedger) {
		t.Error("a ledger want has no market price to be held to")
	}
	for _, ev := range []string{evidenceShelf, evidenceOwned, evidenceCapability, evidenceBid, evidenceLeak, ""} {
		if !buildPriceGated(ev) {
			t.Errorf("%q escaped the price gate", ev)
		}
	}
}

// The address a pilot set out for is still the address when it lands.
func TestCorpHomeTrip(t *testing.T) {
	const pilot, corp, now = int64(-61), int64(7), int64(5_000_000)
	defer forgetCorpHome(pilot)
	plan := corpAddressPlan{Clone: &corpHomeCandidate{StationID: 60000004, SystemID: 30002780}}
	noteCorpHomeTrip(pilot, corp, plan, now)
	if got, ok := corpHomeTripFor(pilot, corp, now+600); !ok || got.Clone.StationID != 60000004 {
		t.Fatal("the destination was forgotten on the way")
	}
	if _, ok := corpHomeTripFor(pilot, corp+1, now+600); ok {
		t.Error("the trip survived a change of employer")
	}
	if _, ok := corpHomeTripFor(pilot, corp, now+600); ok {
		t.Error("a dropped trip came back")
	}
	noteCorpHomeTrip(pilot, corp, plan, now)
	if _, ok := corpHomeTripFor(pilot, corp, now+corpHomeTripSec); ok {
		t.Error("a trip outlived its time")
	}
	noteCorpHomeTrip(pilot, corp, plan, now)
	(&Mod{}).settleCorpHome(pilot, corp)
	if _, ok := corpHomeTripFor(pilot, corp, now+1); ok {
		t.Error("a settled pilot still has a trip")
	}
}

func TestGridWait(t *testing.T) {
	const piece, now = int64(-71), int64(5_000_000)
	defer clearGridWait(piece)
	if gridHeld(piece, now) {
		t.Error("a structure never refused is held")
	}
	if w := noteGridWait(piece, now); w != gridWaitFirstSec || !gridHeld(piece, now+w-1) || gridHeld(piece, now+w) {
		t.Errorf("first wait %d", w)
	}
	if w := noteGridWait(piece, now); w != 2*gridWaitFirstSec {
		t.Errorf("second wait %d", w)
	}
	for i := 0; i < 10; i++ {
		noteGridWait(piece, now)
	}
	if w := noteGridWait(piece, now); w != gridWaitMaxSec {
		t.Errorf("the wait ran to %d", w)
	}
	sweepGridWaits(now + gridWaitMaxSec)
	if !gridHeld(piece, now) {
		t.Error("swept while its history still counts")
	}
	sweepGridWaits(now + 2*gridWaitMaxSec)
	if gridHeld(piece, now) {
		t.Error("a stale wait was kept")
	}
}

// Routing only the contracts that could still win picks the one routing all of them does.
func TestPickCourierMatchesFullSearch(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	routed, total := 0, 0
	for trial := 0; trial < 3000; trial++ {
		floor := float64(rng.Intn(12)) * 1000
		if trial%5 == 0 {
			floor = math.Inf(-1)
		}
		type road struct {
			jumps int
			risk  float64
			ok    bool
		}
		n := rng.Intn(40)
		roads := make([]road, n)
		cands := make([]courierCand, n)
		for i := range cands {
			least := rng.Intn(20)
			roads[i] = road{jumps: least + rng.Intn(8)*rng.Intn(2), risk: float64(rng.Intn(4)) * 0.1, ok: rng.Intn(10) > 0}
			l := evedb.CourierListing{TotalReward: float64(rng.Intn(30)) * 10_000, Collateral: float64(rng.Intn(5)) * 50_000}
			pickup := rng.Intn(6)
			cands[i] = courierCand{listing: l, pickupJumps: pickup, order: i,
				bound: courierScore(l.TotalReward, l.Collateral, 0, least, pickup)}
		}
		calls := 0
		score := func(c courierCand) *courierPick {
			calls++
			r := roads[c.order]
			s := courierScore(c.listing.TotalReward, c.listing.Collateral, r.risk, r.jumps, c.pickupJumps)
			if !r.ok || s < floor {
				return nil
			}
			return &courierPick{listing: c.listing, jumps: r.jumps, risk: r.risk, score: s}
		}
		var want *courierPick
		for _, c := range cands {
			if p := score(c); p != nil && (want == nil || p.score > want.score) {
				want = p
			}
		}
		calls = 0
		got, _ := pickCourier(cands, floor, score)
		routed, total = routed+calls, total+n
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("trial %d: picked %+v, a full search picks %+v", trial, got, want)
		}
	}
	if routed*2 > total {
		t.Errorf("routed %d of %d contracts: the bound prunes nothing", routed, total)
	}
}

// One shuttle is kept however many there are, and they take no spare hull's place.
func TestPickSurplusHullsShuttles(t *testing.T) {
	hulls := []hullUnit{
		{ItemID: 1, Units: 1, Shuttle: true}, {ItemID: 2, Units: 1, Shuttle: true, AtHome: true},
		{ItemID: 3, Units: 9, Shuttle: true, Packaged: true},
		{ItemID: 4, Units: 1, Base: 100}, {ItemID: 5, Units: 1, Base: 200}, {ItemID: 6, Units: 1, Base: 300},
	}
	got := pickSurplusHulls(hulls, 3)
	if len(got) != 2 || got[1] != 1 || got[3] != 9 {
		t.Errorf("surplus = %v, want shuttles 1 and 3 only", got)
	}
}

func TestStarterHeldLines(t *testing.T) {
	const minerI, gunI, cargo = 483, 561, 1317
	subFor := func(id int64) int64 {
		switch id {
		case minerI:
			return basicMinerTypeID
		case gunI:
			return civGatlingAutocannonTypeID
		}
		return 0
	}
	missing := []ShopItem{
		{TypeID: minerI, Dest: "module", Flag: 27, Qty: 1},
		{TypeID: gunI, Dest: "module", Flag: 28, Qty: 1},
		{TypeID: 222, Dest: "charge", Flag: 28, Qty: 100},
		{TypeID: cargo, Dest: "module", Flag: 11, Qty: 1},
	}
	cases := []struct {
		name  string
		slots map[int64]int64
		want  []int64 // type IDs left
	}{
		{"bare hull", nil, []int64{minerI, gunI, 222, cargo}},
		{"miner stands in", map[int64]int64{27: basicMinerTypeID}, []int64{gunI, 222, cargo}},
		{"any civilian gun stands in, with its charge", map[int64]int64{27: basicMinerTypeID, 28: civGatlingRailgunTypeID}, []int64{cargo}},
		{"a miner is no gun", map[int64]int64{28: basicMinerTypeID}, []int64{minerI, gunI, 222, cargo}},
		{"another real module does not count", map[int64]int64{27: 999}, []int64{minerI, gunI, 222, cargo}},
	}
	for _, c := range cases {
		got := starterHeldLines(missing, c.slots, subFor)
		ids := make([]int64, 0, len(got))
		for _, it := range got {
			ids = append(ids, it.TypeID)
		}
		if fmt.Sprint(ids) != fmt.Sprint(c.want) {
			t.Errorf("%s: left %v, want %v", c.name, ids, c.want)
		}
	}
}
