package rolebots

import (
	"context"
	"math"
	"math/rand"
	"sync"
	"sync/atomic"

	evedb "gurimoon/db"
	"gurimoon/destiny"
)

// Where a traveller is, on its warp line, in a warm system nobody has loaded.
//
// An unwatched jump writes the ship's row at its arrival gate and times the whole crossing as
// one abstract leg (sim.go travelStep, unwatchedLegSec). The row stays at that gate until the
// leg ends. A projection built mid-leg used to be born there, parked, then wait out the
// materialise dwell and the rest of the abstract leg before flying the crossing for real: a gate
// full of ships appearing out of nothing and sitting still.
//
// In a warm system (warmscope.go) the crossing is also written here as a timeline: the arrival
// point, the landing off the gate or station it is headed for, and when it aligns, warps and
// lands. A birth reads the timeline (prepareProjection): the ship is put where the crossing has
// reached, and its leg is pulled in (noteWarmRebase) so the sim flies the rest of it for real
// straight away. Nothing reads this for a system outside the warm scope, and the row is still
// written exactly as before.

const (
	auMeters = 149_597_870_700.0
	// motionWarpRampSec is the acceleration and deceleration a warp spends on top of cruising at
	// destiny.WarpSpeedAUperSec, summed: short warps are mostly ramp.
	motionWarpRampSec = 12.0
	// motionArriveSec is the slack kept at the end of a leg for the burn in and the jump or dock.
	motionArriveSec = 5
	// motionKeepSec is how long a leg past its end is kept before the sweep drops it.
	motionKeepSec = 30
)

// motionPhase is where in its crossing a leg puts the ship.
type motionPhase int

const (
	motionParked motionPhase = iota // landed from the jump, dwelling or aligning
	motionWarp                      // in warp toward the exit
	motionLanded                    // off the exit, burning in for the jump or dock
)

func (p motionPhase) String() string {
	switch p {
	case motionWarp:
		return "warp"
	case motionLanded:
		return "landed"
	}
	return "gate"
}

// motionLeg is one crossing of one system.
type motionLeg struct {
	sysID    int64
	from, to destiny.Vec3 // the arrival point, and the landing off the exit
	toID     int64        // the gate or station the leg ends at
	startAt  int64        // unix: the jump in
	warpAt   int64        // unix: aligned, warp begins
	landAt   int64        // unix: out of warp at `to`
	endAt    int64        // unix: the abstract leg ends (the next jump, or the dock approach)
}

var (
	motionMu   sync.Mutex
	motionLegs = map[int64]motionLeg{} // charID -> the crossing in progress

	// Births placed by a timeline instead of at the parked row (warmStatus).
	warmBirthsRebased atomic.Int64

	// warmRebase is the pilots whose leg is to be pulled in to the given unix second on their
	// next turn: a projection is flying the rest of the crossing for real (applyWarmRebase).
	warmRebaseMu sync.Mutex
	warmRebase   = map[int64]int64{}
)

func init() {
	registerCharForget("motionLegs", forgetMotion)
	registerCharForget("warmRebase", func(id int64) {
		warmRebaseMu.Lock()
		delete(warmRebase, id)
		warmRebaseMu.Unlock()
	})
}

// buildMotionLeg times a crossing that lasts legSec from now. dwellSec is the pause on the
// arrival gate and alignSec the hull's align. The warp is sized from the distance; a leg too
// short for all of it squeezes the dwell first, then the warp, never past the leg's end.
// Pure.
func buildMotionLeg(sysID int64, from, to destiny.Vec3, toID, now, legSec int64, dwellSec, alignSec float64) motionLeg {
	warpSec := motionWarpRampSec + to.Sub(from).Len()/(destiny.WarpSpeedAUperSec*auMeters)
	budget := float64(legSec - motionArriveSec)
	if budget < 1 {
		budget = 1
	}
	if over := dwellSec + alignSec + warpSec - budget; over > 0 {
		cut := math.Min(over, dwellSec)
		dwellSec -= cut
		over -= cut
		if over > 0 {
			warpSec = math.Max(1, warpSec-over)
		}
	}
	warpAt := now + int64(math.Round(dwellSec+alignSec))
	landAt := warpAt + int64(math.Ceil(warpSec))
	end := now + legSec
	if landAt > end {
		landAt = end
	}
	if warpAt > landAt {
		warpAt = landAt
	}
	return motionLeg{sysID: sysID, from: from, to: to, toID: toID,
		startAt: now, warpAt: warpAt, landAt: landAt, endAt: end}
}

// motionAt is where the leg puts the ship at unix second t. The warp eases in and out
// (smoothstep), as a warp's speed curve does. Pure.
func motionAt(l motionLeg, t int64) (destiny.Vec3, motionPhase) {
	switch {
	case t < l.warpAt:
		return l.from, motionParked
	case t >= l.landAt:
		return l.to, motionLanded
	}
	f := float64(t-l.warpAt) / float64(l.landAt-l.warpAt)
	f = f * f * (3 - 2*f)
	return l.from.Add(l.to.Sub(l.from).Scale(f)), motionWarp
}

// noteTravelMotion records the crossing a traveller just jumped into, when its system is warm and
// nobody is watching it. The row is already parked at the arrival gate (setSystem); the exit is
// the gate toward the next system on the path, or the station a trip ends at.
func (m *Mod) noteTravelMotion(ctx context.Context, b *botRun, sysID int64) {
	if b == nil || b.State == nil {
		return
	}
	forgetMotion(b.CharID)
	if b.ShipID == 0 || !systemWarm(sysID) {
		return
	}
	d := &b.State.Data
	cels, err := evedb.CachedSystemCelestials(ctx, m.db, sysID)
	if err != nil {
		return
	}
	var exit *evedb.CelestialEntity
	if len(d.Path) > 0 {
		exit = gateTo(cels, d.Path[0])
	} else if d.TargetStationID != 0 {
		exit = celestialByID(cels, d.TargetStationID)
	}
	if exit == nil {
		return
	}
	var from destiny.Vec3
	if err := m.db.QueryRowContext(ctx,
		`SELECT COALESCE(x,0), COALESCE(y,0), COALESCE(z,0) FROM entity WHERE itemID = ?`,
		b.ShipID).Scan(&from.X, &from.Y, &from.Z); err != nil || from.IsZero() {
		return
	}
	cel := destiny.Vec3{X: exit.X, Y: exit.Y, Z: exit.Z}
	to := embodyWarpLanding(from, cel, exit.Radius+embodyLandingBuffer).Add(parkJitter(b.ShipID))
	now := clock.Unix()
	align := d.AlignSec
	if align <= 0 {
		align = alignUnknownSec
	}
	dwell := float64(navGateDwellMinSec + rand.Intn(navGateDwellMaxSec-navGateDwellMinSec+1))
	leg := buildMotionLeg(sysID, from, to, exit.ItemID, now, d.LegEndsAt-now, dwell, align)
	motionMu.Lock()
	motionLegs[b.CharID] = leg
	motionMu.Unlock()
}

// motionPosition is where a warm leg puts this pilot in sysID now; ok is false when it has none
// there or the leg is over.
func motionPosition(charID, sysID, now int64) (destiny.Vec3, motionPhase, motionLeg, bool) {
	motionMu.Lock()
	l, ok := motionLegs[charID]
	motionMu.Unlock()
	if !ok || l.sysID != sysID || now >= l.endAt {
		return destiny.Vec3{}, motionParked, motionLeg{}, false
	}
	pos, ph := motionAt(l, now)
	return pos, ph, l, true
}

func forgetMotion(charID int64) {
	motionMu.Lock()
	delete(motionLegs, charID)
	motionMu.Unlock()
}

// dropMotionIn forgets every leg in the named systems (they left the warm scope).
func dropMotionIn(systems map[int64]bool) {
	motionMu.Lock()
	for id, l := range motionLegs {
		if systems[l.sysID] {
			delete(motionLegs, id)
		}
	}
	motionMu.Unlock()
}

// sweepMotion drops legs well past their end. Called from the fight pass's lane.
func sweepMotion(now int64) {
	motionMu.Lock()
	for id, l := range motionLegs {
		if now-l.endAt > motionKeepSec {
			delete(motionLegs, id)
		}
	}
	motionMu.Unlock()
}

func motionCount() int {
	motionMu.Lock()
	defer motionMu.Unlock()
	return len(motionLegs)
}

// noteWarmRebase asks for this pilot's leg to be pulled in to now on its next turn, and makes
// both lanes treat it as due: the grid lane through the due mirror, the roster pass through its
// wake list.
func noteWarmRebase(charID int64) {
	warmRebaseMu.Lock()
	warmRebase[charID] = clock.Unix()
	warmRebaseMu.Unlock()
	forgetGridDue(charID)
	rosterWakeClear(charID)
	forgetMotion(charID)
}

// applyWarmRebase pulls a travelling pilot's leg in to the moment its projection took over the
// crossing. Only a travel leg: anything else the pilot started since keeps its own clock.
func applyWarmRebase(b *botRun) {
	if b == nil || b.State == nil {
		return
	}
	warmRebaseMu.Lock()
	at, ok := warmRebase[b.CharID]
	delete(warmRebase, b.CharID)
	warmRebaseMu.Unlock()
	if !ok || b.State.Phase != "travel" {
		return
	}
	if b.State.Data.LegEndsAt > at {
		b.State.Data.LegEndsAt = at
	}
}
