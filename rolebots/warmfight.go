package rolebots

import (
	"context"
	"math"
	"math/rand"
	"sync"
	"sync/atomic"

	"gurimoon/destiny"
)

// Fights that last, in the warm tier.
//
// Outside a player's system the bot-versus-bot passes used to settle a fight in the call that
// started it: up to six hundred ticks of arithmetic, then the dead filed, all at once. A player
// one gate away who jumped in twenty seconds later found a can, never a fight.
//
// In a warm system nobody has loaded (warmscope.go), the predation pass, the lawful engagement
// pass and the gate camps open a warmFight instead: every pilot in it is moved to the scene and
// held there (advance, sim.go), and the fight runs for as long as its arithmetic says such a
// fight lasts. Then one of two things happens:
//
//   - nobody came: the preload lane settles it through the same resolver that would have run at
//     once (ambush, engageResolve), so the outcome, the bills and the killmails are unchanged;
//   - a player's arrival (or the ring) projected the system: the fight is dissolved and the
//     pilots are born where they stand, on one grid, and the embodied combat loop takes it over
//     (piracy_prey.go for a robbery, roe.go for a patrol).
//
// The reverse also holds: a live grid fight between bots whose system stops being projected is
// handed to the warm tier (handOutFight, from deEmbody) instead of vanishing with the balls.

type fightKind uint8

const (
	fightPiracy fightKind = iota + 1 // a pirate group and its victim (ambush)
	fightEngage                      // a lawful patrol and the foes its rules allow (engageResolve)
)

func (k fightKind) String() string {
	if k == fightPiracy {
		return "piracy"
	}
	return "engagement"
}

const (
	// The length of a warm fight: how long the weaker side's tank lasts under the stronger side's
	// guns, within these bounds. A robbery spends the demand on top.
	warmFightMinSec    = 40
	warmFightMaxSec    = 180
	warmFightDemandSec = 20
	// A fight handed out from a live grid has already been going; it gets this long to finish.
	warmHandOutMinSec = 30
	warmHandOutMaxSec = 75
	// Where the rest of the cast is put round the scene: far enough apart that no two hulls
	// overlap, close enough to be one grid and in weapon range.
	warmSceneMinM = 6_000.0
	warmSceneMaxM = 14_000.0
)

// warmFight is one fight in progress.
type warmFight struct {
	id     int64
	kind   fightKind
	sysID  int64
	scene  destiny.Vec3 // where it is being fought
	leader int64        // the pirate or patrol leader
	gangID int64        // its gang, 0 for a loner
	pack   []int64      // a loner's same-corporation wing (engageSide's packIDs)
	target int64        // the victim, or the foe the patrol picked on
	foes   []int64      // engage: the candidates it may still pick between
	cast   []int64      // every pilot held by the fight
	start  int64
	ends   int64
	// handedOut marks a fight that began on a live grid (handOutFight).
	handedOut bool
}

var (
	warmFightMu  sync.Mutex
	warmFights   = map[int64]*warmFight{}
	warmHeldBy   = map[int64]int64{} // charID -> fight id
	warmFightSeq int64

	warmFightsStarted   atomic.Int64
	warmFightsSettled   atomic.Int64
	warmFightsHandedIn  atomic.Int64
	warmFightsHandedOut atomic.Int64
)

func init() {
	// A forgotten pilot leaves its fight; the fight itself settles or dissolves on its clock.
	registerCharForget("warmHeldBy", func(id int64) {
		warmFightMu.Lock()
		delete(warmHeldBy, id)
		warmFightMu.Unlock()
	})
}

// warmFightHolds reports whether this pilot is held by a fight in progress: a warm fight here, or
// a battle of the conflict layer (conflict.go).
func warmFightHolds(charID int64) bool {
	if inBattle(charID) {
		return true
	}
	warmFightMu.Lock()
	defer warmFightMu.Unlock()
	_, held := warmHeldBy[charID]
	return held
}

// anyHeld reports whether any of the pilots is held already.
func anyHeld(ids []int64) bool {
	warmFightMu.Lock()
	defer warmFightMu.Unlock()
	for _, id := range ids {
		if _, held := warmHeldBy[id]; held {
			return true
		}
	}
	return false
}

func fightCount() int {
	warmFightMu.Lock()
	defer warmFightMu.Unlock()
	return len(warmFights)
}

// warmFightAt reports whether a new fight in sysID should be warm rather than settled now: the
// system is in the warm scope and has no balls of its own.
// With the conflict layer on, the resolvers open a battle instead (openBattle), so no warm fight
// is opened.
func (m *Mod) warmFightAt(sysID int64) bool {
	return !ConflictLayer() && systemWarm(sysID) && !m.systemProjected(sysID)
}

// warmFightSec sizes a fight from both sides' arithmetic: the weaker tank's life under the
// stronger guns, clamped. Pure.
func warmFightSec(aDPS, aEHP, bDPS, bEHP float64, robbery bool) int64 {
	life := math.Inf(1)
	if aDPS > 0 && bEHP > 0 {
		life = bEHP / aDPS
	}
	if bDPS > 0 && aEHP > 0 {
		life = math.Min(life, aEHP/bDPS)
	}
	if math.IsInf(life, 1) || math.IsNaN(life) {
		life = warmFightMinSec
	}
	sec := math.Max(warmFightMinSec, math.Min(warmFightMaxSec, life))
	if robbery {
		sec += warmFightDemandSec
	}
	return int64(sec)
}

// sideSums is a side's summed DPS and EHP.
func sideSums(side []*pvpCombatant) (dps, ehp float64) {
	for _, c := range side {
		if c != nil {
			dps += c.DPS
			ehp += c.EHP
		}
	}
	return dps, ehp
}

func combatantCharIDs(side []*pvpCombatant) []int64 {
	out := make([]int64, 0, len(side))
	for _, c := range side {
		if c != nil {
			out = append(out, c.CharID)
		}
	}
	return out
}

// openWarmFight registers a fight, moves its cast to the scene and holds it. anchorID is the
// pilot whose position is the scene (the victim where it was jumped, a camp on its gate). It
// reports false, and changes nothing, when any of the cast is already in a fight or the anchor
// has no position.
func (m *Mod) openWarmFight(ctx context.Context, f *warmFight, anchorID int64) bool {
	if anyHeld(f.cast) {
		return false
	}
	scene, ok := m.shipPositionOf(ctx, anchorID)
	if !ok {
		return false
	}
	f.scene = scene

	warmFightMu.Lock()
	for _, id := range f.cast {
		if _, held := warmHeldBy[id]; held {
			warmFightMu.Unlock()
			return false
		}
	}
	warmFightSeq++
	f.id = warmFightSeq
	warmFights[f.id] = f
	for _, id := range f.cast {
		warmHeldBy[id] = f.id
	}
	warmFightMu.Unlock()
	warmFightsStarted.Add(1)

	// The cast stands on one grid: everyone but the anchor is put in a ring round the scene, so a
	// player arriving finds them there and the births are one bubble (embarkPosition reads the row).
	for _, id := range f.cast {
		forgetMotion(id)
		if id == anchorID {
			continue
		}
		if shipID := m.boardedShipOf(ctx, id); shipID != 0 {
			m.writePosition(ctx, shipID, scene.Add(sceneOffset(shipID)))
		}
	}
	m.logBot(f.leader, logInfo, "combat", "%s under way in %s with %d pilot(s) — %ds unless somebody arrives",
		f.kind, m.nameOfSystem(ctx, f.sysID), len(f.cast), f.ends-f.start)
	return true
}

// sceneOffset is a ship's stable place round a scene: a bearing and range from its ID, so a
// re-read lands it on the same point.
func sceneOffset(shipID int64) destiny.Vec3 {
	r := rand.New(rand.NewSource(shipID))
	ang := r.Float64() * 2 * math.Pi
	elev := (r.Float64() - 0.5) * 0.4
	dist := warmSceneMinM + r.Float64()*(warmSceneMaxM-warmSceneMinM)
	return destiny.Vec3{
		X: dist * math.Cos(ang) * math.Cos(elev),
		Y: dist * math.Sin(elev),
		Z: dist * math.Sin(ang) * math.Cos(elev),
	}
}

// shipPositionOf is where a pilot's boarded ship stands in space, from its row.
func (m *Mod) shipPositionOf(ctx context.Context, charID int64) (destiny.Vec3, bool) {
	var p destiny.Vec3
	err := m.db.QueryRowContext(ctx, `
		SELECT COALESCE(e.x,0), COALESCE(e.y,0), COALESCE(e.z,0)
		FROM character_ c
		JOIN entity ce ON ce.itemID = c.characterID
		JOIN entity e ON e.itemID = ce.locationID
		WHERE c.characterID = ? AND c.stationID = 0`, charID).Scan(&p.X, &p.Y, &p.Z)
	if err != nil || p.IsZero() {
		return destiny.Vec3{}, false
	}
	return p, true
}

// boardedShipOf is the ship a pilot sits in, 0 when docked or podded out of reach.
func (m *Mod) boardedShipOf(ctx context.Context, charID int64) int64 {
	var shipID int64
	if err := m.db.QueryRowContext(ctx, `
		SELECT COALESCE(ce.locationID, 0) FROM character_ c
		JOIN entity ce ON ce.itemID = c.characterID
		WHERE c.characterID = ? AND c.stationID = 0`, charID).Scan(&shipID); err != nil {
		return 0
	}
	return shipID
}

// deferAmbush opens a warm robbery in place of ambush when the system is warm. It reports
// whether it did; the caller then reports the engagement as begun. anchorID is the pilot whose
// spot is the scene: the victim, or a camp leader for a stop on its gate.
func (m *Mod) deferAmbush(ctx context.Context, lb *botRun, pirates []*pvpCombatant, sysID int64, g *Gang,
	victimID, anchorID int64) bool {
	if lb == nil || !m.warmFightAt(sysID) {
		return false
	}
	victim := m.pvpCombatantFor(ctx, victimID, RoleCombat)
	if victim == nil {
		return false
	}
	pDPS, pEHP := sideSums(pirates)
	sec := warmFightSec(pDPS, pEHP, victim.DPS, victim.EHP, true)
	now := clock.Unix()
	f := &warmFight{kind: fightPiracy, sysID: sysID, leader: lb.CharID, target: victimID,
		cast: append(combatantCharIDs(pirates), victimID), start: now, ends: now + sec}
	if g != nil {
		f.gangID = g.GangID
	}
	if !m.openWarmFight(ctx, f, anchorID) {
		return false
	}
	// The pirates are the aggressors from the first second, so the victim's side may answer on a
	// grid that loads mid-fight (engagements.go).
	for _, p := range pirates {
		if p != nil {
			noteEngagement(p.CharID, victimID, victim.CorpID)
		}
	}
	return true
}

// deferEngage opens a warm patrol fight in place of engageResolve. anchorID is the scene's pilot:
// the first candidate, or the patrol's leader for a stop on its gate.
func (m *Mod) deferEngage(ctx context.Context, lb *botRun, sysID int64, g *Gang, ours []*pvpCombatant,
	cands []engageCand, packIDs []int64, anchorID int64) bool {
	if lb == nil || len(cands) == 0 || !m.warmFightAt(sysID) {
		return false
	}
	var foes []int64
	var theirs []*pvpCombatant
	for _, c := range cands {
		foes = append(foes, c.charID)
		if pc := m.pvpCombatantFor(ctx, c.charID, RoleCombat); pc != nil {
			theirs = append(theirs, pc)
		}
	}
	if anchorID == 0 {
		anchorID = foes[0]
	}
	aDPS, aEHP := sideSums(ours)
	bDPS, bEHP := sideSums(theirs)
	now := clock.Unix()
	f := &warmFight{kind: fightEngage, sysID: sysID, leader: lb.CharID, target: foes[0],
		foes: foes, pack: packIDs, start: now, ends: now + warmFightSec(aDPS, aEHP, bDPS, bEHP, false)}
	f.cast = append(combatantCharIDs(ours), foes...)
	if g != nil {
		f.gangID = g.GangID
	}
	return m.openWarmFight(ctx, f, anchorID)
}

// releaseFight drops a fight and frees its cast. It reports whether this call removed it (a
// fight is settled or handed in exactly once).
func releaseFight(id int64) (*warmFight, bool) {
	warmFightMu.Lock()
	defer warmFightMu.Unlock()
	f, ok := warmFights[id]
	if !ok {
		return nil, false
	}
	delete(warmFights, id)
	for _, c := range f.cast {
		if warmHeldBy[c] == id {
			delete(warmHeldBy, c)
		}
	}
	return f, true
}

// settleDueFights is the warm tier's clock, on the preload lane: fights whose system has been
// projected are handed to the grid, fights that ran their length are settled.
func (m *Mod) settleDueFights(ctx context.Context) {
	now := clock.Unix()
	sweepMotion(now)

	warmFightMu.Lock()
	var due, handIn []int64
	for id, f := range warmFights {
		switch {
		case m.systemProjected(f.sysID):
			handIn = append(handIn, id)
		case now >= f.ends:
			due = append(due, id)
		}
	}
	warmFightMu.Unlock()

	for _, id := range handIn {
		f, ok := releaseFight(id)
		if !ok {
			continue
		}
		warmFightsHandedIn.Add(1)
		// The cast is already standing on the scene (openWarmFight wrote their rows), so the births
		// put them on one grid; their postures and the aggression ledger carry the fight on.
		for _, c := range f.cast {
			rosterWakeClear(c)
		}
		m.logBot(f.leader, logInfo, "combat", "%s in %s is in front of a pilot now — the grid takes it over",
			f.kind, m.nameOfSystem(ctx, f.sysID))
	}
	for _, id := range due {
		if ctx.Err() != nil {
			return
		}
		f, ok := releaseFight(id)
		if !ok {
			continue
		}
		m.settleFight(ctx, f)
	}
}

// settleFightsIn settles at once every fight in the named systems (they left the warm scope).
func (m *Mod) settleFightsIn(ctx context.Context, systems map[int64]bool) {
	warmFightMu.Lock()
	var ids []int64
	for id, f := range warmFights {
		if systems[f.sysID] {
			ids = append(ids, id)
		}
	}
	warmFightMu.Unlock()
	for _, id := range ids {
		if f, ok := releaseFight(id); ok {
			m.settleFight(ctx, f)
		}
	}
}

// settleFight runs the fight's own resolver now that it has been fought for its length. The
// sides are rebuilt from the world as it stands: a pilot that docked, died or left in the
// meantime is simply not there.
func (m *Mod) settleFight(ctx context.Context, f *warmFight) {
	warmFightsSettled.Add(1)
	for _, c := range f.cast {
		rosterWakeClear(c)
	}
	var g *Gang
	if f.gangID != 0 {
		g, _ = getGang(ctx, m.db, f.gangID)
	}
	switch f.kind {
	case fightPiracy:
		lb, pirates := m.pirateSide(ctx, f.leader, f.sysID, g)
		if lb == nil || len(pirates) == 0 {
			return
		}
		vb, err := m.loadRun(ctx, f.target)
		if err != nil || vb == nil || vb.SystemID != f.sysID || vb.StationID != 0 || vb.ShipID == 0 {
			return
		}
		m.ambush(ctx, lb, pirates, f.sysID, g, f.target)
	case fightEngage:
		lb, doc, ours, ok := m.engageSide(ctx, f.leader, f.sysID, g, f.pack)
		if !ok {
			return
		}
		want := map[int64]bool{}
		for _, id := range f.foes {
			want[id] = true
		}
		var cands []engageCand
		for _, c := range m.pickEngageTargets(ctx, lb, doc, f.sysID, ours, g) {
			if want[c.charID] {
				cands = append(cands, c)
			}
		}
		if len(cands) > 0 {
			m.engageResolve(ctx, lb, f.sysID, g, ours, cands)
		}
	}
}

// handOutFight keeps a grid fight between bots alive when its system stops being projected: the
// projection is being torn down while it robs or shoots another bot, in a system still warm.
// Called from deEmbody before the combat loop is stopped. A fight with a capsuleer is not
// handed out: the player is the one who left.
func (m *Mod) handOutFight(eb *embodiedBot) {
	if eb == nil || !Master() || !BotPvP() || !systemWarm(eb.systemID) || m.systemProjected(eb.systemID) {
		return
	}
	eb.mu.Lock()
	departing := eb.departing
	fighting := eb.fighting
	target := eb.combatTarget
	var robbing int64
	if eb.ransom != nil && !eb.ransom.settled && !eb.ransom.released {
		robbing = eb.ransom.victimCharID
	}
	prey, engage := eb.prey, eb.engage
	gangID, sysID := eb.gangID, eb.systemID
	eb.mu.Unlock()
	if departing || (!prey && !engage) {
		return
	}
	foe := robbing
	if foe == 0 && fighting && target != 0 {
		// The registry first; a reconcile tearing the whole grid down has already taken every doomed
		// pilot out of it, so the ball still standing in space answers next. A capsuleer's ball
		// (Conn set) is never a warm fight's.
		if other := lookupProjectionByShip(target); other != nil {
			foe = other.charID
		} else if eb.ss != nil {
			if e := eb.ss.GetEntity(target); e != nil && e.Conn == nil && e.IsPlayer {
				foe = e.Slim.CharID
			}
		}
	}
	if foe == 0 || foe == eb.charID {
		return
	}
	// This pilot leads the handed-out fight: the resolvers gather its gangmates standing in the
	// system round it (pirateSide, engageSide), wherever the gang's commander is.
	leader := eb.charID
	kind := fightEngage
	if prey {
		kind = fightPiracy
	}
	now := clock.Unix()
	sec := int64(warmHandOutMinSec + rand.Intn(warmHandOutMaxSec-warmHandOutMinSec+1))
	f := &warmFight{kind: kind, sysID: sysID, leader: leader, gangID: gangID, target: foe,
		foes: []int64{foe}, cast: []int64{eb.charID, foe}, start: now, ends: now + sec, handedOut: true}
	// Off the teardown's path: the scene read and the cast's rows are database work, and the
	// opponent's own teardown is happening beside this one (openWarmFight refuses a second fight).
	goSafe("warm hand-out", func() {
		ctx, cancel := context.WithTimeout(context.Background(), simBotBudget)
		defer cancel()
		// Only bots are held: a robbery's mark may be a capsuleer, who leaves on their own.
		if !m.isRolebot(ctx, foe) {
			return
		}
		if m.openWarmFight(ctx, f, eb.charID) {
			warmFightsHandedOut.Add(1)
		}
	})
}
