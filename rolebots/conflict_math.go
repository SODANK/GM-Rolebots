package rolebots

import (
	"math"
	"math/rand"
	"sort"
)

// The battle arithmetic of the conflict layer (conflict.go), on its own and pure.
//
// The one-shot resolver (resolveTeamFightCmd) runs a fight a second at a time and, every second,
// scans the other side for its weakest hull once per shooter: fine for a gang against a victim,
// quadratic in the pilots for a battle. A battle here lives for minutes and is stepped every
// conflictTickSec, so the same rules are folded into a sort per sub-step:
//
//   - focus fire: a side's guns, applied against the primary it would pick (the weakest living
//     hull, as resolveTeamFight does), are poured down the other side weakest-first, so a volley
//     that kills its primary rolls on to the next, exactly as the per-second loop does;
//   - both sides fire on the same instant, so a hull that dies in a step still shoots in it;
//   - remote repair pools per side and mends the most wounded first; a hull's own repairer
//     mends only itself;
//   - a side under its break-off fraction flees (a commanded one firing at
//     abstractAligningFireFrac, an uncommanded one not at all, as resolveTeamFightCmd), and each
//     fleeing pilot rolls its own escape once its own window has passed (escapeTickChance),
//     held when the other side's points beat its own core. A battle of hundreds bleeds pilots
//     out one by one instead of the whole side vanishing on one roll.
//
// The cost of a step is O(n log n) in the pilots of the two sides, and nothing here reads the
// database: the combatants are built once when a pilot joins (pvpCombatantFor) and carried.

const (
	// battleSubstepSec is the resolution of the step: damage, repair and escape rolls are
	// applied in slices this long. Short enough that a dying hull stops shooting soon after it
	// dies, long enough that a 10 s tick is only a handful of sorts.
	battleSubstepSec = 2
)

// battleSide is one side of a battle as the arithmetic sees it.
type battleSide struct {
	pilots []*pvpCombatant
	// escaped is the pilots that got out; they are no longer in the fight.
	escaped map[int64]bool
	// breakFrac is the share of its living EHP under which the side flees (Tuning.BreakOffFrac).
	breakFrac float64
	// passive is a side that never shoots: prey that would not fight, a mining op caught on its
	// belt with no escort.
	passive bool
	// commanded is a side under a fleet commander: it keeps its guns on the enemy at
	// abstractAligningFireFrac while it leaves. An uncommanded fleeing side stops shooting.
	commanded bool
	// fleeing, and for how many seconds: the escape window counts from the decision.
	fleeing bool
	fleeSec int
}

func newBattleSide(pilots []*pvpCombatant, breakFrac float64, passive bool) *battleSide {
	return &battleSide{pilots: pilots, escaped: map[int64]bool{}, breakFrac: breakFrac, passive: passive}
}

// alive is the side's pilots still in the fight: hull up and not escaped.
func (s *battleSide) alive() []*pvpCombatant {
	out := make([]*pvpCombatant, 0, len(s.pilots))
	for _, c := range s.pilots {
		if c != nil && c.EHP > 0 && !s.escaped[c.CharID] {
			out = append(out, c)
		}
	}
	return out
}

// stepResult is what one step did.
type stepResult struct {
	Dead    [2][]*pvpCombatant
	Escaped [2][]*pvpCombatant
	// Dealt is the damage each side landed in the step, for the ledger.
	Dealt [2]float64
}

// over reports whether the battle has nobody left to fight on one side.
func battleOver(s [2]*battleSide) bool {
	return len(s[0].alive()) == 0 || len(s[1].alive()) == 0
}

// stepBattle advances a battle by sec seconds. rnd drives the escape rolls (a seeded source in
// tests). Pure but for the escape dials read through heldEscapeFactor and sideEscapeWindow.
func stepBattle(s [2]*battleSide, sec int, rnd *rand.Rand) stepResult {
	var res stepResult
	for done := 0; done < sec; done += battleSubstepSec {
		dt := battleSubstepSec
		if sec-done < dt {
			dt = sec - done
		}
		if battleOver(s) {
			break
		}
		battleSubstep(s, float64(dt), rnd, &res)
	}
	return res
}

func battleSubstep(s [2]*battleSide, dt float64, rnd *rand.Rand, res *stepResult) {
	var alive [2][]*pvpCombatant
	for i := range s {
		alive[i] = s[i].alive()
	}
	// The break-off call, on the side's living EHP against its living maximum (as the one-shot
	// resolver judges it).
	for i := range s {
		if s[i].fleeing || s[i].breakFrac <= 0 {
			continue
		}
		cur, max := sideAliveEHP(alive[i])
		if max > 0 && cur/max < s[i].breakFrac {
			s[i].fleeing, s[i].fleeSec = true, 0
		}
	}

	// Both volleys are worked out before either lands: simultaneous fire.
	type volley struct {
		shooters []*pvpCombatant
		shares   []float64
		total    float64
	}
	var v [2]volley
	var targets [2][]*pvpCombatant
	for j := range s {
		targets[j] = append([]*pvpCombatant(nil), alive[j]...)
		sort.Slice(targets[j], func(a, b int) bool {
			if targets[j][a].EHP != targets[j][b].EHP {
				return targets[j][a].EHP < targets[j][b].EHP
			}
			return targets[j][a].CharID < targets[j][b].CharID
		})
	}
	for i := range s {
		j := 1 - i
		if s[i].passive || len(targets[j]) == 0 {
			continue
		}
		frac := 1.0
		if s[i].fleeing {
			if !s[i].commanded {
				continue
			}
			frac = abstractAligningFireFrac
		}
		primary := targets[j][0]
		relief := 1 - ewarSuppression(sideEwar(alive[j]), armedShooters(alive[i]))
		for _, c := range alive[i] {
			if c.DPS <= 0 {
				continue
			}
			d := c.dpsOn(primary) * relief * frac * dt
			if d <= 0 {
				continue
			}
			v[i].shooters = append(v[i].shooters, c)
			v[i].shares = append(v[i].shares, d)
			v[i].total += d
		}
	}
	for i := range s {
		j := 1 - i
		if v[i].total <= 0 {
			continue
		}
		left := v[i].total
		for _, t := range targets[j] {
			if left <= 0 {
				break
			}
			take := math.Min(left, t.EHP)
			t.EHP -= take
			t.Taken += take
			left -= take
			if t.EHP <= 0 {
				t.EHP = 0
				res.Dead[j] = append(res.Dead[j], t)
			}
		}
		landed := v[i].total - left
		res.Dealt[i] += landed
		for k, c := range v[i].shooters {
			c.Dealt += landed * v[i].shares[k] / v[i].total
		}
	}

	// Repair, after the volleys: a hull that died this slice is not mended back.
	for i := range s {
		battleRepair(alive[i], dt)
	}

	// Escapes: each fleeing pilot on its own window and its own core.
	for i := range s {
		if !s[i].fleeing {
			continue
		}
		j := 1 - i
		enemyPts := sideTacklePoints(alive[j])
		for _, c := range alive[i] {
			if c.EHP <= 0 {
				continue
			}
			win := sideEscapeWindow([]*pvpCombatant{c})
			p := escapeTickChance(s[i].fleeSec, win, enemyPts, c.WarpCore, botPvPEscapePerTick, heldEscapeFactor())
			if p <= 0 {
				continue
			}
			// p is a one-second chance; the slice is dt seconds of tries.
			if rnd.Float64() < 1-math.Pow(1-p, dt) {
				s[i].escaped[c.CharID] = true
				res.Escaped[i] = append(res.Escaped[i], c)
			}
		}
		s[i].fleeSec += int(dt)
	}
}

// battleRepair mends one side for dt seconds: each hull's own repairer on itself, then the
// side's pooled remote repair on the most wounded first.
func battleRepair(side []*pvpCombatant, dt float64) {
	var pool float64
	var hurt []*pvpCombatant
	for _, c := range side {
		if c == nil || c.EHP <= 0 {
			continue
		}
		pool += c.RepPerSec * dt
		if c.SelfRepPerSec > 0 {
			c.EHP = math.Min(c.MaxEHP, c.EHP+c.SelfRepPerSec*dt)
		}
		if c.EHP < c.MaxEHP {
			hurt = append(hurt, c)
		}
	}
	if pool <= 0 || len(hurt) == 0 {
		return
	}
	sort.Slice(hurt, func(a, b int) bool {
		return hurt[a].EHP/hurt[a].MaxEHP < hurt[b].EHP/hurt[b].MaxEHP
	})
	for _, c := range hurt {
		if pool <= 0 {
			return
		}
		add := math.Min(pool, c.MaxEHP-c.EHP)
		c.EHP += add
		pool -= add
	}
}
