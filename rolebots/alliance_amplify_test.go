package rolebots

import (
	"math"
	"testing"
)

// Fix 3: shared grievance and binding stance.

func TestRelBindStance(t *testing.T) {
	cases := []struct {
		name    string
		own     float64
		hasOwn  bool
		bloc    float64
		hasBloc bool
		want    float64
		wantOK  bool
	}{
		{"nothing", 0, false, 0, false, 0, false},
		{"own only", 3, true, 0, false, 3, true},
		{"bloc only", 0, false, -7.5, true, -7.5, true},
		{"mild own yields to enemy", 1, true, -7.5, true, -7.5, true},
		{"mild own yields to friend", -1, true, 7.5, true, 7.5, true},
		{"strong own grudge stands", -5, true, 7.5, true, -5, true},
		{"strong own friendship stands", 5, true, -7.5, true, 5, true},
		{"liked line is strong", StandingLiked, true, -7.5, true, StandingLiked, true},
		{"disliked line is strong", StandingDisliked, true, 7.5, true, StandingDisliked, true},
	}
	for _, c := range cases {
		got, ok := relBindStance(c.own, c.hasOwn, c.bloc, c.hasBloc)
		if got != c.want || ok != c.wantOK {
			t.Errorf("%s: got %v,%v want %v,%v", c.name, got, ok, c.want, c.wantOK)
		}
	}
}

func TestRelBlocBaseline(t *testing.T) {
	if got := relBlocBaseline(2, 0, 1); got != 2 {
		t.Errorf("no bloc stance moved the baseline: %v", got)
	}
	if got := relBlocBaseline(0, -7.5, 0); got != 0 {
		t.Errorf("a disloyal CEO moved: %v", got)
	}
	if got, want := relBlocBaseline(0, -7.5, 1), -7.5*relBlocBlend; math.Abs(got-want) > 1e-9 {
		t.Errorf("full loyalty: got %v want %v", got, want)
	}
	if got := relBlocBaseline(0, -7.5, 5); got < -7.5*relBlocBlend-1e-9 {
		t.Errorf("loyalty over 1 overshot: %v", got)
	}
}

func TestRelMatesOf(t *testing.T) {
	s := &relSnapshot{ally: map[int64]int64{1: 100, 2: 100, 3: 100, 4: 200}}
	got := relMatesOf(s, 2)
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Errorf("mates of 2: %v", got)
	}
	if relMatesOf(s, 9) != nil || relMatesOf(nil, 1) != nil {
		t.Error("a corporation in no alliance has mates")
	}
}

func TestMateHarmWeighting(t *testing.T) {
	ch := Charter{GrievanceWeight: 2, AllianceLoyalty: 0.5}
	if got := relKindCharterMul(incMateHarm, ch); got != 1 {
		t.Errorf("mate harm mul: %v", got)
	}
	if relPactBreaks(relIncident{Kind: incMateHarm, Side: relSideVictim, Weight: -10}) {
		t.Error("a mate's loss broke our own pact")
	}
	if !relPactBreaks(relIncident{Kind: incKill, Side: relSideVictim, Weight: -2}) {
		t.Error("our own kill no longer breaks a pact")
	}
	if relMateHarmKinds[incMateHarm] || relMateHarmKinds[incCrowd] || !relMateHarmKinds[incTowerKill] {
		t.Error("mate harm kinds wrong")
	}
}

// Fix 2: the war fund.

func TestWarFundArithmetic(t *testing.T) {
	if got := warFundShortfall(100, 50, 60, 30); got != 60 {
		t.Errorf("shortfall: %v", got)
	}
	if got := warFundShortfall(100, 50, 200, 0); got != 0 {
		t.Errorf("covered shortfall: %v", got)
	}
	if got := warFundShortfall(100, 0, -5, -5); got != 100 {
		t.Errorf("negative inputs: %v", got)
	}
	for n, want := range map[int]int{0: 0, 1: 0, 3: 0, 4: 1, 7: 2, 10: 3} {
		if got := warFundSlots(n); got != want {
			t.Errorf("slots(%d) = %d want %d", n, got, want)
		}
	}
	if got := warFundDrawOf(30, 50); got != 30 {
		t.Errorf("draw capped by balance: %v", got)
	}
	if got := warFundDrawOf(80, 50); got != 50 {
		t.Errorf("draw capped by bill: %v", got)
	}
	if got := warFundBalance(10, 20); got != 0 {
		t.Errorf("overspent balance: %v", got)
	}
}

func TestWarFundRepayShares(t *testing.T) {
	got := warFundRepayShares(map[int64]float64{1: 300, 2: 100}, 200)
	if got[1] != 150 || got[2] != 50 {
		t.Errorf("pro rata: %v", got)
	}
	got = warFundRepayShares(map[int64]float64{1: 300}, 1000)
	if got[1] != 300 {
		t.Errorf("repay never exceeds paid: %v", got)
	}
	if len(warFundRepayShares(map[int64]float64{1: 300}, 0)) != 0 {
		t.Error("nothing left still repaid")
	}
}

func TestAllianceWarVerdictPooled(t *testing.T) {
	ch := Charter{WarAt: 5}
	reqs := []allianceWarRequest{{Target: 77, Score: 6, Backers: 1}}
	base := allianceWarVerdictIn{Requests: reqs, Fee: 100, Runway: 100, Chest: 50, MaxWars: 1, MemberCorps: 4}

	target, _, short := allianceWarVerdict(base, ch)
	if target != 77 || short != 150 {
		t.Errorf("short chest: target %d short %v", target, short)
	}
	in := base
	in.Pledged = map[int64]float64{77: 150}
	if target, _, short = allianceWarVerdict(in, ch); target != 77 || short != 0 {
		t.Errorf("pooled chest: target %d short %v", target, short)
	}
	in = base
	in.Running = 1
	if target, _, _ = allianceWarVerdict(in, ch); target != 0 {
		t.Error("declared over the executor's cap")
	}
	in.ExtraSlots = 1
	if target, _, _ = allianceWarVerdict(in, ch); target != 77 {
		t.Error("members' extra slot not counted")
	}
	in = base
	in.Requests = []allianceWarRequest{{Target: 77, Score: 1, Backers: 1}}
	if target, _, _ = allianceWarVerdict(in, ch); target != 0 {
		t.Error("a weak case was taken")
	}
}

// Fix 1: the supply web.

func TestSupplyPriceFrac(t *testing.T) {
	got := supplyPriceFrac(0.8)
	bid := buybackBid(0.8)
	if got <= bid || got >= 1 {
		t.Errorf("price %v not between bid %v and value", got, bid)
	}
	if supplyPriceFrac(5) != 1 {
		t.Error("price over full value")
	}
}

func TestMatchSupply(t *testing.T) {
	// Systems: supplier 1 sits at 10, supplier 2 at 20. Buyer factories at 11, 12, 30.
	dist := map[[2]int64]int{
		{1, 11}: 2, {1, 12}: 2, {1, 30}: 40,
		{2, 11}: 9, {2, 12}: 3,
	}
	jumps := func(s, sys int64) (int, bool) {
		j, ok := dist[[2]int64{s, sys}]
		return j, ok
	}
	buyers := []supplyBuyer{
		{CorpID: 101, SystemID: 11, WantValue: 5},
		{CorpID: 102, SystemID: 12, WantValue: 9},
		{CorpID: 103, SystemID: 30, WantValue: 99},
		{CorpID: 2, SystemID: 20, WantValue: 99}, // supplier 2 never feeds itself
	}
	got := matchSupply([]int64{1, 2, 3}, buyers, jumps, 15)
	if got[1].CorpID != 102 {
		t.Errorf("supplier 1: tie at 2 jumps should go to the bigger want, got %d", got[1].CorpID)
	}
	if got[2].CorpID != 102 {
		t.Errorf("supplier 2: nearest is 102, got %d", got[2].CorpID)
	}
	if _, ok := got[3]; ok {
		t.Error("supplier with no buyer in reach was paired")
	}
}

func TestSupplyPick(t *testing.T) {
	stock := map[int64]int64{34: 1000, 35: 500, 36: 0}
	want := map[int64]int64{34: 400, 35: 900, 36: 100, 37: 50}
	vol := map[int64]float64{34: 0.01, 35: 0.01, 36: 0.01}
	value := map[int64]float64{34: 5, 35: 10, 36: 50}
	items := supplyPick(stock, want, vol, value, 1e9)
	if len(items) != 2 || items[0].TypeID != 35 || items[0].Qty != 500 || items[1].TypeID != 34 || items[1].Qty != 400 {
		t.Errorf("pick: %+v", items)
	}
	// The m³ cap: 3 m³ of room, 0.01 each = 300 units of the denser first.
	items = supplyPick(stock, want, vol, value, 3)
	if len(items) != 1 || items[0].TypeID != 35 || items[0].Qty != 300 {
		t.Errorf("capped pick: %+v", items)
	}
}

func TestLoyalSellAllianceWeight(t *testing.T) {
	stops := []marketStop{
		{TypeID: 1, StationID: 10, Price: 100},
		{TypeID: 1, StationID: 20, Price: 105},
	}
	tn := Tuning{Obedience: 1}
	// An own-corp bid at 10: 100 × 1.2 beats 105.
	if got := loyalSell(stops, tn, map[int64]float64{10: 1}); got == nil || got.StationID != 10 {
		t.Errorf("own corp bid not taken: %+v", got)
	}
	// An alliance-mate's bid at 10: 100 × 1.1 still beats 105.
	if got := loyalSell(stops, tn, map[int64]float64{10: allianceLoyalShare}); got == nil || got.StationID != 10 {
		t.Errorf("mate bid not taken: %+v", got)
	}
	// Against 115 the mate's bid loses; the own corporation's still wins.
	stops[1].Price = 115
	if got := loyalSell(stops, tn, map[int64]float64{10: allianceLoyalShare}); got == nil || got.StationID != 20 {
		t.Errorf("mate bid beat a much better market: %+v", got)
	}
	if got := loyalSell(stops, tn, map[int64]float64{10: 1}); got == nil || got.StationID != 10 {
		t.Errorf("own bid lost to 115: %+v", got)
	}
}

// Sov expansion: claim fortresses, the cap, the stricter review and pledge builders.

func TestSovClaimSet(t *testing.T) {
	targets := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	held := map[int64]bool{1: true}
	towered := map[int64]bool{2: true}
	pledgedOther := map[int64]bool{3: true}
	contestable := func(sys int64) bool { return sys != 4 } // 4: NPC null
	got := sovClaimSet(targets, held, towered, pledgedOther, contestable)
	if len(got) != 2 || !got[5] || !got[6] {
		t.Fatalf("claim set = %v, want {5, 6}", got)
	}
	if sovClaimSet(map[int64]bool{1: true}, held, nil, nil, contestable) != nil {
		t.Fatal("nothing to claim should be nil")
	}
}

func TestCapTowersLeavesFortressesOut(t *testing.T) {
	plans := []*towerPlan{
		{Purpose: purposeMining, Status: towerRunning},
		{Purpose: purposeMining, Status: towerGone},
		{Purpose: purposeFortress, Status: towerRunning},
		{Purpose: purposeFortress, Status: towerPlanned},
		{Purpose: purposeRefinery, Status: towerRigging},
	}
	capped, forts := capTowers(plans)
	if capped != 2 || forts != 2 {
		t.Fatalf("capTowers = %d, %d; want 2, 2", capped, forts)
	}
}

func TestDeadWeightTower(t *testing.T) {
	cases := []struct {
		name                string
		wanted, contestable bool
		net, fuel           float64
		want                bool
	}{
		{"slot not wanted", false, false, 0, 100, false},
		{"stands in claimable 0.0", true, true, 0, 100, false},
		{"marginal in empire", true, false, 50, 100, true},
		{"earns its fuel twice over", true, false, 100, 100, false},
		{"no fuel price", true, false, 0, 0, false},
	}
	for _, c := range cases {
		if got := deadWeightTower(c.wanted, c.contestable, c.net, c.fuel); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFortressAppealFloor(t *testing.T) {
	if v := tagAppeal(purposeFortress, []string{"trade"}); math.Abs(v-0.35) > 1e-9 {
		t.Fatalf("untagged fortress appeal = %v, want 0.35", v)
	}
	if v := tagAppeal(purposeFortress, []string{"combat"}); v != 1 {
		t.Fatalf("combat fortress appeal = %v, want 1", v)
	}
	if v := tagAppeal(purposeLab, []string{"trade"}); v != 0 {
		t.Fatalf("lab appeal for a trader = %v, want 0", v)
	}
}

func TestPickSovPledgeBuilderPrefersIdle(t *testing.T) {
	got := pickSovPledgeBuilder([]sovPledgeCand{
		{CorpID: 1, Free: 3e9, Jumps: 1, Building: true},
		{CorpID: 2, Free: 2e8, Jumps: 4},
		{CorpID: 3, Free: 1e8, Jumps: 1},
	})
	if got != 2 {
		t.Fatalf("builder = %d, want 2 (richest of those not building)", got)
	}
	if got := pickSovPledgeBuilder([]sovPledgeCand{{CorpID: 1, Free: 3e9, Building: true}}); got != 1 {
		t.Fatalf("a lone busy member is still named, got %d", got)
	}
}
