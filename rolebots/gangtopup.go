package rolebots

import (
	"context"
	"sync"
)

// Late joiners. Every working mining op, a chair's or a bot CEO's, asks its corporation's Security
// division for the escorts it still lacks (miningescort.go). A mining fleet the chair raised
// (corporders_igb.go) sets out with whoever its muster gathered, which is often fewer than the pilots
// the order allowed; while it works it also offers its empty mining seats to members who have come
// free, from the commander's own corporation as formation does (gangRecruit). Each one that answers
// is an ordinary member, and its seat's plan takes it to the op's site (gangPlan).

const (
	// opTopUpEverySec is how often one op looks for late joiners.
	opTopUpEverySec = 5 * 60
	// opTopUpMinLeftSec is how long an op must still run for a late joiner to be worth the trip.
	opTopUpMinLeftSec = 20 * 60
)

var (
	opTopUpMu sync.Mutex
	opTopUpAt = map[int64]int64{} // gangID -> last look
)

// opTopUpLive reports whether a mining op may take on late joiners at all: working, and with time
// enough left for the trip. Pure.
func opTopUpLive(g *Gang, now int64) bool {
	if g == nil || !g.Enabled || !fleetAttributesOre(g.Activity) || g.State.OpPhase != gangOpLive {
		return false
	}
	return g.ExpiresAt <= 0 || g.ExpiresAt-now >= opTopUpMinLeftSec
}

// opTopUpWant is how many mining pilots a live op may still take on: a chair's fleet short of the
// size its order allowed. Escorts are not counted against it. Pure.
func opTopUpWant(g *Gang, workers int, now int64) int {
	if !opTopUpLive(g, now) || g.State.OrderID == 0 || g.State.OrderSize <= 0 {
		return 0
	}
	return max(0, g.State.OrderSize-workers)
}

// opTopUpDue reports whether an op may look for late joiners now, and marks it looked.
func opTopUpDue(gangID, now int64) bool {
	opTopUpMu.Lock()
	defer opTopUpMu.Unlock()
	if now-opTopUpAt[gangID] < opTopUpEverySec {
		return false
	}
	opTopUpAt[gangID] = now
	return true
}

// topUpMiningOps seats late joiners on the working mining ops: mining pilots on a chair's fleet that
// set out short, and Security escorts on any op that lacks them.
func (m *Mod) topUpMiningOps(ctx context.Context) {
	rows, err := m.db.QueryContext(ctx, `SELECT gangID FROM rolebot_gangs WHERE enabled = 1 AND activity IN (?, ?)`,
		ActMining, ActIndMining)
	if err != nil {
		rlogf("rolebots: op top-up: %v", err)
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	now := clock.Unix()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		g, err := getGang(ctx, m.db, id)
		if err != nil || g == nil || g.LeaderCharID == 0 || !opTopUpLive(g, now) {
			continue
		}
		workers, guns, err := m.gangRoleCounts(ctx, id)
		if err != nil {
			continue
		}
		want := opTopUpWant(g, workers, now)
		escorts := miningEscortWant(workers, guns)
		if (want <= 0 && escorts <= 0) || !opTopUpDue(id, now) {
			continue
		}
		lb, err := m.loadRun(ctx, g.LeaderCharID)
		if err != nil {
			continue
		}
		var recruits []gangRecruitPick
		if want > 0 {
			if recruits, err = m.gangRecruit(ctx, lb, g.Activity, want, false, nil); err != nil {
				rlogf("rolebots: op top-up gang=%d: %v", id, err)
			}
		}
		if escorts > 0 {
			guards, err := m.gangRecruitSecurityEscorts(ctx, lb, escorts, recruits)
			if err != nil {
				rlogf("rolebots: op escorts gang=%d: %v", id, err)
			}
			recruits = append(recruits, guards...)
		}
		var joined []string
		for _, r := range recruits {
			if err := addGangMemberWithSpec(ctx, m.db, id, r.charID, r.role, r.fromCorpID, r.spec); err != nil {
				continue // another fleet took them between the scan and now
			}
			joined = append(joined, r.name)
		}
		if len(joined) > 0 {
			m.logBot(g.LeaderCharID, logInfo, "gang", "%s joined %q mid-op", joinAnd(joined), g.Name)
		}
	}
}
