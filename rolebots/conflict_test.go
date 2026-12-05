package rolebots

import (
	"math/rand"
	"testing"
	"time"
)

func testFighter(id int64, dps, ehp float64) *pvpCombatant {
	return &pvpCombatant{
		abstractCombatant: &abstractCombatant{DPS: dps, EHP: ehp, MaxEHP: ehp},
		CharID:            id,
		Name:              "p",
	}
}

func testSide(base int64, n int, dps, ehp float64) []*pvpCombatant {
	out := make([]*pvpCombatant, n)
	for i := range out {
		out[i] = testFighter(base+int64(i), dps, ehp)
	}
	return out
}

// Focus fire: a volley that overkills its primary rolls on to the next weakest, and the damage
// each side lands is what came off the other side's hulls.
func TestStepBattleFocusFireRollsOn(t *testing.T) {
	a := newBattleSide(testSide(1, 1, 100, 1e9), 0, false)
	b := newBattleSide([]*pvpCombatant{testFighter(10, 0, 150), testFighter(11, 0, 500), testFighter(12, 0, 50)}, 0, false)
	res := stepBattle([2]*battleSide{a, b}, 4, rand.New(rand.NewSource(1)))
	// 400 damage in 4 s: the 50 dies, then the 150, then 200 into the 500.
	if len(res.Dead[1]) != 2 {
		t.Fatalf("dead = %d, want 2", len(res.Dead[1]))
	}
	if got := b.pilots[1].EHP; got != 300 {
		t.Fatalf("survivor EHP = %v, want 300", got)
	}
	if res.Dealt[0] != 400 || a.pilots[0].Dealt != 400 {
		t.Fatalf("dealt = %v / %v, want 400", res.Dealt[0], a.pilots[0].Dealt)
	}
}

// Simultaneous fire: both sides land their volley in the slice where they kill each other.
func TestStepBattleSimultaneous(t *testing.T) {
	a := newBattleSide([]*pvpCombatant{testFighter(1, 100, 150)}, 0, false)
	b := newBattleSide([]*pvpCombatant{testFighter(2, 100, 150)}, 0, false)
	res := stepBattle([2]*battleSide{a, b}, 2, rand.New(rand.NewSource(1)))
	if len(res.Dead[0]) != 1 || len(res.Dead[1]) != 1 {
		t.Fatalf("want a trade, got dead %d/%d", len(res.Dead[0]), len(res.Dead[1]))
	}
}

// Square law: the bigger fleet of equal hulls wins with most of its numbers left, the way
// focus fire makes numbers count.
func TestStepBattleNumbersCount(t *testing.T) {
	a := newBattleSide(testSide(1, 200, 50, 5000), 0, false)
	b := newBattleSide(testSide(1000, 100, 50, 5000), 0, false)
	s := [2]*battleSide{a, b}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 200 && !battleOver(s); i++ {
		stepBattle(s, 10, rnd)
	}
	if len(b.alive()) != 0 {
		t.Fatalf("smaller fleet still has %d", len(b.alive()))
	}
	// Lanchester: survivors ~ sqrt(200² - 100²) ≈ 173.
	if n := len(a.alive()); n < 160 || n > 185 {
		t.Fatalf("survivors = %d, want about 173", n)
	}
}

// Passive sides never shoot; repair pools onto the most wounded.
func TestStepBattlePassiveAndRepair(t *testing.T) {
	prey := testFighter(2, 1000, 100)
	a := newBattleSide([]*pvpCombatant{testFighter(1, 10, 1000)}, 0, false)
	b := newBattleSide([]*pvpCombatant{prey}, 0, true)
	stepBattle([2]*battleSide{a, b}, 2, rand.New(rand.NewSource(1)))
	if a.pilots[0].EHP != 1000 {
		t.Fatalf("passive side shot back")
	}

	hurt := testFighter(5, 0, 1000)
	hurt.EHP = 100
	medic := testFighter(6, 0, 1000)
	medic.RepPerSec = 50
	battleRepair([]*pvpCombatant{hurt, medic}, 2)
	if hurt.EHP != 200 {
		t.Fatalf("repair landed %v, want 200", hurt.EHP)
	}
}

// A battle of a few hundred a side steps in well under a millisecond per tick: the point of the
// aggregate arithmetic.
func TestStepBattleCost(t *testing.T) {
	a := newBattleSide(testSide(1, 300, 300, 20000), 0.3, false)
	b := newBattleSide(testSide(10000, 300, 300, 20000), 0.3, false)
	start := time.Now()
	stepBattle([2]*battleSide{a, b}, 10, rand.New(rand.NewSource(1)))
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("one 10 s step of 300v300 took %s", d)
	}
}
