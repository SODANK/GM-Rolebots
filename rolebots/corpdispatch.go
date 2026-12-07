package rolebots

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	evedb "gurimoon/db"
)

// Courier dispatch: the Logistics desk points its pilots at courier contracts already posted in
// the game, and a director can send one pilot on one contract from the Management page
// (corpmanage_board.go, cmdKindDispatch). The pilot pays the collateral and keeps the reward,
// as if it had found the contract itself; the corporation only chooses who goes.
//
// What comes first:
//  1. The corporation's own tower legs. The desk holds back while a fresh tower leg is open, and
//     the starbase errand rung sits above the dispatch rung (plan_ladder.go), so a pilot holding
//     both flies the tower leg first.
//  2. Contracts made out to the corporation or one of its members, whatever they pay.
//  3. Public contracts, by what the pilot would make per jump (courierPickFor).
//
// A row lives assigned → accepted → delivered (or failed, lost, released). Its status is read
// back off the contract itself (sweepDispatch), so nothing in the courier steps has to report.

const (
	dispAssigned  = "assigned"
	dispAccepted  = "accepted"
	dispDelivered = "delivered"
	dispFailed    = "failed"
	dispLost      = "lost"
	dispReleased  = "released"

	// dispatchStartSec is how long an assigned pilot has to set off before the contract goes back.
	dispatchStartSec = 2 * 3600
	// dispatchEverySec is the desk's cadence per corporation.
	dispatchEverySec = 600
	// dispatchTowerHoldSec is how long an open tower leg holds the desk back: one nobody has taken
	// in that time does not stop every courier run.
	dispatchTowerHoldSec = 12 * 3600
)

// towerHaulKinds are the starbase legs that outrank courier duty.
var towerHaulKinds = []string{haulKindFuel, haulKindDeploy, haulKindRig, haulKindAmmo, haulKindGoo,
	haulKindFeed, haulKindScoop, haulKindBackhaul}

// corpDispatch is one rolebot_corp_dispatch row.
type corpDispatch struct {
	ID, CorpID, MissionID, CarrierID, AssignedBy int64
	Status                                       string
	AssignedAt, ClosedAt                         int64
	Note                                         string
}

func (d corpDispatch) live() bool { return d.Status == dispAssigned || d.Status == dispAccepted }

const dispatchCols = `dispatchID, corporationID, missionID, carrierID, assignedBy, status, assignedAt, closedAt, note`

func (m *Mod) queryDispatches(ctx context.Context, where string, args ...any) ([]corpDispatch, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT `+dispatchCols+` FROM rolebot_corp_dispatch `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("queryDispatches: %w", err)
	}
	defer rows.Close()
	var out []corpDispatch
	for rows.Next() {
		var d corpDispatch
		if err := rows.Scan(&d.ID, &d.CorpID, &d.MissionID, &d.CarrierID, &d.AssignedBy, &d.Status,
			&d.AssignedAt, &d.ClosedAt, &d.Note); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// dispatchCap is how many contracts a corporation keeps its Logistics pilots on at once. Pure.
func dispatchCap(logisticsMembers int) int {
	return 1 + logisticsMembers/3
}

// dispatchMadeOut reports whether a contract was made out to the corporation or one of its
// members: those go before any public one. Pure.
func dispatchMadeOut(l evedb.CourierListing, corpID int64, roster map[int64]bool) bool {
	return l.AssigneeID != 0 && (l.AssigneeID == corpID || roster[l.AssigneeID])
}

// dispatchOrder puts the contracts made out to the corporation first, then the rest by reward,
// the biggest first. Pure.
func dispatchOrder(ls []evedb.CourierListing, corpID int64, roster map[int64]bool) {
	sort.SliceStable(ls, func(i, j int) bool {
		a, b := dispatchMadeOut(ls[i], corpID, roster), dispatchMadeOut(ls[j], corpID, roster)
		if a != b {
			return a
		}
		return ls[i].TotalReward > ls[j].TotalReward
	})
}

// liveDispatchCarriers is every dispatched contract still waiting on its carrier,
// missionID → carrierID, shared for half a minute.
func (m *Mod) liveDispatchCarriers(ctx context.Context) map[int64]int64 {
	out, _ := snapshotFor(snapKey("dispatch-live"), 30*time.Second, func() (map[int64]int64, error) {
		rows, err := m.db.QueryContext(ctx, `
			SELECT missionID, carrierID FROM rolebot_corp_dispatch WHERE status IN ('assigned', 'accepted')`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		got := map[int64]int64{}
		for rows.Next() {
			var mission, carrier int64
			if rows.Scan(&mission, &carrier) == nil {
				got[mission] = carrier
			}
		}
		return got, rows.Err()
	})
	return out
}

// dispatchReleased reports whether the latest dispatch of a contract to this pilot was taken
// back, so a pilot already on its way stands down at the pickup.
func (m *Mod) dispatchReleased(ctx context.Context, missionID, charID int64) bool {
	var status string
	err := m.db.QueryRowContext(ctx, `
		SELECT status FROM rolebot_corp_dispatch WHERE missionID = ? AND carrierID = ?
		 ORDER BY dispatchID DESC LIMIT 1`, missionID, charID).Scan(&status)
	return err == nil && status == dispReleased
}

// towerLegsWaiting reports whether the corporation has a fresh tower leg nobody has taken.
func (m *Mod) towerLegsWaiting(ctx context.Context, corpID int64) bool {
	args := []any{corpID, clock.Unix() - dispatchTowerHoldSec}
	for _, k := range towerHaulKinds {
		args = append(args, k)
	}
	var n int
	_ = m.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rolebot_corp_haul
		 WHERE corporationID = ? AND status = 'open' AND postedAt > ? AND kind IN (`+placeholders(len(towerHaulKinds))+`)`,
		args...).Scan(&n)
	return n > 0
}

// logisticsBots is the Logistics members the module flies.
func (m *Mod) logisticsBots(ctx context.Context, corpID int64) []int64 {
	ids, _ := int64Column(ctx, m, `
		SELECT characterID FROM rolebot_corp_arm_members WHERE corporationID = ? AND arm = ?`,
		corpID, string(armInfrastructure))
	out := ids[:0]
	for _, id := range ids {
		if m.botFlown(id) {
			out = append(out, id)
		}
	}
	return out
}

// corpRoster is every member of a corporation, by character.
func (m *Mod) corpRoster(ctx context.Context, corpID int64) map[int64]bool {
	ids, _ := int64Column(ctx, m, `SELECT characterID FROM character_ WHERE corporationID = ?`, corpID)
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// freeCarrier loads a pilot that could be sent now: docked, between errands, holding no contract
// or tower leg of its own, and not dispatched already.
func (m *Mod) freeCarrier(ctx context.Context, charID int64, live map[int64]int64) (*botRun, bool) {
	for _, carrier := range live {
		if carrier == charID {
			return nil, false
		}
	}
	if reqBuyerAway(charID) != "" {
		return nil, false
	}
	b, err := m.loadRun(ctx, charID)
	if err != nil || b == nil || b.State == nil || b.StationID == 0 {
		return nil, false
	}
	if !interruptibleState(b.State) || b.State.Data.CourierMissionID != 0 {
		return nil, false
	}
	var legs int
	_ = m.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rolebot_corp_haul WHERE carrierID = ? AND status = 'claimed'`, charID).Scan(&legs)
	return b, legs == 0
}

// dispatchOffers is the contracts a corporation could send its pilots on: posted, not its own,
// not made out to somebody else, and not already somebody's. Made-out ones first.
func (m *Mod) dispatchOffers(ctx context.Context, corpID int64) ([]evedb.CourierListing, map[int64]bool, error) {
	contracts, err := m.openCouriers(ctx)
	if err != nil {
		return nil, nil, err
	}
	roster := m.corpRoster(ctx, corpID)
	claimed := m.claimedCouriers(ctx, 0)
	out := contracts[:0]
	for _, l := range contracts {
		switch {
		case claimed[l.MissionID] != 0:
		case l.IssuerCorpID == corpID || roster[l.IssuerID]:
			// The corporation's own contract: its desks haul their own goods (poscourier.go).
		case l.AssigneeID != 0 && !dispatchMadeOut(l, corpID, roster):
		default:
			out = append(out, l)
		}
	}
	dispatchOrder(out, corpID, roster)
	return out, roster, nil
}

// dispatchDesk is the Logistics desk's courier half: it keeps up to dispatchCap of its pilots on
// contracts, made-out ones first, and reads back how the running ones went.
func (m *Mod) dispatchDesk(ctx context.Context, c *corpCEO) {
	if !deskDue(c.CorpID, "dispatch", dispatchEverySec) {
		return
	}
	m.sweepDispatches(ctx, c.CorpID)
	pilots := m.logisticsBots(ctx, c.CorpID)
	if len(pilots) == 0 {
		return
	}
	var live int
	_ = m.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rolebot_corp_dispatch WHERE corporationID = ? AND status IN ('assigned', 'accepted')`,
		c.CorpID).Scan(&live)
	slots := dispatchCap(len(pilots)) - live
	if slots <= 0 || m.towerLegsWaiting(ctx, c.CorpID) {
		return
	}
	offers, roster, err := m.dispatchOffers(ctx, c.CorpID)
	if err != nil || len(offers) == 0 {
		return
	}
	liveMap := m.liveDispatchCarriers(ctx)
	var free []*botRun
	for _, id := range pilots {
		if b, ok := m.freeCarrier(ctx, id, liveMap); ok {
			free = append(free, b)
		}
	}
	taken := map[int64]bool{}
	send := func(b *botRun, l evedb.CourierListing, why string) bool {
		if _, err := m.insertDispatch(ctx, c.CorpID, l.MissionID, b.CharID, 0, why); err != nil {
			rlogf("rolebots: dispatch %d: %v", l.MissionID, err)
			return false
		}
		taken[l.MissionID] = true
		slots--
		m.ceoLog(ctx, c, powerBusiness, "dispatch", l.MissionID, l.TotalReward,
			"Logistics sent %s on courier contract %d to %s (%s reward, %s collateral, %s)",
			m.charNameOr(ctx, b.CharID), l.MissionID, m.stationLabel(ctx, l.DropStationID),
			iskString(l.TotalReward), iskString(l.Collateral), why)
		return true
	}
	// Made-out contracts: the nearest pilot that can carry each, whatever it pays.
	for _, l := range offers {
		if slots <= 0 || len(free) == 0 {
			return
		}
		if !dispatchMadeOut(l, c.CorpID, roster) {
			break
		}
		bi, best := -1, -1.0
		for i, b := range free {
			if l.AssigneeID != c.CorpID && l.AssigneeID != b.CharID {
				continue // made out to one member: only that member can take it
			}
			p, _, err := m.courierPickFor(ctx, b, []evedb.CourierListing{l}, true)
			if err == nil && p != nil && (bi < 0 || p.score > best) {
				bi, best = i, p.score
			}
		}
		if bi >= 0 && send(free[bi], l, "made out to the corporation") {
			free = append(free[:bi], free[bi+1:]...)
		}
	}
	// Public contracts: each free pilot its own best.
	for len(free) > 0 && slots > 0 {
		b := free[0]
		free = free[1:]
		var pool []evedb.CourierListing
		for _, l := range offers {
			if !taken[l.MissionID] && l.AssigneeID == 0 {
				pool = append(pool, l)
			}
		}
		if len(pool) == 0 {
			return
		}
		p, _, err := m.courierPickFor(ctx, b, pool, false)
		if err != nil || p == nil {
			continue
		}
		send(b, p.listing, fmt.Sprintf("%.0f ISK a jump", p.score))
	}
}

// insertDispatch records one dispatch, refusing a contract somebody is already on.
func (m *Mod) insertDispatch(ctx context.Context, corpID, missionID, carrierID, by int64, note string) (int64, error) {
	var n int
	if err := m.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM rolebot_corp_dispatch WHERE missionID = ? AND status IN ('assigned', 'accepted')`,
		missionID).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, fmt.Errorf("contract %d is already dispatched", missionID)
	}
	res, err := m.db.ExecContext(ctx, `
		INSERT INTO rolebot_corp_dispatch (corporationID, missionID, carrierID, assignedBy, status, assignedAt, note)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, corpID, missionID, carrierID, by, dispAssigned, clock.Unix(), truncate(note, 255))
	if err != nil {
		return 0, fmt.Errorf("insertDispatch: %w", err)
	}
	invalidateSnapshot(snapKey("dispatch-live"))
	invalidateSnapshot(snapKey("dispatch-carriers"))
	return res.LastInsertId()
}

// dispatchCourier is a director's "go handle this job": one contract to one pilot, or to the best
// free Logistics pilot (carrierID 0). Answers the dispatch, or 0 and why not.
func (m *Mod) dispatchCourier(ctx context.Context, corpID, missionID, carrierID, by int64) (int64, int64, string) {
	offers, _, err := m.dispatchOffers(ctx, corpID)
	if err != nil {
		return 0, 0, "the contracts could not be read"
	}
	var l *evedb.CourierListing
	for i := range offers {
		if offers[i].MissionID == missionID {
			l = &offers[i]
		}
	}
	if l == nil {
		return 0, 0, "the contract is no longer open to the corporation"
	}
	live := m.liveDispatchCarriers(ctx)
	pilots := []int64{carrierID}
	if carrierID == 0 {
		pilots = m.logisticsBots(ctx, corpID)
	}
	var pick int64
	best, why := -1.0, "no Logistics pilot is free"
	for _, id := range pilots {
		if l.AssigneeID != 0 && l.AssigneeID != corpID && l.AssigneeID != id {
			why = "it is made out to " + m.charNameOr(ctx, l.AssigneeID)
			continue
		}
		b, ok := m.freeCarrier(ctx, id, live)
		if !ok {
			if carrierID != 0 {
				why = m.charNameOr(ctx, id) + " is busy"
			}
			continue
		}
		p, tally, err := m.courierPickFor(ctx, b, []evedb.CourierListing{*l}, true)
		if err != nil || p == nil {
			if carrierID != 0 {
				why = m.charNameOr(ctx, id) + " cannot fly it (" + tally + ")"
			}
			continue
		}
		if pick == 0 || p.score > best {
			pick, best = id, p.score
		}
	}
	if pick == 0 {
		return 0, 0, why
	}
	id, err := m.insertDispatch(ctx, corpID, missionID, pick, by, "ordered by "+m.charNameOr(ctx, by))
	if err != nil {
		return 0, 0, "it is already somebody's"
	}
	return id, pick, ""
}

// closeDispatch ends a dispatch that is still live.
func (m *Mod) closeDispatch(ctx context.Context, id int64, status, note string) {
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_corp_dispatch SET status = ?, closedAt = ?, note = ?
		 WHERE dispatchID = ? AND status IN ('assigned', 'accepted')`, status, clock.Unix(), truncate(note, 255), id)
	invalidateSnapshot(snapKey("dispatch-live"))
	invalidateSnapshot(snapKey("dispatch-carriers"))
}

// releaseDispatch takes a contract back from its pilot before it is accepted. Answers why not, ""
// when it is released.
func (m *Mod) releaseDispatch(ctx context.Context, id int64, by string) string {
	ds, err := m.queryDispatches(ctx, `WHERE dispatchID = ?`, id)
	if err != nil {
		return "The board could not be read. Try again shortly."
	}
	if len(ds) == 0 || !ds[0].live() {
		return ""
	}
	if m.sweepDispatch(ctx, &ds[0]); ds[0].Status == dispAccepted {
		return m.charNameOr(ctx, ds[0].CarrierID) + " has the package aboard. Let them deliver."
	}
	if ds[0].live() {
		m.closeDispatch(ctx, id, dispReleased, "released by "+by)
	}
	return ""
}

// sweepDispatches reads back every live dispatch of a corporation.
func (m *Mod) sweepDispatches(ctx context.Context, corpID int64) {
	ds, err := m.queryDispatches(ctx, `WHERE corporationID = ? AND status IN ('assigned', 'accepted')`, corpID)
	if err != nil {
		return
	}
	for i := range ds {
		m.sweepDispatch(ctx, &ds[i])
	}
}

// dispatchNext is what a live dispatch becomes given its contract, "" for no change. Pure.
func dispatchNext(d corpDispatch, found bool, state int, acceptor int64, inCorp, onItsWay bool, now int64) (string, string) {
	switch d.Status {
	case dispAssigned:
		switch {
		case !found:
			return dispLost, "the contract is gone"
		case state == evedb.CourierStateAccepted && acceptor == d.CarrierID:
			return dispAccepted, "accepted"
		case state != evedb.CourierStatePosted:
			return dispLost, "somebody else took it, or it closed"
		case !inCorp:
			return dispReleased, "the pilot left the corporation"
		case now-d.AssignedAt > dispatchStartSec && !onItsWay:
			return dispReleased, "the pilot did not set off in time"
		}
	case dispAccepted:
		switch {
		case !found:
			return dispFailed, "the contract is gone"
		case state == evedb.CourierStateDelivered:
			return dispDelivered, "delivered"
		case state == evedb.CourierStateFailed || state == evedb.CourierStateExpired:
			return dispFailed, "not delivered"
		}
	}
	return "", ""
}

// sweepDispatch moves one dispatch along by its contract.
func (m *Mod) sweepDispatch(ctx context.Context, d *corpDispatch) {
	if !d.live() {
		return
	}
	var state int
	var acceptor int64
	err := m.db.QueryRowContext(ctx, `
		SELECT state, COALESCE(acceptorID, 0) FROM couriermissions WHERE missionID = ?`, d.MissionID).Scan(&state, &acceptor)
	if err != nil && err != sql.ErrNoRows {
		return
	}
	onItsWay := false
	forEachClaim(m.claimsBoardNow(ctx), func(charID int64, c botClaim) {
		if charID == d.CarrierID && c.CourierMissionID == d.MissionID {
			onItsWay = true
		}
	})
	next, note := dispatchNext(*d, err == nil, state, acceptor, m.charCorpID(ctx, d.CarrierID) == d.CorpID, onItsWay, clock.Unix())
	switch next {
	case "":
		return
	case dispAccepted:
		_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_corp_dispatch SET status = ?, note = ? WHERE dispatchID = ? AND status = ?`,
			dispAccepted, note, d.ID, dispAssigned)
	default:
		m.closeDispatch(ctx, d.ID, next, note)
	}
	d.Status, d.Note = next, note
}

// dispatchDue is the pilot's half: a contract its corporation sent it on is taken up like one it
// found itself (courierAcceptPlan), the pay floor aside.
func (m *Mod) dispatchDue(ctx context.Context, b *botRun) (bool, error) {
	if b == nil || b.State == nil || b.State.Data.CourierMissionID != 0 {
		return false, nil
	}
	carriers, _ := snapshotFor(snapKey("dispatch-carriers"), time.Minute, func() (map[int64]bool, error) {
		return m.corpIDsWhere(ctx, `SELECT carrierID FROM rolebot_corp_dispatch WHERE status = 'assigned'`)
	})
	if !carriers[b.CharID] {
		return false, nil
	}
	ds, err := m.queryDispatches(ctx, `WHERE carrierID = ? AND status = ? ORDER BY (assignedBy <> 0) DESC, dispatchID LIMIT 1`,
		b.CharID, dispAssigned)
	if err != nil || len(ds) == 0 {
		return false, err
	}
	d := ds[0]
	row, err := evedb.GetCourierByID(ctx, m.db, d.MissionID)
	if err != nil || row == nil || row.State != evedb.CourierStatePosted {
		m.closeDispatch(ctx, d.ID, dispLost, "the contract closed before the pilot set off")
		return false, nil
	}
	var balance float64
	_ = m.db.QueryRowContext(ctx, `SELECT balance FROM character_ WHERE characterID = ?`, b.CharID).Scan(&balance)
	if row.Collateral > spendable(balance) {
		m.closeDispatch(ctx, d.ID, dispReleased, "the pilot cannot cover the collateral")
		return false, nil
	}
	st := b.State
	st.Activity = ActCourier
	ready, err := m.ensureActivityShip(ctx, b, ActCourier)
	if err != nil || !ready {
		return true, err
	}
	st.Data.CourierMissionID = row.MissionID
	st.Data.CourierPickupStation = row.PickupStationID
	st.Data.CourierDropStation = row.DropStationID
	st.Data.CourierReward = row.TotalReward
	st.Data.CourierCollateral = row.Collateral
	st.Data.CourierVolumeM3 = row.Volume
	who := "the Logistics desk"
	if d.AssignedBy != 0 {
		who = m.charNameOr(ctx, d.AssignedBy)
	}
	m.logBot(b.CharID, logInfo, "courier", "sent by %s on contract %d: %.0f ISK reward, %.0f ISK collateral, %.0f m³",
		who, row.MissionID, row.TotalReward, row.Collateral, row.Volume)
	return true, m.beginTravel(ctx, b, m.stationSystemOf(ctx, row.PickupStationID), row.PickupStationID,
		string(TaskCourierPickup))
}

// recentDispatches is a corporation's latest dispatches, for its Logistics page.
func (m *Mod) recentDispatches(ctx context.Context, corpID int64, n int) []corpDispatch {
	ds, _ := m.queryDispatches(ctx, `WHERE corporationID = ? ORDER BY dispatchID DESC LIMIT ?`, corpID, n)
	return ds
}

// assignHaulLeg hands one haul-board leg to one pilot, as if it had claimed it (claimHaulLeg).
// Answers why not, "" when it is handed over.
func (m *Mod) assignHaulLeg(ctx context.Context, corpID, legID, charID int64) string {
	l, err := m.loadHaul(ctx, legID)
	switch {
	case err != nil:
		return "the board could not be read"
	case l == nil || l.CorpID != corpID:
		return "the leg left the board"
	case l.carryingAny():
		return m.charNameOr(ctx, l.CarrierID) + " has the goods aboard"
	case l.Status != "open" && l.Status != "claimed":
		return "the leg is closed"
	case m.charCorpID(ctx, charID) != corpID:
		return m.charNameOr(ctx, charID) + " is not a member"
	case !m.botFlown(charID):
		return "only a bot pilot is handed a leg; a capsuleer takes it from the board"
	}
	res, err := m.db.ExecContext(ctx, `
		UPDATE rolebot_corp_haul SET status = 'claimed', carrierID = ?, claimedAt = ?
		 WHERE legID = ? AND status IN ('open', 'claimed') AND COALESCE(carrying, '') = ''`,
		charID, clock.Unix(), legID)
	if err != nil {
		return "the board could not be written"
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "somebody has the goods aboard"
	}
	markPosWork(corpID)
	invalidateSnapshot(snapKey("pos-carriers"))
	return ""
}
