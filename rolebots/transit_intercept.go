package rolebots

import (
	"context"
	"math/rand"
	"sync"
)

// Gate traffic in a system nobody is watching.
//
// A gate camp exists to catch ships coming through its gate, but the predation
// pass (combat_botvbot.go) only samples the system every couple of minutes, and
// an unwatched leg spends well under that in each system it crosses: sampled, a
// lane's traffic slips through almost untouched. So the crossing itself asks.
// travelStep calls transitIntercept when a traveler is about to leave through a
// camped gate and again when it lands on one, and the camp gets its chance at
// that ship, then and there, through the same resolvers the pass uses:
//
//   - a pirate camp (piracy.camp, gang.pirate.camp) runs its ambush (ambush);
//   - a gank fleet's scout on a gate calls the strike if the hold is worth it (gankStrike);
//   - a lawful gate hold (combat.gate, gang.checkpoint) engages anyone its rules allow
//     (engageResolve), and a Mercenary checkpoint tolls the rest (checkpointTollOn).
//
// The escape arithmetic is unchanged: a stabilised hauler that aligns before the
// point lands still gets away, so the camp's tackle against the traveler's warp
// core decides most of it. Camps are found through campIndex, rebuilt each
// predation pass, so a crossing with no camp in the system costs a map lookup.

var (
	dialTransitCatchPct = &pvpDial{key: "rolebots.transit.catchPct", def: 0.35, lo: 0, hi: 1, step: 0.05,
		label: "Chance a gate camp gets a ship crossing its gate onto grid (before escape math)"}
	dialTransitCampCooldownSec = &pvpDial{key: "rolebots.transit.campCooldownSec", def: 120, lo: 0, hi: 3600, step: 10,
		label: "Seconds a camp spends on one ship before it can stop the next crossing"}
	dialTransitPerMin = &pvpDial{key: "rolebots.transit.perMin", def: 6, lo: 0, hi: 120, step: 1,
		label: "Most gate-crossing intercepts resolved per minute, server-wide"}
)

func transitDials() []*pvpDial {
	return []*pvpDial{dialTransitCatchPct, dialTransitCampCooldownSec, dialTransitPerMin}
}

type campKind uint8

const (
	campPirate campKind = iota + 1
	campGank
	campLawful
)

// campEntry is one camp on one gate: who the pass found holding it, its gang
// (0 for a loner) and the gate.
type campEntry struct {
	charID int64 // the leader for a pirate or lawful camp, the scout for a gank fleet
	gangID int64
	gateID int64
	kind   campKind
}

// groupKey identifies the camp for the cooldown: the gang, or the loner.
func (e campEntry) groupKey() int64 {
	if e.gangID != 0 {
		return e.gangID
	}
	return -e.charID
}

var (
	campIndexMu sync.Mutex
	campIndex   = map[int64][]campEntry{} // solarSystemID → camps

	transitMu       sync.Mutex
	transitCampLast = map[int64]int64{} // groupKey → unix of its last stop
	transitStops    []int64             // unix stamps of recent stops, for the per-minute cap
	// transitRolled remembers each traveler's last departure roll, so a ship held at a gate
	// (gate wave, convoy) is not rolled again on every retry.
	transitRolled = map[int64]transitRoll{}
)

type transitRoll struct {
	gateID int64
	at     int64
}

// transitRerollSec is how long a departure roll at one gate stands for one traveler.
const transitRerollSec = 60

// campPhases are the phases that hold a gate for the index.
func campPhases() []string {
	return []string{
		string(TaskPiracyCamp), string(TaskGangPirateCamp), string(TaskGangGankScout),
		string(TaskCombatGate), string(TaskGangCheckpoint),
	}
}

// rebuildCampIndex reads every abstract gate camp into campIndex. Run at the top of each
// bot-versus-bot pass, so a camp that broke up stops catching within one pass.
func (m *Mod) rebuildCampIndex(ctx context.Context) {
	phases := campPhases()
	args := make([]interface{}, len(phases))
	for i, p := range phases {
		args[i] = p
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT s.characterID, c.solarSystemID, s.phase,
		       CAST(COALESCE(JSON_VALUE(s.data, '$.piracyGateID'), '0') AS SIGNED),
		       CAST(COALESCE(JSON_VALUE(s.data, '$.combatGateID'), '0') AS SIGNED),
		       CAST(COALESCE(JSON_VALUE(s.data, '$.gangID'), '0') AS SIGNED)
		FROM rolebot_state s
		JOIN rolebot_characters rb ON rb.characterID = s.characterID AND rb.enabled = 1
		JOIN character_ c ON c.characterID = s.characterID
		WHERE s.phase IN (`+placeholders(len(phases))+`) AND COALESCE(c.stationID, 0) = 0`, args...)
	if err != nil {
		rlogf("rolebots: camp index scan: %v", err)
		return
	}
	type row struct {
		charID, sysID, piracyGate, combatGate, gangID int64
		phase                                         string
	}
	var found []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.charID, &r.sysID, &r.phase, &r.piracyGate, &r.combatGate, &r.gangID) == nil {
			found = append(found, r)
		}
	}
	rows.Close()

	gangs := map[int64]*Gang{}
	gangOf := func(id int64) *Gang {
		if id == 0 {
			return nil
		}
		if g, ok := gangs[id]; ok {
			return g
		}
		g, _ := getGang(ctx, m.db, id)
		gangs[id] = g
		return g
	}
	next := map[int64][]campEntry{}
	seen := map[[2]int64]bool{} // {sysID, groupKey}
	for _, r := range found {
		if popIsOffline(r.charID) {
			continue
		}
		e := campEntry{charID: r.charID}
		switch TaskKind(r.phase) {
		case TaskPiracyCamp:
			e.kind, e.gateID = campPirate, r.piracyGate
			if g := gangOf(r.gangID); g != nil {
				e.gangID = g.GangID
			}
		case TaskGangPirateCamp:
			g := gangOf(r.gangID)
			if g == nil || g.State.PirSystemID != r.sysID {
				continue
			}
			e.kind, e.gangID, e.gateID = campPirate, g.GangID, g.State.PirGateID
		case TaskGangGankScout:
			g := gangOf(r.gangID)
			// An undock gank watches a station door, not a gate: the snapshot pass has it.
			if g == nil || g.State.Focus != gangFocusGank || g.State.PirSystemID != r.sysID ||
				g.State.GankStationID != 0 {
				continue
			}
			e.kind, e.gangID, e.gateID = campGank, g.GangID, g.State.PirGateID
		case TaskCombatGate:
			e.kind, e.gateID = campLawful, r.combatGate
			if g := gangOf(r.gangID); g != nil {
				e.gangID = g.GangID
			}
		case TaskGangCheckpoint:
			g := gangOf(r.gangID)
			if g == nil || g.State.CheckpointSystemID != r.sysID {
				continue
			}
			e.kind, e.gangID, e.gateID = campLawful, g.GangID, g.State.CheckpointGateID
		default:
			continue
		}
		if e.gateID == 0 {
			continue
		}
		k := [2]int64{r.sysID, e.groupKey()}
		if seen[k] {
			continue
		}
		seen[k] = true
		next[r.sysID] = append(next[r.sysID], e)
	}
	campIndexMu.Lock()
	campIndex = next
	campIndexMu.Unlock()
}

// campsIn copies the camps standing in a system; nil when there are none.
func campsIn(sysID int64) []campEntry {
	campIndexMu.Lock()
	defer campIndexMu.Unlock()
	if len(campIndex[sysID]) == 0 {
		return nil
	}
	return append([]campEntry(nil), campIndex[sysID]...)
}

// campsOnGate filters camps to the ones holding gateID. Pure.
func campsOnGate(camps []campEntry, gateID int64) []campEntry {
	if gateID == 0 {
		return nil
	}
	var out []campEntry
	for _, e := range camps {
		if e.gateID == gateID {
			out = append(out, e)
		}
	}
	return out
}

// transitAdmit reserves a stop for this camp now: false while the camp is still busy with its
// last ship (cooldown) or the server's per-minute budget is spent. Pure over its arguments.
func transitAdmit(last map[int64]int64, stops []int64, key, now int64, cooldownSec float64,
	perMin int) (bool, []int64) {
	if t, ok := last[key]; ok && float64(now-t) < cooldownSec {
		return false, stops
	}
	kept := stops[:0]
	for _, t := range stops {
		if now-t < 60 {
			kept = append(kept, t)
		}
	}
	if len(kept) >= perMin {
		return false, kept
	}
	return true, kept
}

// transitDepartRolled reports whether this traveler already had its departure roll at this gate
// recently, and records this one if not.
func transitDepartRolled(charID, gateID, now int64) bool {
	transitMu.Lock()
	defer transitMu.Unlock()
	if r, ok := transitRolled[charID]; ok && r.gateID == gateID && now-r.at < transitRerollSec {
		return true
	}
	transitRolled[charID] = transitRoll{gateID: gateID, at: now}
	// Keep the memo from growing without bound: drop stale entries now and then.
	if len(transitRolled) > 4096 {
		for id, r := range transitRolled {
			if now-r.at >= transitRerollSec {
				delete(transitRolled, id)
			}
		}
	}
	return false
}

// transitIntercept gives the camps on gateID in sysID their chance at this traveler. depart is
// true when the ship is about to leave through the gate (still in sysID), false when it has
// just landed on it. Reports whether the traveler's ship was lost: the caller then stops, since
// the loss reset the pilot's state row (loseHull) and the copy in hand is stale.
func (m *Mod) transitIntercept(ctx context.Context, b *botRun, sysID, gateID int64, depart bool) bool {
	if !Master() || !BotPvP() || b == nil || b.ShipID == 0 || b.StationID != 0 {
		return false
	}
	camps := campsOnGate(campsIn(sysID), gateID)
	if len(camps) == 0 || m.systemProjected(sysID) {
		return false
	}
	now := clock.Unix()
	if depart && transitDepartRolled(b.CharID, gateID, now) {
		return false
	}
	shipBefore := b.ShipID
	for _, e := range camps {
		if e.charID == b.CharID || ctx.Err() != nil {
			continue
		}
		transitMu.Lock()
		ok, kept := transitAdmit(transitCampLast, transitStops, e.groupKey(), now,
			dialTransitCampCooldownSec.Get(), int(dialTransitPerMin.Get()))
		transitStops = kept
		transitMu.Unlock()
		if !ok {
			continue
		}
		if !m.interceptBy(ctx, b, sysID, e) {
			continue
		}
		transitMu.Lock()
		transitCampLast[e.groupKey()] = now
		transitStops = append(transitStops, now)
		transitMu.Unlock()
		// Stopped for a fight that is still being fought (warmfight.go): the traveler stays on
		// the gate, so the caller must not carry on with the jump.
		if warmFightHolds(b.CharID) {
			return true
		}
		// One stop per crossing: a ship that got through one camp is off the gate.
		return m.shipLost(ctx, b.CharID, shipBefore)
	}
	return false
}

// shipLost reports whether the pilot no longer sits in the ship it had.
func (m *Mod) shipLost(ctx context.Context, charID, shipBefore int64) bool {
	nb, err := m.loadRun(ctx, charID)
	if err != nil || nb == nil {
		return false
	}
	return nb.ShipID != shipBefore
}

// interceptBy runs one camp's stop on the traveler. True when something happened (a fight, a
// hold-up, a toll); false when the camp let it pass or could not act.
func (m *Mod) interceptBy(ctx context.Context, b *botRun, sysID int64, e campEntry) bool {
	var g *Gang
	if e.gangID != 0 {
		g, _ = getGang(ctx, m.db, e.gangID)
	}
	catch := func(tune float64) bool {
		return rand.Float64() < dialTransitCatchPct.Get()*(tune/abstractPatrolEncounterChance)
	}
	// A camp already in a fight in progress (warmfight.go), or a traveler already in one, is busy.
	if warmFightHolds(e.charID) || warmFightHolds(b.CharID) {
		return false
	}
	switch e.kind {
	case campPirate:
		lb, pirates := m.pirateSide(ctx, e.charID, sysID, g)
		if lb == nil || !m.preyAcceptable(ctx, pirates, b.CharID, b.CorpID) {
			return false
		}
		if !catch(lb.Tune.PatrolEncounterChance) {
			return false
		}
		m.logBot(e.charID, logInfo, "piracy", "%s came through the camped gate in %s",
			b.Name, m.nameOfSystem(ctx, sysID))
		// On the camp's gate, fought over time where a player jumping in finds it (warmfight.go).
		if m.deferAmbush(ctx, lb, pirates, sysID, g, b.CharID, e.charID) {
			return true
		}
		return m.ambush(ctx, lb, pirates, sysID, g, b.CharID)
	case campGank:
		scout, strikers, ok := m.gankSide(ctx, e.charID, sysID, g)
		if !ok {
			return false
		}
		pirates := append([]*pvpCombatant{scout}, strikers...)
		if !m.preyAcceptable(ctx, pirates, b.CharID, b.CorpID) {
			return false
		}
		lb := m.mustRun(ctx, e.charID)
		if !catch(lb.Tune.PatrolEncounterChance) {
			return false
		}
		return m.gankStrike(ctx, e.charID, sysID, g, scout, strikers, b.CharID)
	case campLawful:
		lb, doc, ours, ok := m.engageSide(ctx, e.charID, sysID, g, nil)
		if !ok {
			return false
		}
		var mine []engageCand
		for _, c := range m.pickEngageTargets(ctx, lb, doc, sysID, ours, g) {
			if c.charID == b.CharID {
				mine = append(mine, c)
			}
		}
		if len(mine) > 0 {
			if !catch(lb.Tune.PatrolEncounterChance) {
				return false
			}
			if m.deferEngage(ctx, lb, sysID, g, ours, mine, nil, e.charID) {
				return true
			}
			return m.engageResolve(ctx, lb, sysID, g, ours, mine)
		}
		// Nothing the rules of engagement allow: a Mercenary checkpoint still stops it for the toll.
		if m.checkpointTolls(ctx, sysID, g, doc) && m.preyAcceptable(ctx, ours, b.CharID, b.CorpID) {
			return m.checkpointTollOn(ctx, lb, sysID, g, ours, b.CharID)
		}
	}
	return false
}
