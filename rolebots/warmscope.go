package rolebots

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	evedb "gurimoon/db"
)

// The warm tier's scope: the band between the embodied grids and the abstract map.
//
// A player's own system and its one-jump ring carry real balls (embody.go, preload.go). Loading
// more than that costs a system build, three core goroutines, a belt of NPCs in the global NPC
// loop and a guard loop per projection, so the ring is where the balls stop. Beyond it the
// abstract tier used to be all there was: a traveller sat on its arrival gate for the whole leg
// and a fight was settled the moment it began, so a player arriving found a parked ship or a
// can and nothing in between.
//
// The warm tier keeps, in memory and with no balls, what a player arriving would need to see
// the scene as it is: where each traveller is on its warp line (warmmotion.go) and which fights
// are still being fought (warmfight.go). It covers every system in a player's constellation and
// in the constellations of the ring systems, so the step into the next constellation is warm too.
// Outside it nothing changes: the abstract tier stays cheap where nobody can arrive soon.
//
// The scope is recomputed on the preload lane (every 5 s) from the in-memory gate graph and
// constellation index (router.go): no query.

// settingWarmTier is the switch. Default ON: the tier costs a map entry per traveller and per
// fight in a handful of constellations.
const settingWarmTier = "rolebots.warmTier"

var (
	warmOn atomic.Bool

	warmMu sync.Mutex
	// warmScope is the set of warm systems; warmCons the constellations they make up. Replaced
	// whole by recomputeWarmScope, never written in place.
	warmScope = map[int64]bool{}
	warmCons  = map[int64]bool{}
)

func init() { warmOn.Store(true) }

// WarmTier reports whether the warm tier is switched on.
func WarmTier() bool { return warmOn.Load() }

func setWarmTier(on bool) { warmOn.Store(on) }

// loadWarmSetting reads the switch at boot; only an explicit "0" turns it off.
func (m *Mod) loadWarmSetting(ctx context.Context) {
	v, ok, err := evedb.GetServerSetting(ctx, m.db, settingWarmTier)
	if err != nil {
		rlogf("rolebots: read warm tier: %v (leaving it on)", err)
		return
	}
	if ok && strings.TrimSpace(v) == "0" {
		setWarmTier(false)
	}
}

// systemWarm reports whether sysID is in the warm scope. A projected system is warm too (it is a
// player's own or a ring system); callers that want "warm but not on a grid" test systemProjected
// as well.
func systemWarm(sysID int64) bool {
	if !WarmTier() || sysID == 0 {
		return false
	}
	warmMu.Lock()
	defer warmMu.Unlock()
	return warmScope[sysID]
}

// warmScopeFor is the scope arithmetic on its own: the constellations of every occupied system
// and of every system one jump from one. Split out so it is tested without a loaded universe.
func warmScopeFor(here map[int64]bool, adj map[int64][]int64, conOf func(int64) int64,
	members func(int64) []int64) (systems, cons map[int64]bool) {
	systems, cons = map[int64]bool{}, map[int64]bool{}
	add := func(sys int64) {
		c := conOf(sys)
		if c == 0 || cons[c] {
			return
		}
		cons[c] = true
		for _, s := range members(c) {
			systems[s] = true
		}
	}
	for sys := range here {
		add(sys)
		for _, next := range adj[sys] {
			add(next)
		}
	}
	return systems, cons
}

// recomputeWarmScope rebuilds the scope from where the players are, then lets the warm tier
// release whatever it holds in systems that left it.
func (m *Mod) recomputeWarmScope(ctx context.Context) {
	var systems, cons map[int64]bool
	if WarmTier() {
		if here := m.playerSystems(); len(here) > 0 {
			if u, err := m.universe(ctx); err == nil && u != nil {
				systems, cons = warmScopeFor(here, u.adj,
					func(s int64) int64 { return u.meta[s].ConstellationID },
					u.constellationSystems)
			}
		}
	}
	if systems == nil {
		systems, cons = map[int64]bool{}, map[int64]bool{}
	}
	warmMu.Lock()
	var left []int64
	for sys := range warmScope {
		if !systems[sys] {
			left = append(left, sys)
		}
	}
	warmScope, warmCons = systems, cons
	warmMu.Unlock()

	// What the tier holds in a system nobody can reach soon goes back to the abstract tier: a leg
	// is forgotten (the row already parks the ship) and a fight is settled now.
	if len(left) > 0 {
		gone := make(map[int64]bool, len(left))
		for _, s := range left {
			gone[s] = true
		}
		dropMotionIn(gone)
		m.settleFightsIn(ctx, gone)
	}
}

// WarmStatus is what the panel reports about the warm tier.
type WarmStatus struct {
	On             bool
	Systems        int
	Constellations int
	Legs           int   // travellers with a warp line on record
	Fights         int   // engagements being fought right now
	Started        int64 // engagements opened since boot
	Settled        int64 // ... settled by the abstract resolvers
	HandedIn       int64 // ... taken over by real balls when a player arrived
	HandedOut      int64 // live fights handed back to the warm tier when the last player left
	Rebased        int64 // births placed on their warp line instead of parked on a gate
}

func warmStatus() WarmStatus {
	warmMu.Lock()
	st := WarmStatus{On: WarmTier(), Systems: len(warmScope), Constellations: len(warmCons)}
	warmMu.Unlock()
	st.Legs = motionCount()
	st.Fights = fightCount()
	st.Started = warmFightsStarted.Load()
	st.Settled = warmFightsSettled.Load()
	st.HandedIn = warmFightsHandedIn.Load()
	st.HandedOut = warmFightsHandedOut.Load()
	st.Rebased = warmBirthsRebased.Load()
	return st
}
