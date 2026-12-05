package rolebots

import (
	"context"
	"runtime"
	"sort"
	"sync/atomic"
	"time"
)

// What the embodied tier costs, for the panel. The ring (preload.go) and any wider scope are
// decided on these numbers, not on a guess: every loaded system runs its own tick, shield-regen
// and respawn goroutines and hands its belt rats to the global NPC loop, and every projection
// runs a guard loop that scans its grid once a second. Nothing here is on a hot path: the
// counters are stamped once per reconcile and the breakdown is built when the panel is drawn.

var (
	// The last roster-wide reconcile (reconcileEmbodiment): how long it took, how many queries
	// desiredProjections spent, and how many births it asked for before the per-pass cap.
	reconcileLastNanos   atomic.Int64
	reconcileLastQueries atomic.Int64
	reconcileLastBirths  atomic.Int64
	// The slowest reconcile since boot, so a spike between two panel loads is not lost.
	reconcileWorstNanos atomic.Int64
)

// noteReconcile stamps one roster-wide reconcile's cost.
func noteReconcile(took time.Duration, queries, births int) {
	reconcileLastNanos.Store(int64(took))
	reconcileLastQueries.Store(int64(queries))
	reconcileLastBirths.Store(int64(births))
	for {
		cur := reconcileWorstNanos.Load()
		if int64(took) <= cur || reconcileWorstNanos.CompareAndSwap(cur, int64(took)) {
			return
		}
	}
}

// Why a loaded system carries projections (systemProjected).
const (
	projWhyPlayer = "player"
	projWhyDocked = "docked"
	projWhyRing   = "ring"
	projWhyOther  = "other"
)

// ProjSysStat is one loaded system in the panel's breakdown.
type ProjSysStat struct {
	SystemID int64
	Name     string
	Why      string
	Live     int
}

// ProjStats is the embodied tier's cost picture.
type ProjStats struct {
	Goroutines int
	Loaded     int // solar systems the core holds loaded
	PlayerSys  int // ... with a real player in space
	DockedSys  int // ... held for a docked player (preloaddocked.go)
	RingSys    int // ... pinned by the ring and nobody in them
	OtherSys   int // ... loaded for no reason this module knows (cooling, a core load)

	Live     int // projections with a ball in space
	RingLive int // ... of which in a system no real player is standing in

	ReconcileMs      float64
	ReconcileWorstMs float64
	ReconcileQueries int
	Births           int // births the last reconcile wanted, before the per-pass cap

	Warm WarmStatus

	// The busiest loaded systems by live projections, at most projStatsTop.
	Busiest []ProjSysStat
}

const projStatsTop = 8

// projStats builds the breakdown. It walks the loaded systems once and the registry once.
func (m *Mod) projStats(ctx context.Context) ProjStats {
	st := ProjStats{
		Goroutines:       runtime.NumGoroutine(),
		ReconcileMs:      float64(reconcileLastNanos.Load()) / 1e6,
		ReconcileWorstMs: float64(reconcileWorstNanos.Load()) / 1e6,
		ReconcileQueries: int(reconcileLastQueries.Load()),
		Births:           int(reconcileLastBirths.Load()),
		Warm:             warmStatus(),
	}

	perSys := map[int64]int{}
	embodyMu.Lock()
	st.Live = len(embodyLive)
	for _, eb := range embodyLive {
		perSys[eb.systemID]++
	}
	embodyMu.Unlock()

	if m.systems == nil {
		return st
	}
	var rows []ProjSysStat
	for _, ss := range m.systems.All() {
		if ss == nil {
			continue
		}
		st.Loaded++
		why := m.projectedWhy(ss.ID, systemHasRealPlayer(ss))
		switch why {
		case projWhyPlayer:
			st.PlayerSys++
		case projWhyDocked:
			st.DockedSys++
		case projWhyRing:
			st.RingSys++
		default:
			st.OtherSys++
		}
		if why != projWhyPlayer {
			st.RingLive += perSys[ss.ID]
		}
		if n := perSys[ss.ID]; n > 0 {
			rows = append(rows, ProjSysStat{SystemID: ss.ID, Why: why, Live: n})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Live != rows[j].Live {
			return rows[i].Live > rows[j].Live
		}
		return rows[i].SystemID < rows[j].SystemID
	})
	if len(rows) > projStatsTop {
		rows = rows[:projStatsTop]
	}
	for i := range rows {
		rows[i].Name = m.nameOfSystem(ctx, rows[i].SystemID)
	}
	st.Busiest = rows
	return st
}

// projectedWhy names the reason systemProjected answers yes for a loaded system, in the same
// order it asks. hasPlayer is systemHasRealPlayer, passed in because the caller has it.
func (m *Mod) projectedWhy(sysID int64, hasPlayer bool) string {
	if hasPlayer {
		return projWhyPlayer
	}
	if PreloadDocked() && m.systemHasDockedPlayer(sysID) {
		return projWhyDocked
	}
	preloadMu.Lock()
	_, pinned := preloadPinned[sysID]
	preloadMu.Unlock()
	if pinned {
		return projWhyRing
	}
	return projWhyOther
}
