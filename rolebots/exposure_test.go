package rolebots

import (
	"testing"

	evedb "gurimoon/db"
)

// Every registered task classifies its exposure coherently: a new in-space phase has to say
// whether rats reach it, and shelter is only for a ship in space.
func TestTaskRegistryExposureClassified(t *testing.T) {
	if err := validateTaskRegistry(); err != nil {
		t.Fatal(err)
	}
}

func TestNpcExposureProblem(t *testing.T) {
	cases := []struct {
		name string
		def  TaskDef
		bad  bool
	}{
		{"docked plain", TaskDef{Kind: "x.docked", Posture: PostureDocked}, false},
		{"docked sheltered", TaskDef{Kind: "x.docked", Posture: PostureDocked, Sheltered: true}, true},
		{"belt exposed", TaskDef{Kind: "x.belt", Posture: PostureWorkBelt, Exposed: true}, false},
		{"hold unclassified", TaskDef{Kind: "x.hold", Posture: PostureHold}, true},
		{"travel listed", TaskDef{Kind: TaskTravel, Posture: PostureTransit}, false},
		{"travel exposed and listed", TaskDef{Kind: TaskTravel, Posture: PostureTransit, Exposed: true}, true},
	}
	for _, c := range cases {
		if got := npcExposureProblem(c.def) != ""; got != c.bad {
			t.Errorf("%s: problem=%v, want %v (%q)", c.name, got, c.bad, npcExposureProblem(c.def))
		}
	}
}

// Every phase is prey to other pilots unless it shelters inside a force field.
func TestPvpExposedPhase(t *testing.T) {
	for _, p := range []TaskKind{TaskTravel, TaskTravelDock, TaskCourierPickup, TaskTradeBuy,
		TaskGangHaulLoad, TaskMineWork, TaskPosSurvey, TaskIdle} {
		if !pvpExposedPhase(string(p)) {
			t.Errorf("%s should be exposed to other pilots", p)
		}
	}
	for _, p := range []TaskKind{TaskTowerJob, TaskTowerRefine} {
		if pvpExposedPhase(string(p)) {
			t.Errorf("%s sits inside a force field and should be sheltered", p)
		}
	}
	where, args := pvpExposedWhere()
	if len(args) != len(shelteredPhases()) || where == "" {
		t.Errorf("where=%q args=%v", where, args)
	}
}

func TestPreyVisibility(t *testing.T) {
	if got := preyVisibility(string(TaskTravel)); got != dialTransitPreyWeight.Get() {
		t.Errorf("travel weight %v", got)
	}
	if got := preyVisibility(string(TaskTravelDock)); got != dialTransitPreyWeight.Get() {
		t.Errorf("travel.dock weight %v", got)
	}
	if got := preyVisibility(string(TaskPiracyLieLow)); got != dialHiddenPreyWeight.Get() {
		t.Errorf("lie-low weight %v", got)
	}
	for _, p := range []TaskKind{TaskMineWork, TaskCombatSite, TaskGangHaulLoad, TaskCourierHaul} {
		if got := preyVisibility(string(p)); got != 1 {
			t.Errorf("%s weight %v, want 1", p, got)
		}
	}
}

func TestCampsOnGate(t *testing.T) {
	camps := []campEntry{
		{charID: 1, gateID: 100, kind: campPirate},
		{charID: 2, gangID: 7, gateID: 200, kind: campGank},
		{charID: 3, gateID: 100, kind: campLawful},
	}
	if got := campsOnGate(camps, 100); len(got) != 2 || got[0].charID != 1 || got[1].charID != 3 {
		t.Errorf("gate 100: %+v", got)
	}
	if got := campsOnGate(camps, 300); len(got) != 0 {
		t.Errorf("gate 300 should hold nobody: %+v", got)
	}
	if got := campsOnGate(camps, 0); got != nil {
		t.Errorf("an unresolved gate matches nothing: %+v", got)
	}
	if camps[1].groupKey() != 7 || camps[0].groupKey() != -1 {
		t.Errorf("group keys %d %d", camps[1].groupKey(), camps[0].groupKey())
	}
}

func TestTransitAdmit(t *testing.T) {
	last := map[int64]int64{5: 1000}
	// Still on its last ship.
	if ok, _ := transitAdmit(last, nil, 5, 1060, 120, 6); ok {
		t.Error("camp inside its cooldown was admitted")
	}
	// Cooldown over.
	if ok, _ := transitAdmit(last, nil, 5, 1121, 120, 6); !ok {
		t.Error("camp past its cooldown was refused")
	}
	// Server budget: six stops in the last minute fill it; older stamps are pruned.
	stops := []int64{900, 1000, 1001, 1002, 1003, 1004, 1005}
	ok, kept := transitAdmit(last, stops, 9, 1010, 120, 6)
	if ok || len(kept) != 6 {
		t.Errorf("budget full: ok=%v kept=%v", ok, kept)
	}
	ok, kept = transitAdmit(last, []int64{900, 1000}, 9, 1010, 120, 6)
	if !ok || len(kept) != 1 {
		t.Errorf("budget room: ok=%v kept=%v", ok, kept)
	}
}

func TestTransitDepartRolledOncePerGate(t *testing.T) {
	const char = 424242
	delete(transitRolled, char)
	if transitDepartRolled(char, 10, 5000) {
		t.Fatal("first roll reported as already rolled")
	}
	if !transitDepartRolled(char, 10, 5030) {
		t.Error("a held ship rolled again at the same gate")
	}
	if transitDepartRolled(char, 11, 5031) {
		t.Error("a different gate is a different roll")
	}
	if transitDepartRolled(char, 11, 5031+transitRerollSec) {
		t.Error("the roll should stand only transitRerollSec")
	}
	delete(transitRolled, char)
}

func TestCourierScore(t *testing.T) {
	// No risk: reward over every leg, pickup included.
	if got := courierScore(100_000, 1_000_000, 0, 8, 2); got != 10_000 {
		t.Errorf("riskless score %v", got)
	}
	// Same system, already there: one leg.
	if got := courierScore(50_000, 0, 0, 0, 0); got != 50_000 {
		t.Errorf("same-system score %v", got)
	}
	// Risk eats the reward and stakes the collateral.
	safe := courierScore(100_000, 1_000_000, 0, 10, 0)
	risky := courierScore(100_000, 1_000_000, 0.1, 10, 0)
	if risky >= safe || risky >= 0 {
		t.Errorf("a 10%% loss on 1M collateral should sink a 100k run: safe=%v risky=%v", safe, risky)
	}
}

func TestCourierInTime(t *testing.T) {
	if !courierInTime(1000, 0, 50, 10) {
		t.Error("no deadline is always in time")
	}
	perLeg := float64(jumpLegMaxSec) + 10*alignLegFactor
	need := int64(10*perLeg) + courierExpirySlackSec
	if !courierInTime(1000, 1000+need, 10, 10) {
		t.Error("exactly enough time refused")
	}
	if courierInTime(1000, 1000+need-1, 10, 10) {
		t.Error("a second short accepted")
	}
}

func TestCourierRouteRisk(t *testing.T) {
	a, b := laneKey(1, 2)
	c, d := laneKey(2, 3)
	setGateKillsForTest(map[[2]int64]gateViolence{
		{a, b}: {Prey: 2},
		{c, d}: {Contested: 4},
	})
	defer forgetGateKills()
	// 2 prey + 0.5*4 contested = 4 danger units.
	want := 4 * courierLossPerDanger
	if got := courierRouteRisk(1, []int64{2, 3}); got < want-1e-9 || got > want+1e-9 {
		t.Errorf("risk %v, want %v", got, want)
	}
	if got := courierRouteRisk(5, nil); got != 0 {
		t.Errorf("same-system risk %v", got)
	}
	setGateKillsForTest(map[[2]int64]gateViolence{{a, b}: {Prey: 1000}})
	if got := courierRouteRisk(1, []int64{2}); got != courierMaxLoss {
		t.Errorf("risk should cap at %v, got %v", courierMaxLoss, got)
	}
}

func TestCourierFliesTheHauler(t *testing.T) {
	if jobFor(ActCourier) != JobTrade {
		t.Errorf("courier job %q, want %q", jobFor(ActCourier), JobTrade)
	}
}

func TestTakeableCargoKeepsCourierPackage(t *testing.T) {
	in := []evedb.CargoItem{
		{TypeID: 34, Quantity: 100},
		{TypeID: evedb.TypePlasticWrap, Quantity: 1},
		{TypeID: 35, Quantity: 5},
	}
	out := takeableCargo(in)
	if len(out) != 2 {
		t.Fatalf("got %+v", out)
	}
	for _, it := range out {
		if it.TypeID == evedb.TypePlasticWrap {
			t.Error("a courier package was offered to the pirate")
		}
	}
	if in[1].TypeID != evedb.TypePlasticWrap {
		t.Error("takeableCargo modified its input")
	}
}

func TestInStationBand(t *testing.T) {
	if !inStationBand(60003760) || inStationBand(30000142) || inStationBand(1_000_000_000) {
		t.Error("station band wrong")
	}
}
