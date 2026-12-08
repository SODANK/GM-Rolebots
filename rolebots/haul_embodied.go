package rolebots

import (
	"time"

	evedb "gurimoon/db"
	"gurimoon/destiny"
)

// The mining op's hauler on grid. A hauler in gang.haul.load holds by posture (PostureHold), which
// on its own would circle the station while the sim emptied the cans in the database. Here the
// projection flies the job a watching player expects: warp to the op's cans, burn over to each,
// and sit beside it while gangHaulLoadStep takes it (the take, and its fleet-ore accounting, stay
// in the sim step, which only takes a can this ship is beside: haulCansInReach). With no can on
// grid the hauler waits on the op's belt. The drop run is the ordinary travel.dock flight.

const (
	// haulNoBelt marks a hauling projection whose leg carries no op belt (cans left behind in
	// another system): it still flies to the cans, with nowhere to wait between them.
	haulNoBelt int64 = -1
	// haulWarpLandM is how far off a can a warp to it lands. A warp's exit is target.Radius plus
	// embodyLandingBuffer, so the can's warp target carries a negative radius to land this close.
	haulWarpLandM = 2_000.0
	// haulCanGiveUp is how long the projection flies at one can before leaving it to the sim's
	// fallback take: long enough for an industrial to burn a warp-in's leftover distance.
	haulCanGiveUp = 3 * time.Minute
	// haulReachGiveUpSec is how long gangHaulLoadStep waits on an embodied hauler that has
	// reached no can before it takes them anyway, so ore is never stranded by a stuck helm.
	haulReachGiveUpSec = 240
)

// haulEmbodyTick flies a hauling projection to the op's next can. True while it owns the helm.
func (m *Mod) haulEmbodyTick(eb *embodiedBot, now time.Time) bool {
	if eb.ent == nil || eb.ss == nil {
		return false
	}
	eb.mu.Lock()
	belt, canID, since := eb.haulBeltID, eb.haulCan, eb.haulSince
	dead, fighting, fleeing, warping := eb.dead, eb.fighting, eb.fleeing, eb.warping
	eb.mu.Unlock()
	if belt == 0 || dead || fighting || fleeing {
		return false
	}
	if warping {
		return true
	}
	if canID == 0 {
		if canID = m.haulNextCan(eb); canID == 0 {
			// Nothing to collect on grid: wait on the op belt, where the next can will land.
			if belt > 0 {
				m.flyToCelestial(eb, belt)
			}
			return true
		}
		since = now
		eb.mu.Lock()
		eb.haulCan, eb.haulSince = canID, now
		eb.mu.Unlock()
	}
	skip := func() {
		eb.mu.Lock()
		if eb.haulSkip == nil {
			eb.haulSkip = map[int64]bool{}
		}
		eb.haulSkip[canID] = true
		eb.haulCan = 0
		eb.mu.Unlock()
	}
	pos, ok := eb.ss.GetLootContainerPosition(uint32(canID))
	if !ok {
		// Emptied by the sim's take (the can despawns) or by somebody else: on to the next.
		eb.mu.Lock()
		eb.haulCan = 0
		eb.mu.Unlock()
		return true
	}
	d := eb.ent.Pos().Sub(pos).Len()
	if d <= siteLootReachM {
		return true // beside it: gangHaulLoadStep takes it on its next pass
	}
	if now.Sub(since) > haulCanGiveUp {
		m.logBot(eb.charID, logInfo, "gang", "could not get alongside a can in time — leaving it to the next pass")
		skip()
		return true
	}
	if d > navWarpMinRange {
		eb.mu.Lock()
		hold := now.Before(eb.warpAskAfter)
		eb.mu.Unlock()
		if hold {
			return true
		}
		target := evedb.CelestialEntity{
			ItemID: canID, X: pos.X, Y: pos.Y, Z: pos.Z,
			Radius: haulWarpLandM - embodyLandingBuffer,
			Name:   "the op's cans",
		}
		if !m.startEmbodyWarpTo(eb, target, warpDiscretionary) {
			eb.mu.Lock()
			eb.warpAskAfter = now.Add(warpRetryDelay())
			eb.mu.Unlock()
			return true
		}
		m.logBot(eb.charID, logInfo, "embody", "warping to the op's cans (%.0fkm off)", d/1000)
		eb.mu.Lock()
		eb.haulSince = now // the approach clock starts when the warp lands
		eb.mu.Unlock()
		return true
	}
	m.embodyApproach(eb, uint32(canID), siteLootApproachM, 0)
	return true
}

// endHaulFlight takes the helm back from haulEmbodyTick for a hauler leaving the cans.
func endHaulFlight(charID int64) {
	eb := liveProjection(charID)
	if eb == nil {
		return
	}
	eb.mu.Lock()
	eb.haulBeltID, eb.haulCan, eb.haulSkip = 0, 0, nil
	eb.mu.Unlock()
}

// haulNextCan is the nearest can on this system's grid that the hauler's fleet owns and that this
// leg has not given up on.
func (m *Mod) haulNextCan(eb *embodiedBot) int64 {
	eb.mu.Lock()
	gangID, skipped := eb.gangID, eb.haulSkip
	eb.mu.Unlock()
	if gangID == 0 {
		return 0
	}
	balls, slims, _ := eb.ss.GetLootContainers()
	var cands []gridCan
	for i := range balls {
		if i >= len(slims) {
			break
		}
		if slims[i].TypeID != evedb.TypeCargoContainer {
			continue
		}
		cands = append(cands, gridCan{ID: slims[i].ItemID, Owner: slims[i].OwnerID, Pos: balls[i].Pos})
	}
	return nearestOwnedCan(eb.ent.Pos(), cands, skipped, 0, func(owner int64) bool {
		return owner == eb.charID || m.gangOfCharCached(owner) == gangID
	})
}

// gridCan is one container ball as the can pickers see it.
type gridCan struct {
	ID, Owner int64
	Pos       destiny.Vec3
}

// nearestOwnedCan is the nearest can whose owner passes owned, skipping the given ones and any
// further than rangeM (0 = no limit). 0 when none. Pure.
func nearestOwnedCan(here destiny.Vec3, cans []gridCan, skip map[int64]bool, rangeM float64, owned func(int64) bool) int64 {
	best, bestD := int64(0), 0.0
	for _, c := range cans {
		if skip[c.ID] || !owned(c.Owner) {
			continue
		}
		d := here.Sub(c.Pos).Len()
		if (rangeM > 0 && d > rangeM) || (best != 0 && d >= bestD) {
			continue
		}
		best, bestD = c.ID, d
	}
	return best
}

// haulCansInReach splits the op's cans for an embodied hauler: the ones it may take now (beside the
// ship, or with no ball on grid to fly to, as a can spawned while the system was unloaded) and
// whether a can with ore is still out of reach. posOf is the can's live ball position. Pure.
func haulCansInReach(here destiny.Vec3, cans []gangCan, posOf func(int64) (destiny.Vec3, bool), reach float64) (take []gangCan, waiting bool) {
	for _, c := range cans {
		if c.UsedM3 <= 0 {
			continue
		}
		pos, live := posOf(c.CanID)
		if !live || here.Sub(pos).Len() <= reach {
			take = append(take, c)
			continue
		}
		waiting = true
	}
	return take, waiting
}
