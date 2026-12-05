package rolebots

import (
	"math"
	"testing"

	"gurimoon/destiny"
)

func TestBuildMotionLegFitsTheLeg(t *testing.T) {
	from := destiny.Vec3{X: 0}
	to := destiny.Vec3{X: 10 * auMeters}
	l := buildMotionLeg(1, from, to, 77, 1000, 60, 10, 5)
	if l.startAt != 1000 || l.endAt != 1060 {
		t.Fatalf("leg bounds = %d..%d, want 1000..1060", l.startAt, l.endAt)
	}
	if l.warpAt != 1015 {
		t.Fatalf("warpAt = %d, want 1015 (dwell 10 + align 5)", l.warpAt)
	}
	// 10 AU at 3 AU/s plus the ramp: about 15.3 s of warp.
	if l.landAt < 1029 || l.landAt > 1032 {
		t.Fatalf("landAt = %d, want about 1031", l.landAt)
	}
	if l.landAt > l.endAt-motionArriveSec {
		t.Fatalf("landing %d leaves no time to burn in before %d", l.landAt, l.endAt)
	}
}

func TestBuildMotionLegSqueezesAShortLeg(t *testing.T) {
	from := destiny.Vec3{}
	to := destiny.Vec3{X: 60 * auMeters} // 32 s of warp on its own
	l := buildMotionLeg(1, from, to, 77, 0, 30, 15, 6)
	if l.warpAt > l.landAt || l.landAt > l.endAt {
		t.Fatalf("timeline out of order: warp %d land %d end %d", l.warpAt, l.landAt, l.endAt)
	}
	if l.warpAt != 6 {
		t.Fatalf("warpAt = %d, want the dwell squeezed out (6)", l.warpAt)
	}
}

func TestMotionAtPhases(t *testing.T) {
	l := motionLeg{from: destiny.Vec3{X: 0}, to: destiny.Vec3{X: 100}, warpAt: 10, landAt: 20, endAt: 30}
	if p, ph := motionAt(l, 5); ph != motionParked || p.X != 0 {
		t.Fatalf("t=5: %v %v, want parked at 0", p, ph)
	}
	p, ph := motionAt(l, 15)
	if ph != motionWarp || math.Abs(p.X-50) > 1e-9 {
		t.Fatalf("t=15: %v %v, want mid-warp at 50", p, ph)
	}
	if p, _ := motionAt(l, 11); p.X <= 0 || p.X >= 10 {
		t.Fatalf("t=11: x=%v, want an eased start under 10", p.X)
	}
	if p, ph := motionAt(l, 25); ph != motionLanded || p.X != 100 {
		t.Fatalf("t=25: %v %v, want landed at 100", p, ph)
	}
}

func TestMotionPositionIgnoresOtherSystemsAndEndedLegs(t *testing.T) {
	const char = 900001
	motionMu.Lock()
	motionLegs[char] = motionLeg{sysID: 5, from: destiny.Vec3{X: 1}, to: destiny.Vec3{X: 2},
		startAt: 0, warpAt: 10, landAt: 20, endAt: 30}
	motionMu.Unlock()
	defer forgetMotion(char)
	if _, _, _, ok := motionPosition(char, 6, 15); ok {
		t.Fatal("a leg in another system answered")
	}
	if _, _, _, ok := motionPosition(char, 5, 30); ok {
		t.Fatal("an ended leg answered")
	}
	if _, ph, _, ok := motionPosition(char, 5, 15); !ok || ph != motionWarp {
		t.Fatalf("mid-leg: ok=%v phase=%v, want warp", ok, ph)
	}
	dropMotionIn(map[int64]bool{5: true})
	if motionCount() != 0 {
		t.Fatal("dropMotionIn left the leg")
	}
}

func TestApplyWarmRebaseTravelOnly(t *testing.T) {
	const char = 900002
	warmRebaseMu.Lock()
	warmRebase[char] = 500
	warmRebaseMu.Unlock()
	b := &botRun{CharID: char, State: &SimState{Phase: "mining.mine"}}
	b.State.Data.LegEndsAt = 900
	applyWarmRebase(b)
	if b.State.Data.LegEndsAt != 900 {
		t.Fatal("a non-travel leg was pulled in")
	}

	warmRebaseMu.Lock()
	warmRebase[char] = 500
	warmRebaseMu.Unlock()
	b.State.Phase = "travel"
	applyWarmRebase(b)
	if b.State.Data.LegEndsAt != 500 {
		t.Fatalf("LegEndsAt = %d, want 500", b.State.Data.LegEndsAt)
	}
	// Consumed: a second turn keeps its own clock.
	b.State.Data.LegEndsAt = 900
	applyWarmRebase(b)
	if b.State.Data.LegEndsAt != 900 {
		t.Fatal("the rebase applied twice")
	}
}

func TestWarmScopeForTakesNeighbourConstellations(t *testing.T) {
	// 1,2 in constellation 10; 3 in 20 and next to 2; 4 in 30, two jumps out.
	adj := map[int64][]int64{1: {2}, 2: {1, 3}, 3: {2, 4}, 4: {3}}
	con := map[int64]int64{1: 10, 2: 10, 3: 20, 4: 30}
	members := map[int64][]int64{10: {1, 2}, 20: {3}, 30: {4}}
	conOf := func(s int64) int64 { return con[s] }
	mem := func(c int64) []int64 { return members[c] }

	sys, cons := warmScopeFor(map[int64]bool{2: true}, adj, conOf, mem)
	for _, s := range []int64{1, 2, 3} {
		if !sys[s] {
			t.Fatalf("system %d missing from %v", s, sys)
		}
	}
	if sys[4] || cons[30] {
		t.Fatalf("two jumps into another constellation should stay cold: %v", sys)
	}
	if len(cons) != 2 {
		t.Fatalf("constellations = %v, want 10 and 20", cons)
	}
}

func TestWidenToConstellations(t *testing.T) {
	ring := map[int64]bool{9: true}
	here := map[int64]bool{1: true}
	widenToConstellations(ring, here, func(int64) int64 { return 10 },
		func(int64) []int64 { return []int64{1, 2, 3} })
	if !ring[2] || !ring[3] || !ring[9] || ring[1] {
		t.Fatalf("ring = %v, want 2,3,9 and not the occupied 1", ring)
	}
}

func TestWarmFightSecBounds(t *testing.T) {
	if got := warmFightSec(100, 1e6, 100, 1e6, false); got != warmFightMaxSec {
		t.Fatalf("long fight = %d, want the ceiling %d", got, warmFightMaxSec)
	}
	if got := warmFightSec(1000, 1000, 1000, 1000, false); got != warmFightMinSec {
		t.Fatalf("short fight = %d, want the floor %d", got, warmFightMinSec)
	}
	if got := warmFightSec(0, 0, 0, 0, true); got != warmFightMinSec+warmFightDemandSec {
		t.Fatalf("unarmed robbery = %d, want floor plus demand", got)
	}
	// 90 s: the victim's 9000 EHP under 100 DPS, the shorter of the two lives.
	if got := warmFightSec(100, 50000, 10, 9000, false); got != 90 {
		t.Fatalf("got %d, want 90", got)
	}
}

func TestReleaseFightFreesTheCastOnce(t *testing.T) {
	warmFightMu.Lock()
	warmFightSeq++
	id := warmFightSeq
	warmFights[id] = &warmFight{id: id, cast: []int64{900003, 900004}}
	warmHeldBy[900003], warmHeldBy[900004] = id, id
	warmFightMu.Unlock()

	if !warmFightHolds(900003) || !anyHeld([]int64{1, 900004}) {
		t.Fatal("the cast is not held")
	}
	if _, ok := releaseFight(id); !ok {
		t.Fatal("release refused")
	}
	if warmFightHolds(900003) || warmFightHolds(900004) {
		t.Fatal("release left a pilot held")
	}
	if _, ok := releaseFight(id); ok {
		t.Fatal("a fight released twice")
	}
}

func TestSceneOffsetIsStableAndInRange(t *testing.T) {
	a, b := sceneOffset(12345), sceneOffset(12345)
	if a != b {
		t.Fatal("offset not stable for one ship")
	}
	if d := a.Len(); d < warmSceneMinM-1 || d > warmSceneMaxM+1 {
		t.Fatalf("offset %f m outside %v..%v", d, warmSceneMinM, warmSceneMaxM)
	}
}
