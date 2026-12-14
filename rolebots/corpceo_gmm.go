//go:build gmmordu

package rolebots

// Freelance Job: managed corporations post kill contracts (Destroy Capsuleers) against the
// corporations and alliances they are hostile to (at war, or at gmm.hostileStanding or worse),
// paid up front from the corp wallet through the same evedb.GMMPostFundedJob a human Director
// uses at the station desk. Targets that killed the corp's members in the last week go first.
//
// Every gmmCorpPostTicks, per managed corp whose CEO may make war (powerWar) and spend
// (powerTreasury): at most gmmCorpPostOpen contracts of its own open, one per target, one new
// contract per pass. The pool is at most rolebots.gmm.postWalletPct (2) % of the wallet; the
// reward per kill is sized so one pilot's personal quota pays about gmm.pilotEarnTarget.

import (
	"context"
	"math"
	"sort"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
)

const (
	gmmCorpPostTicks   = 1800 // 30 min
	gmmCorpPostOpen    = 2
	gmmCorpPostCap     = 5 // kills one pilot may be paid for
	gmmCorpPostDays    = 7
	gmmCorpPostWallet  = "rolebots.gmm.postWalletPct"
	gmmCorpPostMinPool = 1e6 // the board's own floor (db gmmCorpMinPool)
)

var gmmCorpPostBusy atomic.Bool

func (m *Mod) startGMMCorpPosting() {
	m.registerPeriodic("rolebot-gmm-corp-post", gmmCorpPostTicks, func(uint64) bool {
		if !Master() || !gmmCorpPostBusy.CompareAndSwap(false, true) {
			return true
		}
		goSafe("gmm corp posting", func() {
			defer gmmCorpPostBusy.Store(false)
			defer loopSpan("rolebot-gmm-corp-post")()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			m.gmmCorpPostPass(ctx)
		})
		return true
	})
}

// gmmCorpContractSize is the reward per kill, the total quota and the pool for a contract out of
// a wallet: the personal quota pays about earnTarget, the pool is at most pct % of the wallet.
// ok is false when the pool would not reach the board's floor or cover one personal quota.
func gmmCorpContractSize(wallet, pct, earnTarget float64) (reward float64, quota int64, ok bool) {
	if wallet <= 0 || pct <= 0 || earnTarget <= 0 {
		return 0, 0, false
	}
	reward = math.Round(earnTarget/gmmCorpPostCap*100) / 100
	if reward < 0.01 {
		return 0, 0, false
	}
	budget := wallet * pct / 100
	quota = int64(budget / reward)
	if quota < gmmCorpPostCap || float64(quota)*reward < gmmCorpPostMinPool {
		return 0, 0, false
	}
	return reward, quota, true
}

func (m *Mod) gmmCorpPostPass(ctx context.Context) {
	rules := evedb.LoadGMMRules(ctx, m.db)
	if !rules.Enabled {
		return
	}
	ceos, err := listCEOs(ctx, m.db)
	if err != nil {
		rlogf("rolebots: gmm corp posting: %v", err)
		return
	}
	pct := escrowSettingFloat(ctx, m.db, gmmCorpPostWallet, 2)
	for _, c := range ceos {
		if ctx.Err() != nil {
			return
		}
		if !c.powerOn(powerWar) || !c.powerOn(powerTreasury) {
			continue
		}
		if err := m.gmmCorpPostOne(ctx, rules, c.CorpID, pct); err != nil {
			rlogf("rolebots: gmm corp posting corp %d: %v", c.CorpID, err)
		}
	}
}

// gmmCorpPostOne posts at most one new kill contract for corpID.
func (m *Mod) gmmCorpPostOne(ctx context.Context, rules evedb.GMMRules, corpID int64, pct float64) error {
	if evedb.GMMCorpOpenCount(ctx, m.db, corpID) >= gmmCorpPostOpen {
		return nil
	}
	targets := evedb.GMMHostileTargets(ctx, m.db, rules, corpID)
	if len(targets) == 0 {
		return nil
	}
	posted := map[int64]bool{}
	rows, err := m.db.QueryContext(ctx, `SELECT targetOwnerID FROM gmmJobs
		 WHERE posterID = ? AND posterKind = 'corp' AND method = ? AND state = 'open'`,
		corpID, evedb.GMMDestroyCapsuleer)
	if err != nil {
		return err
	}
	for rows.Next() {
		var t int64
		if rows.Scan(&t) == nil {
			posted[t] = true
		}
	}
	rows.Close()

	losses := m.gmmCorpLossesBy(ctx, corpID, time.Now().Add(-7*24*time.Hour).Unix())
	sort.SliceStable(targets, func(i, k int) bool {
		return losses[targets[i].ID] > losses[targets[k].ID]
	})
	var pick *evedb.GMMHostile
	for i := range targets {
		if !posted[targets[i].ID] {
			pick = &targets[i]
			break
		}
	}
	if pick == nil {
		return nil
	}
	wallet, err := evedb.GetCorpBalance(ctx, m.db, corpID)
	if err != nil {
		return err
	}
	reward, quota, ok := gmmCorpContractSize(wallet, pct, rules.PilotEarnTarget)
	if !ok {
		return nil
	}
	corpName := evedb.GMMDeskName(ctx, m.db, corpID)
	now := evedb.GMMNow()
	j := &evedb.GMMJob{
		Method:        evedb.GMMDestroyCapsuleer,
		TargetOwnerID: pick.ID,
		ScopeKind:     evedb.GMMScopeAny,
		PerPilotCap:   gmmCorpPostCap,
		Quota:         quota,
		RewardPerUnit: reward,
		EndsAt:        (now+gmmCorpPostDays*86400)/3600*3600 - 3600,
		Title:         "Wanted: " + pick.Name,
		Description: corpName + " wants ships flown by " + pick.Name + " destroyed, anywhere in New Eden. " +
			"Every ship (not capsule) of theirs you land the final blow on while signed on counts toward the contract. " +
			pick.Name + "'s own pilots cannot take it.",
		Tags: "combat,pvp,capsuleer,bounty,corporation",
	}
	if _, err := evedb.GMMPostFundedJob(ctx, m.db, rules, j, corpID); err != nil {
		return err
	}
	rlogf("rolebots: gmm corp %d posted %q (%d kills at %.0f ISK, %s)", corpID, j.Title, quota, reward, pick.Why)
	return nil
}

// gmmCorpLossesBy counts, per corporation and alliance, the final blows landed on corpID's
// members since `since` (unix seconds).
func (m *Mod) gmmCorpLossesBy(ctx context.Context, corpID, since int64) map[int64]int {
	out := map[int64]int{}
	rows, err := m.db.QueryContext(ctx, `SELECT a.corpID, a.allianceID FROM killmails k
		 JOIN killmail_attackers a ON a.killID = k.killID AND a.finalBlow = 1 AND a.isNPC = 0
		 WHERE k.victimCorpID = ? AND k.killTime >= ?`, corpID, since)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var c, a int64
		if rows.Scan(&c, &a) != nil {
			continue
		}
		if c != 0 {
			out[c]++
		}
		if a != 0 {
			out[a]++
		}
	}
	return out
}
