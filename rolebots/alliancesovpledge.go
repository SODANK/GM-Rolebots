package rolebots

// The sov-tower pledge: the alliance pays for one member's tower in a system it means to hold.
//
// allianceSovPledge (the executor) keeps up to sovPledgeMaxOpen going: each picks a free target and a
// builder (pickSovPledgeBuilder), prices a Small mining tower on its best usable moon or, with none, a
// claim fortress (fortressSize, towerBuildCost), and raises the builder's shortfall as
// 'sovtower' tithe rows payable to it (sovPledgeShares). The builder holds the money under a
// sovPledgeCommit that towerFreeCapital adds back; considerNewTower plants it in the pledged system,
// one over the cap; planTower links the plan (linkSovPledge); settleSovPledges closes it.
// Switch: rolebots.alliance.frontier. Design note: docs/ALLIANCES.md, "The sov-tower pledge".

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"

	evedb "gurimoon/db"
)

const (
	titheKindSovTower = "sovtower"  // rolebot_alliance_ledger.kind
	sovPledgeCommit   = "sovpledge" // rolebot_corp_commit.refKind on the builder, refID = pledgeID

	sovPledgeOpen    = "open"    // raising money, no plan yet
	sovPledgePlanned = "planned" // the builder planned the tower; waiting for it to stand
	sovPledgeDone    = "done"    // the tower is rigging or running
	sovPledgeFailed  = "failed"  // the plan died before the tower stood
	sovPledgeExpired = "expired" // no plan within sovPledgeTTLSec; paid shares repaid
	sovPledgeVoid    = "void"    // the builder left the alliance

	// sovPledgeTTLSec is how long a pledge waits for its plan.
	sovPledgeTTLSec = 14 * 86400
	// sovPledgeRetrySec is how long the executor rests after a pass that found nothing to pledge.
	sovPledgeRetrySec = 6 * 3600
	// sovPledgeMaxOpen is how many pledges an alliance keeps going at once (open or planned), each in
	// its own system with its own builder.
	sovPledgeMaxOpen = 3
)

// sovPledgeTried is when each alliance last looked for a pledge and found none (allianceID to unix).
var sovPledgeTried sync.Map

// sovPledge is one rolebot_alliance_sovpledge row.
type sovPledge struct {
	ID, AllianceID, BuilderCorpID int64
	SystemID, MoonID              int64
	Total, Shortfall              float64
	Status                        string
	PlanID, CreatedAt, ExpiresAt  int64
}

const sovPledgeCols = `pledgeID, allianceID, builderCorpID, systemID, moonID, total, shortfall, status, planID, createdAt, expiresAt`

func scanSovPledge(sc interface{ Scan(...any) error }) (*sovPledge, error) {
	p := &sovPledge{}
	if err := sc.Scan(&p.ID, &p.AllianceID, &p.BuilderCorpID, &p.SystemID, &p.MoonID, &p.Total, &p.Shortfall,
		&p.Status, &p.PlanID, &p.CreatedAt, &p.ExpiresAt); err != nil {
		return nil, err
	}
	return p, nil
}

// openSovPledgeFor is the open pledge naming the corporation as builder, nil with none or when the
// corporation has left the pledging alliance.
func (m *Mod) openSovPledgeFor(ctx context.Context, corpID int64) *sovPledge {
	p, err := scanSovPledge(m.db.QueryRowContext(ctx, `
		SELECT `+sovPledgeCols+` FROM rolebot_alliance_sovpledge
		 WHERE builderCorpID = ? AND status = ? ORDER BY pledgeID LIMIT 1`, corpID, sovPledgeOpen))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			rlogf("rolebots: sov pledge of corp %d: %v", corpID, err)
		}
		return nil
	}
	if m.corpAllianceID(ctx, corpID) != p.AllianceID {
		return nil
	}
	return p
}

// sovPledgeHeld is the pledge money the corporation holds for its tower: its open sovPledgeCommit rows.
func (m *Mod) sovPledgeHeld(ctx context.Context, corpID int64) float64 {
	var held float64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(GREATEST(amount - spent, 0)), 0) FROM rolebot_corp_commit
		 WHERE corporationID = ? AND refKind = ? AND closedAt = 0`, corpID, sovPledgeCommit).Scan(&held)
	return held
}

// towerFreeCapital is what a corporation may put into a tower: its free capital and the pledge money it
// holds for one.
func (m *Mod) towerFreeCapital(ctx context.Context, corpID int64, ch Charter) (float64, error) {
	free, _, err := m.corpFreeCapital(ctx, corpID, ch)
	if err != nil {
		return 0, err
	}
	return free + m.sovPledgeHeld(ctx, corpID), nil
}

// sovPledgePaidIn is what the members have paid toward a pledge.
func (m *Mod) sovPledgePaidIn(ctx context.Context, pledgeID int64) float64 {
	var paid float64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(amount), 0) FROM rolebot_alliance_ledger
		 WHERE kind = ? AND refID = ? AND status = ?`, titheKindSovTower, pledgeID, titheStatusPaid).Scan(&paid)
	return paid
}

// refreshSovPledgeCommit sets the builder's commit to what has been paid in, while the pledge is open
// (payTithes, after a share is paid).
func (m *Mod) refreshSovPledgeCommit(ctx context.Context, builder, pledgeID int64) {
	var status string
	_ = m.db.QueryRowContext(ctx, `SELECT status FROM rolebot_alliance_sovpledge WHERE pledgeID = ?`, pledgeID).Scan(&status)
	if status != sovPledgeOpen {
		return
	}
	_ = m.openCommit(ctx, builder, sovPledgeCommit, pledgeID, m.sovPledgePaidIn(ctx, pledgeID))
}

// sovPledgeWaitLine is the builder's outcome while the money comes in.
func (m *Mod) sovPledgeWaitLine(ctx context.Context, p *sovPledge) string {
	return fmt.Sprintf("waits on its alliance's pledge for a tower at %s: %s of %s paid in",
		systemNameOf(ctx, m, p.SystemID), iskString(m.sovPledgePaidIn(ctx, p.ID)), iskString(p.Shortfall))
}

// linkSovPledge ties a new plan to the builder's open pledge when it stands in the pledged system: the
// money goes into the plan (its commit closes) and the pledge waits on the tower.
func (m *Mod) linkSovPledge(ctx context.Context, c *corpCEO, plan *towerPlan) {
	p := m.openSovPledgeFor(ctx, c.CorpID)
	if p == nil || plan.SystemID != p.SystemID {
		return
	}
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_sovpledge SET status = ?, planID = ? WHERE pledgeID = ? AND status = ?`,
		sovPledgePlanned, plan.PlanID, p.ID, sovPledgeOpen)
	m.closeCommit(ctx, sovPledgeCommit, p.ID)
	m.allianceBook(ctx, p.AllianceID, c.CorpID, "sovpledge", p.SystemID, p.Total,
		"%s planned the tower the alliance pledged for at %s", ownerNameOf(ctx, m.db, c.CorpID), systemNameOf(ctx, m, p.SystemID))
}

// ── the executor's pass ─────────────────────────────────────────────────────

// sovPledgeCand is a member that could build the pledged tower.
type sovPledgeCand struct {
	CorpID int64
	Free   float64
	Jumps  int // from its nearest office to the system
	// Building: a tower of its own is still planned or staging, and it brings one together at a
	// time (considerNewTower), so the pledge would wait behind it.
	Building bool
}

// pickSovPledgeBuilder is the member not already bringing a tower together, then with the most free
// capital, then the fewest jumps, then the lowest corpID; 0 with none. Pure.
func pickSovPledgeBuilder(cands []sovPledgeCand) int64 {
	if len(cands) == 0 {
		return 0
	}
	cs := append([]sovPledgeCand(nil), cands...)
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].Building != cs[j].Building {
			return !cs[i].Building
		}
		if cs[i].Free != cs[j].Free {
			return cs[i].Free > cs[j].Free
		}
		if cs[i].Jumps != cs[j].Jumps {
			return cs[i].Jumps < cs[j].Jumps
		}
		return cs[i].CorpID < cs[j].CorpID
	})
	return cs[0].CorpID
}

// sovPledgeShortfall is what the builder lacks of the total, in whole ISK, never below 0. Pure.
func sovPledgeShortfall(total, free float64) float64 {
	return math.Max(0, math.Ceil(total-math.Max(free, 0)))
}

// sovPledgeShares splits the shortfall among the paying members (every member but the builder and the
// human-run ones, who have no think to pay from) by pilots, whole ISK; the rounding remainder goes to the
// largest share. Empty when nobody can pay or nothing is owed. Pure.
func sovPledgeShares(members []allianceMemberFacts, builder int64, shortfall float64) map[int64]float64 {
	out := map[int64]float64{}
	if shortfall <= 0 {
		return out
	}
	var payers []allianceMemberFacts
	var heads float64
	for _, f := range members {
		if f.CorpID == builder || f.HumanCEO {
			continue
		}
		payers = append(payers, f)
		heads += math.Max(1, float64(f.Pilots))
	}
	if len(payers) == 0 {
		return out
	}
	var dealt float64
	var top int64
	for _, f := range payers {
		s := math.Floor(shortfall * math.Max(1, float64(f.Pilots)) / heads)
		out[f.CorpID] = s
		dealt += s
		if top == 0 || s > out[top] || (s == out[top] && f.CorpID < top) {
			top = f.CorpID
		}
	}
	out[top] += shortfall - dealt
	return out
}

// allianceSovPledge is the executor's pledge pass: it settles the alliance's pledges, then raises a new
// one while fewer than sovPledgeMaxOpen are going and a free target can take a tower: a Small mining
// tower on the best surveyed moon there, or, where no moon is worth mining, a fortress that claims the
// system by standing in it.
func (m *Mod) allianceSovPledge(ctx context.Context, c *corpCEO, ch Charter, seat *allianceSeat, members []allianceMemberFacts) error {
	m.settleSovPledges(ctx, seat)
	going, _ := int64Column(ctx, m, `
		SELECT systemID FROM rolebot_alliance_sovpledge WHERE allianceID = ? AND status IN (?, ?)`,
		seat.AllianceID, sovPledgeOpen, sovPledgePlanned)
	if len(going) >= sovPledgeMaxOpen {
		return nil
	}
	// A member already building one pledged tower is not named for another.
	busy := map[int64]bool{}
	if ids, err := int64Column(ctx, m, `
		SELECT builderCorpID FROM rolebot_alliance_sovpledge WHERE allianceID = ? AND status = ?`,
		seat.AllianceID, sovPledgeOpen); err == nil {
		for _, id := range ids {
			busy[id] = true
		}
	}
	now := clock.Unix()
	if v, ok := sovPledgeTried.Load(seat.AllianceID); ok && now-v.(int64) < sovPledgeRetrySec {
		return nil
	}
	sovPledgeTried.Store(seat.AllianceID, now)
	targets := m.allianceFrontierSystems(ctx, seat.AllianceID)
	if len(targets) == 0 {
		return nil
	}
	// A target where a member already plans or holds a tower needs no pledge.
	if ids := memberCorpIDs(members); len(ids) > 0 {
		taken, _ := int64Column(ctx, m, `
			SELECT DISTINCT systemID FROM rolebot_corp_towers
			 WHERE corporationID IN (`+int64CSV(ids)+`) AND status <> 'gone'`)
		owned, _ := int64Column(ctx, m, `
			SELECT DISTINCT solarSystemID FROM starbase WHERE ownerCorpID IN (`+int64CSV(ids)+`)`)
		for _, s := range append(taken, owned...) {
			delete(targets, s)
		}
	}
	// Nor does one another pledge already covers, or one the alliance holds.
	for _, s := range going {
		delete(targets, s)
	}
	held := m.allianceHeldSystems(ctx, seat.AllianceID)
	for s := range held {
		delete(targets, s)
	}
	if len(targets) == 0 {
		return nil
	}
	// The best usable moon the alliance has surveyed in a free target (intel is shared alliance-wide).
	hq := int64(0)
	if facts, err := getAnyCorpFacts(ctx, m.db, c.CorpID); err == nil {
		hq = facts.StationID
	}
	floor := 0.0
	if hq != 0 {
		floor = m.miningValueFloor(ctx, c, ch, hq)
	}
	intel, err := m.corpMoonIntel(ctx, c.CorpID, moonR4)
	if err != nil {
		return err
	}
	occupied := m.occupiedMoons(ctx)
	var moon *moonIntel
	for i := range intel {
		mi := &intel[i]
		if targets[mi.SystemID] && !occupied[mi.MoonID] && mi.Value > 0 && mi.Value >= floor &&
			(moon == nil || mi.Value > moon.Value) {
			moon = mi
		}
	}
	purpose, sysID := purposeMining, int64(0)
	if moon != nil {
		sysID = moon.SystemID
	} else {
		// No moon worth mining in any free target: a fortress claims the best-scored one that still
		// has a free moon to stand on (sovClaimSet's rule, alliance-wide).
		purpose = purposeFortress
		sysID = m.bestClaimTarget(ctx, seat.AllianceID, targets, occupied)
		if sysID == 0 {
			return nil
		}
	}
	u, err := m.universe(ctx)
	if err != nil || u == nil {
		return err
	}
	type builderCtx struct {
		ceo   *corpCEO
		ch    Charter
		facts *CorpFacts
	}
	ctxOf := map[int64]builderCtx{}
	var cands []sovPledgeCand
	for _, f := range members {
		if f.HumanCEO || busy[f.CorpID] {
			continue
		}
		plans, _ := m.corpTowerPlans(ctx, f.CorpID, true)
		if _, n := capTowers(plans); purpose == purposeFortress && n >= sovFortressMax {
			continue // a fortress stands outside the cap, sovFortressMax to a corporation (considerNewTower)
		}
		building := false
		for _, p := range plans {
			if p.Status == towerPlanned || p.Status == towerStaging {
				building = true
			}
		}
		bc, err := getCEO(ctx, m.db, f.CorpID)
		if err != nil || bc == nil {
			continue
		}
		bch := ceoCharterOf(ctx, m, bc)
		if want, _ := m.frontierAmbition(ctx, bc, bch); !want {
			continue
		}
		facts, err := getAnyCorpFacts(ctx, m.db, f.CorpID)
		if err != nil {
			continue
		}
		bhq := facts.StationID
		if bhq == 0 {
			bhq, _ = m.corpFactoryOffice(ctx, f.CorpID)
		}
		if bhq == 0 {
			continue
		}
		mems, _ := m.corpMembers(ctx, f.CorpID, 0)
		eligible := 0
		for _, cm := range mems {
			if cm.Eligible() {
				eligible++
			}
		}
		if maxTowersFor(eligible) == 0 {
			continue
		}
		reach, _ := m.corpPlatformReach(ctx, f.CorpID, bhq, u, unlimitedJumps)
		j, ok := reach[sysID]
		if !ok {
			continue
		}
		free, _, err := m.corpFreeCapital(ctx, f.CorpID, bch)
		if err != nil {
			continue
		}
		cands = append(cands, sovPledgeCand{CorpID: f.CorpID, Free: free, Jumps: j, Building: building})
		ctxOf[f.CorpID] = builderCtx{bc, bch, facts}
	}
	builder := pickSovPledgeBuilder(cands)
	if builder == 0 {
		return nil
	}
	b := ctxOf[builder]
	var free float64
	for _, cd := range cands {
		if cd.CorpID == builder {
			free = cd.Free
		}
	}
	// The tower as planTower would build it, with its margin: a Small mining tower on the moon, or a
	// fortress at fortressSize (the moon is the builder's pick, siteCandidates).
	race := pickTowerRace(m.charRace(ctx, b.ceo.CharID), b.ch.Xenophobia, m.isotopeCostNear(ctx, sysID))
	tags := b.facts.Policy.Tags
	in := layoutInput{Purpose: purposeFortress, Size: fortressSize, Race: race, Tags: tags, Seed: sysID}
	moonID, where, what := int64(0), systemNameOf(ctx, m, sysID), sizeLabel(fortressSize)+" fortress"
	if moon != nil {
		ids := make([]int64, 0, len(moon.Materials))
		for _, mm := range moon.Materials {
			ids = append(ids, mm.TypeID)
		}
		unit := map[int64]float64{}
		if vals, err := evedb.TypeValues(ctx, m.db, ids); err == nil {
			for _, id := range ids {
				unit[id] = vals[id].Value
			}
		}
		in = layoutInput{Purpose: purposeMining, Size: towerSmall, Race: race,
			Materials: materialsByValue(moon.Materials, unit), Tags: tags,
			Arrays: m.purposeArrays(ctx, builder, purposeMining, tags), Seed: moon.MoonID}
		moonID, where, what = moon.MoonID, moonNameOf(ctx, m, moon.MoonID), "Small tower"
	}
	_, _, kit, keep, err := m.towerBuildCost(ctx, in, sysID, builder)
	if err != nil {
		return err
	}
	total := math.Ceil((kit + keep) * towerNeedMargin)
	shortfall := sovPledgeShortfall(total, free)
	shares := sovPledgeShares(members, builder, shortfall)
	if shortfall > 0 && len(shares) == 0 {
		return nil // nobody else to pay: the builder saves on its own
	}
	sys := systemNameOf(ctx, m, sysID)
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO rolebot_alliance_sovpledge
		  (allianceID, builderCorpID, systemID, moonID, total, shortfall, status, createdAt, expiresAt, note)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		seat.AllianceID, builder, sysID, moonID, total, shortfall, sovPledgeOpen, now, now+sovPledgeTTLSec,
		truncate(fmt.Sprintf("a %s at %s for %s", what, where, ownerNameOf(ctx, m.db, builder)), 255))
	if err != nil {
		return fmt.Errorf("sov pledge: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := m.titheIssue(ctx, seat.AllianceID, builder, shares, titheKindSovTower, id,
		"pledge toward a tower holding "+sys); err != nil {
		return err
	}
	sovPledgeTried.Delete(seat.AllianceID)
	line := fmt.Sprintf("asks the alliance to fund %s's tower at %s: %s to raise among %d member(s), %s in all",
		ownerNameOf(ctx, m.db, builder), sys, iskString(shortfall), len(shares), iskString(total))
	if shortfall == 0 {
		line = fmt.Sprintf("names %s to build the alliance's tower at %s (%s, which it can pay itself)",
			ownerNameOf(ctx, m.db, builder), sys, iskString(total))
	}
	m.ceoLog(ctx, c, powerAlliance, "sovpledge", sysID, shortfall, "%s", line)
	m.allianceBook(ctx, seat.AllianceID, c.CorpID, "sovpledge", sysID, shortfall, "%s", line)
	m.allianceBulletin(ctx, seat.AllianceID, c.CharID, fmt.Sprintf("%s: a tower for %s", seat.Name, sys),
		fmt.Sprintf("The executor asks the members to fund a %s at %s, built by %s. Each member's share is in the alliance ledger and falls due within a week. A tower online there counts for the alliance's claim.",
			what, where, ownerNameOf(ctx, m.db, builder)))
	markPosWork(builder)
	wakeCEO(builder)
	return nil
}

// bestClaimTarget is the free target a claim fortress is pledged for: the best-scored of the
// alliance's targets in free that is contestable 0.0 and has a moon nobody has towered; 0 with none.
func (m *Mod) bestClaimTarget(ctx context.Context, allianceID int64, free, occupied map[int64]bool) int64 {
	ids, _ := int64Column(ctx, m, `
		SELECT systemID FROM rolebot_alliance_targets
		 WHERE allianceID = ? AND kind IN ('sov', 'stake') ORDER BY score DESC, systemID`, allianceID)
	contestable := m.sovContestableFn(ctx)
	for _, sys := range ids {
		if !free[sys] || !contestable(sys) {
			continue
		}
		moons, _ := int64Column(ctx, m, `SELECT itemID FROM mapDenormalize WHERE groupID = 8 AND solarSystemID = ?`, sys)
		for _, moon := range moons {
			if !occupied[moon] {
				return sys
			}
		}
	}
	return 0
}

// settleSovPledges closes what is finished: a planned pledge whose tower stands (done) or whose plan died
// (failed), an open one past expiry (expired, repaid) and one whose builder left the alliance (void,
// repaid as far as it can).
func (m *Mod) settleSovPledges(ctx context.Context, seat *allianceSeat) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT `+sovPledgeCols+` FROM rolebot_alliance_sovpledge WHERE allianceID = ? AND status IN (?, ?)`,
		seat.AllianceID, sovPledgeOpen, sovPledgePlanned)
	if err != nil {
		return
	}
	var list []*sovPledge
	for rows.Next() {
		if p, err := scanSovPledge(rows); err == nil {
			list = append(list, p)
		}
	}
	rows.Close()
	now := clock.Unix()
	for _, p := range list {
		sys := systemNameOf(ctx, m, p.SystemID)
		switch {
		case m.corpAllianceID(ctx, p.BuilderCorpID) != p.AllianceID:
			m.closeSovPledge(ctx, p, sovPledgeVoid, "the builder left the alliance", true)
			m.allianceBook(ctx, p.AllianceID, p.BuilderCorpID, "sovpledge", p.SystemID, 0,
				"the pledge for a tower at %s is void: %s left the alliance", sys, ownerNameOf(ctx, m.db, p.BuilderCorpID))
		case p.Status == sovPledgeOpen && now >= p.ExpiresAt:
			m.closeSovPledge(ctx, p, sovPledgeExpired, "no tower was planned in time", true)
			m.allianceBook(ctx, p.AllianceID, p.BuilderCorpID, "sovpledge", p.SystemID, 0,
				"the pledge for a tower at %s expired unplanned; %s repays what was paid in", sys, ownerNameOf(ctx, m.db, p.BuilderCorpID))
		case p.Status == sovPledgePlanned:
			var status string
			_ = m.db.QueryRowContext(ctx, `SELECT status FROM rolebot_corp_towers WHERE planID = ?`, p.PlanID).Scan(&status)
			switch status {
			case towerRigging, towerRunning:
				m.closeSovPledge(ctx, p, sovPledgeDone, "the tower stands", false)
				m.allianceBook(ctx, p.AllianceID, p.BuilderCorpID, "sovpledge", p.SystemID, p.Total,
					"the tower the alliance funded at %s is online", sys)
			case towerGone, "":
				m.closeSovPledge(ctx, p, sovPledgeFailed, "the plan died before the tower stood", false)
				m.allianceBook(ctx, p.AllianceID, p.BuilderCorpID, "sovpledge", p.SystemID, 0,
					"the tower the alliance funded at %s never stood", sys)
			}
		}
	}
}

// closeSovPledge ends a pledge: unpaid shares are voided, the builder's commit closes and, with repay,
// paid shares go back to their payers as far as the builder can carry them.
func (m *Mod) closeSovPledge(ctx context.Context, p *sovPledge, status, why string, repay bool) {
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_ledger SET status = ?, reason = LEFT(CONCAT(reason, ' — ', ?), 255)
		 WHERE kind = ? AND refID = ? AND status = ?`,
		titheStatusVoid, why, titheKindSovTower, p.ID, titheStatusPending)
	m.closeCommit(ctx, sovPledgeCommit, p.ID)
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_sovpledge SET status = ?, closedAt = ?, note = LEFT(CONCAT(note, ' — ', ?), 255)
		 WHERE pledgeID = ?`, status, clock.Unix(), why, p.ID)
	if repay {
		m.repaySovPledge(ctx, p)
	}
}

// repaySovPledge returns each paid share from the builder to its payer, marked repaid; a share the
// builder cannot cover stays paid.
func (m *Mod) repaySovPledge(ctx context.Context, p *sovPledge) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT titheID, debtorCorpID, amount FROM rolebot_alliance_ledger
		 WHERE kind = ? AND refID = ? AND executorCorpID = ? AND status = ?`,
		titheKindSovTower, p.ID, p.BuilderCorpID, titheStatusPaid)
	if err != nil {
		return
	}
	type share struct {
		id, debtor int64
		amount     float64
	}
	var list []share
	for rows.Next() {
		var s share
		if rows.Scan(&s.id, &s.debtor, &s.amount) == nil {
			list = append(list, s)
		}
	}
	rows.Close()
	sys := systemNameOf(ctx, m, p.SystemID)
	for _, s := range list {
		if s.amount < 1 {
			continue
		}
		reason := evedb.JournalReason("Alliance pledge repaid — " + sys)
		if _, _, err := m.corpWithdraw(ctx, p.BuilderCorpID, s.debtor, s.amount, reason); err != nil {
			continue
		}
		_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_alliance_ledger SET status = ? WHERE titheID = ?`, titheStatusRepaid, s.id)
		m.corpBook(ctx, p.BuilderCorpID, lineTithe, -s.amount, s.debtor, reason)
		m.corpBook(ctx, s.debtor, lineTithe, s.amount, p.BuilderCorpID, reason)
	}
}
