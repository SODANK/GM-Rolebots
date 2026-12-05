package rolebots

import (
	"context"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
)

// The conflict layer's clock: opening battles, stepping them, closing them (conflict.go).
//
// A fight that ambush or engageResolve would have settled in one call becomes a battle when it is
// big (more than battleInstantMax pilots) or a player is near (warmscope.go): those are the fights
// worth following and worth finding in progress. A small fight far from anyone keeps the one-shot
// resolver, which is cheaper and gives the same result.
//
// Every conflictTickSec the lane steps each open battle by the time since its last step, files
// the dead through killBotShip as they fall (so the killboard fills while the battle runs), lets
// the escaped go, and closes a battle with one side gone or past battleMaxSec. The aftermath that
// the one-shot resolvers run after their fight (the aggression bill, CONCORD, bounties, drone
// losses) runs at the close. A battle in a system a player has loaded is handed to the grid.
//
// The lane works to a time budget, not a fixed count: battles stepped longest ago go first, and
// what does not fit this tick goes first on the next.

const (
	settingConflictLayer = "rolebots.conflictLayer"
	settingBattleInstant = "rolebots.battleInstantMax"

	conflictTickSec = 10
	// conflictTickBudget is the wall time one pass may spend stepping battles.
	conflictTickBudget = 250 * time.Millisecond
	// battleInstantMaxDefault: a fight of this many pilots or fewer, far from any player, is
	// settled at once.
	battleInstantMaxDefault = 6
	// battleMaxSec bounds a battle: past it both sides disengage where they stand.
	battleMaxSec = 30 * 60
	// battleMaxStepSec caps one step after a stall (a restart, a slow pass): a battle does not
	// fight an hour in one step.
	battleMaxStepSec = 60
)

var (
	conflictOn       atomic.Bool
	battleInstantMax atomic.Int64
	conflictBusy     atomic.Bool
	conflictLoaded   atomic.Bool

	battlesOpened atomic.Int64
	battlesClosed atomic.Int64
	battleKills   atomic.Int64
	battleEscapes atomic.Int64
	battleToGrid  atomic.Int64
	// conflictLastPass is the wall time of the last pass, for the profile summary.
	conflictLastPass atomic.Int64
)

func init() {
	conflictOn.Store(true)
	battleInstantMax.Store(battleInstantMaxDefault)
}

// ConflictLayer reports whether fights may become battles.
func ConflictLayer() bool { return conflictOn.Load() }

// loadConflictSettings reads the switch (only "0" turns it off) and the instant threshold.
func (m *Mod) loadConflictSettings(ctx context.Context) {
	if v, ok, err := evedb.GetServerSetting(ctx, m.db, settingConflictLayer); err == nil && ok &&
		strings.TrimSpace(v) == "0" {
		conflictOn.Store(false)
	}
	if v, ok, err := evedb.GetServerSetting(ctx, m.db, settingBattleInstant); err == nil && ok {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
			battleInstantMax.Store(n)
		}
	}
}

// startConflictLane registers the battle clock.
func (m *Mod) startConflictLane() {
	m.registerPeriodic("rolebots-conflict", conflictTickSec, func(uint64) bool {
		if !Master() {
			return true
		}
		if !conflictBusy.CompareAndSwap(false, true) {
			return true
		}
		goSafe("conflict lane", func() {
			defer conflictBusy.Store(false)
			defer loopSpan("rolebots-conflict")()
			m.conflictPass()
		})
		return true
	})
}

func (m *Mod) conflictPass() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	defer func() { conflictLastPass.Store(int64(time.Since(start))) }()

	if conflictLoaded.CompareAndSwap(false, true) {
		m.reloadBattles(ctx)
	}
	all := openBattles()
	// Longest-waiting first, so a pass that runs out of budget starves nobody twice.
	sort.Slice(all, func(i, j int) bool { return all[i].lastTickAt < all[j].lastTickAt })
	now := clock.Unix()
	for _, b := range all {
		if ctx.Err() != nil || time.Since(start) > conflictTickBudget {
			return
		}
		m.tickBattle(ctx, b, now)
	}
}

// shouldBattle reports whether a fight of n pilots in sysID becomes a battle.
func (m *Mod) shouldBattle(sysID int64, n int) bool {
	if !ConflictLayer() || !Master() || m.systemProjected(sysID) {
		return false
	}
	return int64(n) > battleInstantMax.Load() || systemWarm(sysID)
}

// openBattle turns a fight a resolver was about to settle into a battle. a is the side that
// picked the fight, b the other; bFleeing is b trying to leave from the start (it would not fight).
// targetID is b's lead pilot, whose position is the scene. It reports false, changing nothing,
// when the fight should be settled at once or any of the cast is already in a battle.
func (m *Mod) openBattle(ctx context.Context, kind string, lb *botRun, g *Gang, a, bSide []*pvpCombatant,
	aBreak, bBreak float64, bFleeing bool, targetID, sysID int64) bool {
	if lb == nil || len(a) == 0 || len(bSide) == 0 || !m.shouldBattle(sysID, len(a)+len(bSide)) {
		return false
	}
	for _, side := range [][]*pvpCombatant{a, bSide} {
		for _, c := range side {
			if c != nil && inBattle(c.CharID) {
				return false
			}
		}
	}
	scene, ok := m.shipPositionOf(ctx, targetID)
	if !ok {
		return false
	}
	now := clock.Unix()
	bt := newBattle(kind, sysID, scene, now)
	bt.leader = [2]int64{lb.CharID, targetID}
	if g != nil {
		bt.gang[0] = g.GangID
	}
	bt.endsBy = now + battleMaxSec
	bt.sides[0] = newBattleSide(nil, aBreak, false)
	bt.sides[1] = newBattleSide(nil, bBreak, false)
	bt.sides[1].fleeing = bFleeing
	if err := m.insertBattle(ctx, bt); err != nil {
		rlogf("rolebots: conflict: %v", err)
		return false
	}
	bt.mu.Lock()
	defer bt.mu.Unlock()
	joined := 0
	for i, side := range [][]*pvpCombatant{a, bSide} {
		for _, c := range side {
			if bt.addPilot(i, c, now) {
				joined++
			}
		}
	}
	if len(bt.sides[0].pilots) == 0 || len(bt.sides[1].pilots) == 0 {
		_ = m.closeBattle(ctx, bt, "void", now)
		return false
	}
	battlesOpened.Add(1)
	// The cast stands on one grid round the scene, so a player arriving finds them there and their
	// births are one bubble (embarkPosition reads the row).
	for _, side := range bt.sides {
		for _, c := range side.pilots {
			forgetMotion(c.CharID)
			if c.CharID != targetID && c.ShipID != 0 {
				m.writePosition(ctx, c.ShipID, scene.Add(sceneOffset(c.ShipID)))
			}
		}
	}
	if kind == battlePiracy {
		for _, p := range a {
			if p != nil {
				noteEngagement(p.CharID, targetID, bSide[0].CorpID)
			}
		}
	}
	if err := m.saveBattle(ctx, bt); err != nil {
		rlogf("rolebots: conflict: %v", err)
	}
	m.logBot(lb.CharID, logInfo, "conflict", "battle %d opened in %s: %d against %d",
		bt.id, m.nameOfSystem(ctx, sysID), len(bt.sides[0].pilots), len(bt.sides[1].pilots))
	return true
}

// tickBattle steps one battle to now.
func (m *Mod) tickBattle(ctx context.Context, bt *battle, now int64) {
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.closed {
		return
	}
	// A player has the system loaded: the grid takes the fight over. The cast already stands on
	// the scene, so the births put them on one grid with the EHP the record carries.
	if m.systemProjected(bt.sysID) {
		battleToGrid.Add(1)
		for _, side := range bt.sides {
			for _, c := range side.alive() {
				rosterWakeClear(c.CharID)
			}
		}
		// No aftermath: the fight goes on, and the grid's own crimewatch and CONCORD answer it.
		_ = m.closeBattle(ctx, bt, "grid", now)
		battlesClosed.Add(1)
		return
	}
	dt := now - bt.lastTickAt
	if dt <= 0 {
		return
	}
	if dt > battleMaxStepSec {
		dt = battleMaxStepSec
	}
	res := stepBattle(bt.sides, int(dt), rand.New(rand.NewSource(now^bt.id)))
	bt.lastTickAt = now

	for side := range bt.sides {
		killers := byDealt(bt.sides[1-side].pilots)
		for _, dead := range res.Dead[side] {
			bt.dirty[dead.CharID] = true
			bt.note("kill", dead.CharID, topID(killers), dead.MaxEHP, now)
			battleKills.Add(1)
			crime := bt.kind == battlePiracy && side == 1
			m.killBotShip(ctx, dead, killers, crime)
			if bt.kind == battlePiracy && side == 1 {
				m.piracyRecordVictim(ctx, bt.leader[0], dead.CharID, true)
				_ = bumpPiracyTally(ctx, m.db, bt.leader[0], true)
			}
			m.dropFromIndex(bt, dead.CharID)
		}
		for _, gone := range res.Escaped[side] {
			bt.dirty[gone.CharID] = true
			bt.note("escape", gone.CharID, 0, gone.EHP, now)
			battleEscapes.Add(1)
			m.logBot(gone.CharID, logInfo, "combat", "broke off and warped clear of the battle in %s",
				m.nameOfSystem(ctx, bt.sysID))
			m.dropFromIndex(bt, gone.CharID)
		}
	}
	// Hulls that took damage are written with the tick, so a restart resumes them where they are.
	for _, side := range bt.sides {
		for _, c := range side.alive() {
			if c.Taken > 0 {
				bt.dirty[c.CharID] = true
			}
		}
	}

	if battleOver(bt.sides) || now >= bt.endsBy {
		m.battleAftermath(ctx, bt, now)
		outcome := "stalemate"
		switch {
		case len(bt.sides[1].alive()) == 0 && len(bt.sides[0].alive()) > 0:
			outcome = "a"
		case len(bt.sides[0].alive()) == 0 && len(bt.sides[1].alive()) > 0:
			outcome = "b"
		}
		if err := m.closeBattle(ctx, bt, outcome, now); err != nil {
			rlogf("rolebots: conflict: %v", err)
		}
		battlesClosed.Add(1)
		return
	}
	if err := m.saveBattle(ctx, bt); err != nil {
		rlogf("rolebots: conflict: %v", err)
	}
}

// dropFromIndex frees a pilot that is out of the fight (dead or escaped) for the sim.
func (m *Mod) dropFromIndex(bt *battle, charID int64) {
	battleMu.Lock()
	if battlePilot[charID] == bt.id {
		delete(battlePilot, charID)
	}
	battleMu.Unlock()
	rosterWakeClear(charID)
}

// battleAftermath runs what the one-shot resolvers run after their fight, over the whole battle.
// Caller holds bt.mu.
func (m *Mod) battleAftermath(ctx context.Context, bt *battle, now int64) {
	a, b := bt.sides[0].pilots, bt.sides[1].pilots
	aEscaped := len(bt.sides[0].escaped) > 0
	bEscaped := len(bt.sides[1].escaped) > 0
	offenders := m.chargeAbstractAggression(ctx, a, b, bt.sysID)
	m.abstractConcord(ctx, offenders, bt.sysID, float64(now-bt.startedAt), aEscaped)
	m.pvpDroneAttrition(ctx, a, aEscaped)
	m.pvpDroneAttrition(ctx, b, bEscaped)

	var deadA, deadB []*pvpCombatant
	for _, c := range a {
		if c != nil && c.EHP <= 0 {
			deadA = append(deadA, c)
		}
	}
	for _, c := range b {
		if c != nil && c.EHP <= 0 {
			deadB = append(deadB, c)
		}
	}
	target := bt.leader[1]
	switch bt.kind {
	case battlePiracy:
		targetDied := false
		for _, c := range deadB {
			if c.CharID == target {
				targetDied = true
			}
		}
		if targetDied {
			m.fileVictimBounty(ctx, target, a)
			if canID, canSys := takeLastWreck(target); canID != 0 {
				m.pointPirateAtWreck(bt.leader[0], canID, canSys)
			}
		} else if bt.sides[1].escaped[target] {
			m.logBot(target, logInfo, "piracy", "slipped a pirate ambush in %s", m.nameOfSystem(ctx, bt.sysID))
		}
	case battleEngage:
		m.fileCrimeBounties(ctx, deadB, a, offenders)
	}
	m.logBot(bt.leader[0], logInfo, "combat",
		"engagement result: battle %d, %s for %ds; lost %d of %d, killed %d of %d, %d escaped",
		bt.id, bt.kind, now-bt.startedAt, len(deadA), len(a), len(deadB), len(b),
		len(bt.sides[0].escaped)+len(bt.sides[1].escaped))
}

// reloadBattles rebuilds the battles a restart interrupted. A pilot that cannot be rebuilt
// (docked, podded, gone) has left; a battle with an empty side is closed.
func (m *Mod) reloadBattles(ctx context.Context) {
	stored, err := m.loadOpenBattles(ctx)
	if err != nil {
		rlogf("rolebots: conflict: reload: %v", err)
		return
	}
	now := clock.Unix()
	for _, sb := range stored {
		bt := sb.b
		battleMu.Lock()
		battles[bt.id] = bt
		battleMu.Unlock()
		bt.mu.Lock()
		for _, p := range sb.pilots {
			c := m.pvpCombatantFor(ctx, p.charID, RoleCombat)
			if c == nil || c.SystemID != bt.sysID {
				continue
			}
			if p.ehp > 0 && p.ehp < c.MaxEHP {
				c.EHP = p.ehp
			}
			c.Dealt = p.dealt
			if bt.addPilot(p.side, c, p.joinedAt) {
				bt.ledger = bt.ledger[:len(bt.ledger)-1] // a reload is not a join
			}
		}
		if len(bt.sides[0].alive()) == 0 || len(bt.sides[1].alive()) == 0 {
			_ = m.closeBattle(ctx, bt, "void", now)
		}
		bt.mu.Unlock()
	}
	if n, p := battleCount(); n > 0 {
		rlogf("rolebots: conflict: resumed %d battle(s), %d pilot(s)", n, p)
	}
}

// byDealt is a side ordered by damage dealt, top first: killBotShip reads killers[0] as the
// final blow and pod decider.
func byDealt(side []*pvpCombatant) []*pvpCombatant {
	out := make([]*pvpCombatant, 0, len(side))
	for _, c := range side {
		if c != nil {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dealt > out[j].Dealt })
	return out
}

func topID(side []*pvpCombatant) int64 {
	if len(side) == 0 {
		return 0
	}
	return side[0].CharID
}

// ConflictStatus is what the profile summary reports about the layer.
type ConflictStatus struct {
	On                                       bool
	Battles, Pilots                          int
	Opened, Closed, Kills, Escapes, ToGrid   int64
	LastPassMs                               float64
}

func conflictStatus() ConflictStatus {
	n, p := battleCount()
	return ConflictStatus{
		On: ConflictLayer(), Battles: n, Pilots: p,
		Opened: battlesOpened.Load(), Closed: battlesClosed.Load(), Kills: battleKills.Load(),
		Escapes: battleEscapes.Load(), ToGrid: battleToGrid.Load(),
		LastPassMs: float64(conflictLastPass.Load()) / 1e6,
	}
}
