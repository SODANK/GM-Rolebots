package rolebots

import (
	"context"
	"fmt"
	"sort"
	"strings"

	evedb "gurimoon/db"
)

// The Sales desk's first job every pass: go over the hangars before anything is priced.
//
// A purchase lands in Sales whoever ordered it, and an unsold order comes back there, so until the
// sorter has run the shelf for sale holds other departments' goods. sortHangars files the market's
// fills against the orders they were bought for, serves open requisitions from what Sales already
// holds, sends what stands in the wrong hangar to the right one (hangarResort), and leaves the
// rest to the lister (corpsales.go). It never touches the CEO's own hangar, Logistics, an assembled
// ship, a locked print, a print in a job, or goods a hauler has been told to fetch.

const (
	// hangarSortMax is how many stacks one pass refiles, so a first pass over an old
	// corporation's hangars does not hold its think.
	hangarSortMax = 400
)

// sortedDivs is the divisions the sorter reads.
var sortedDivs = []int64{corpDivSales, corpDivOriginals, corpDivCopies, corpDivIndustry, corpDivYard}

// officeStack is one stack in a corporation office.
type officeStack struct {
	StationID, OfficeID int64
	ItemID, Qty, Flag   int64
	Singleton           bool
	hangarItem
}

// hangarStacks is every stack the sorter may move: in the divisions it reads, packaged or a
// blueprint, not locked down.
func (m *Mod) hangarStacks(ctx context.Context, corpID int64) ([]officeStack, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT o.stationID, o.itemID, e.itemID, e.quantity, e.flag, e.singleton, e.typeID, t.groupID, g.categoryID,
		       COALESCE(b.copy, 0)
		  FROM crpoffices o
		  JOIN entity e    ON e.locationID = o.itemID AND e.ownerID = o.corporationID
		  JOIN invTypes t  ON t.typeID = e.typeID
		  JOIN invGroups g ON g.groupID = t.groupID
		  LEFT JOIN invBlueprints b ON b.blueprintID = e.itemID
		 WHERE o.corporationID = ? AND e.flag IN (`+placeholders(len(sortedDivs))+`) AND e.quantity > 0
		   AND (e.singleton = 0 OR g.categoryID = ?)
		   AND NOT EXISTS (SELECT 1 FROM crpLockedItems l WHERE l.itemID = e.itemID)
		 ORDER BY o.stationID, e.flag, e.typeID, e.quantity DESC, e.itemID`,
		append(append([]any{corpID}, int64Args(sortedDivs)...), catBlueprint)...)
	if err != nil {
		return nil, fmt.Errorf("hangar stacks: %w", err)
	}
	defer rows.Close()
	var out []officeStack
	for rows.Next() {
		var s officeStack
		if err := rows.Scan(&s.StationID, &s.OfficeID, &s.ItemID, &s.Qty, &s.Flag, &s.Singleton,
			&s.TypeID, &s.GroupID, &s.CatID, &s.Copy); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// divisionHold is units of a type in one office's division that are spoken for.
type divisionHold struct{ OfficeID, Flag, TypeID int64 }

// hauledStock is what open haul legs are to fetch from the corporation's offices.
func (m *Mod) hauledStock(ctx context.Context, corpID int64) map[divisionHold]int64 {
	out := map[divisionHold]int64{}
	legs, err := m.queryHauls(ctx, `
		WHERE corporationID = ? AND fromKind = ? AND status IN ('open', 'claimed', 'contract')`, corpID, haulFromOffice)
	if err != nil {
		return out
	}
	for _, l := range legs {
		for _, it := range l.Items {
			f := it.Flag
			if f < 0 {
				f = l.FromFlag
			}
			if it.Qty > 0 {
				out[divisionHold{l.FromID, f, it.TypeID}] += it.Qty
			}
		}
	}
	return out
}

// hangarMove is one stack, or part of one, the sorter refiles.
type hangarMove struct {
	officeStack
	To, Units int64
}

// planHangarSort is what the sorter would move, at most limit stacks (0 = all of them). Pure but for
// the book's own reads: the management page previews with it.
func planHangarSort(b *hangarBook, stacks []officeStack, held map[divisionHold]int64, limit int) []hangarMove {
	var out []hangarMove
	left := map[divisionHold]int64{}
	for k, v := range held {
		left[k] = v
	}
	// What this pass already sends to the builders, so two stacks do not both answer one shortage.
	type want struct{ station, typeID int64 }
	sent := map[want]int64{}
	for _, s := range stacks {
		if limit > 0 && len(out) >= limit {
			break
		}
		qty := s.Qty
		k := divisionHold{s.OfficeID, s.Flag, s.TypeID}
		if h := left[k]; h > 0 {
			take := min(h, qty)
			left[k] -= take
			qty -= take
		}
		if qty <= 0 {
			continue
		}
		to, units := hangarResort(b, s.hangarItem, s.Flag, s.StationID, qty)
		if units <= 0 || to == s.Flag {
			continue
		}
		if to == corpDivIndustry && s.Flag == corpDivSales && !s.Bulk() && !b.Parts[s.TypeID] {
			w := want{s.StationID, s.TypeID}
			short, _ := b.work(s.StationID, s.TypeID)
			if units = min(units, short-sent[w]); units <= 0 {
				continue
			}
			sent[w] += units
		}
		out = append(out, hangarMove{officeStack: s, To: to, Units: units})
	}
	return out
}

// sortHangars is one corporation's pass, at most limit stacks. Answers how many it refiled.
func (m *Mod) sortHangars(ctx context.Context, c *corpCEO, limit int) (int, error) {
	m.fileMarketFills(ctx, c)
	served := m.serveRequisitions(ctx, c)
	book, err := m.loadHangarBook(ctx, c.CorpID)
	if err != nil {
		return served, err
	}
	stacks, err := m.hangarStacks(ctx, c.CorpID)
	if err != nil {
		return served, err
	}
	moves := planHangarSort(book, stacks, m.hauledStock(ctx, c.CorpID), limit)
	moved := m.applyHangarMoves(ctx, c.CorpID, moves)
	m.stackHangars(ctx, c.CorpID, stacks, moves)
	if len(moved) > 0 {
		m.ceoLog(ctx, c, powerBusiness, "sort", 0, float64(len(moved)), "put %d stack(s) in their own hangars: %s",
			len(moved), hangarMoveWords(moved))
	}
	return served + len(moved), nil
}

// hangarMoveWords sums moves by where they went: "12 into Industry, 3 into Fleet Yard". Pure.
func hangarMoveWords(moves []hangarMove) string {
	n := map[int]int{}
	for _, mv := range moves {
		n[flagDiv(mv.To)]++
	}
	var parts []string
	for d := 1; d <= 7; d++ {
		if n[d] > 0 {
			parts = append(parts, fmt.Sprintf("%d into %s", n[d], hangarNames[d]))
		}
	}
	return strings.Join(parts, ", ")
}

// applyHangarMoves refiles stacks, whole ones a statement per destination. Answers the moves made.
func (m *Mod) applyHangarMoves(ctx context.Context, corpID int64, moves []hangarMove) []hangarMove {
	type leg struct{ from, to int64 }
	whole := map[leg][]hangarMove{}
	var done []hangarMove
	for _, mv := range moves {
		if mv.Units >= mv.Qty {
			k := leg{mv.Flag, mv.To}
			whole[k] = append(whole[k], mv)
			continue
		}
		if n, err := m.moveUnits(ctx, corpID, mv.OfficeID, mv.Flag, mv.TypeID, mv.Units, mv.OfficeID, mv.To, corpID); err != nil {
			rlogf("rolebots: hangar sort corp %d type %d: %v", corpID, mv.TypeID, err)
		} else if n > 0 {
			done = append(done, mv)
		}
	}
	legs := make([]leg, 0, len(whole))
	for k := range whole {
		legs = append(legs, k)
	}
	sort.Slice(legs, func(i, j int) bool {
		return legs[i].from < legs[j].from || legs[i].from == legs[j].from && legs[i].to < legs[j].to
	})
	for _, k := range legs {
		list := whole[k]
		args := []any{k.to, corpID, k.from}
		for _, mv := range list {
			args = append(args, mv.ItemID)
		}
		// The old flag is checked again: a stack somebody took meanwhile is theirs.
		if _, err := m.db.ExecContext(ctx, `
			UPDATE entity SET flag = ? WHERE ownerID = ? AND flag = ? AND itemID IN (`+placeholders(len(list))+`)`,
			args...); err != nil {
			rlogf("rolebots: hangar sort corp %d: %v", corpID, err)
			continue
		}
		done = append(done, list...)
	}
	return done
}

// stackHangars merges split stacks where there is something to merge: two loose stacks of one type
// in one division, counting what just moved.
func (m *Mod) stackHangars(ctx context.Context, corpID int64, stacks []officeStack, moves []hangarMove) {
	at := map[int64]int64{}
	for _, mv := range moves {
		if mv.Units >= mv.Qty {
			at[mv.ItemID] = mv.To
		}
	}
	type shelf struct{ office, flag int64 }
	seen := map[divisionHold]bool{}
	dirty := map[shelf]bool{}
	for _, s := range stacks {
		if s.Singleton {
			continue
		}
		f := s.Flag
		if to, ok := at[s.ItemID]; ok {
			f = to
		}
		k := divisionHold{s.OfficeID, f, s.TypeID}
		if seen[k] {
			dirty[shelf{s.OfficeID, f}] = true
		}
		seen[k] = true
	}
	for s := range dirty {
		if _, err := evedb.StackAllItems(ctx, m.db, corpID, s.office, s.flag); err != nil {
			rlogf("rolebots: stacking corp %d office %d: %v", corpID, s.office, err)
		}
	}
}

// fileMarketFills books what the corporation's bids have bought and files it out of Sales: a
// requisition's goods to the hangar it named, the buyback's to Industry.
func (m *Mod) fileMarketFills(ctx context.Context, c *corpCEO) {
	if reqs, err := m.queryReqs(ctx, `WHERE corporationID = ? AND status = 'bidding'`, c.CorpID); err == nil {
		for i := range reqs {
			m.sweepReqBid(ctx, c, &reqs[i])
		}
	}
	m.sweepCorpBids(ctx, c)
}

// serveRequisitions fills open requisitions from goods already lying in Sales, so nothing is sold
// from one shelf while it is being bought for another. Answers how many lines it helped.
func (m *Mod) serveRequisitions(ctx context.Context, c *corpCEO) int {
	reqs, err := m.queryReqs(ctx, `
		WHERE corporationID = ? AND status = 'open' AND requester <> ? AND destFlag <> ? AND qtyDone < qty
		ORDER BY deadline, reqID`, c.CorpID, reqTrade, corpDivSales)
	if err != nil || len(reqs) == 0 {
		return 0
	}
	served := 0
	for i := range reqs {
		r := &reqs[i]
		office := m.officeAt(ctx, c.CorpID, r.DestStationID)
		if office == 0 || ctx.Err() != nil {
			continue
		}
		n, err := m.moveUnits(ctx, c.CorpID, office, corpDivSales, r.TypeID, r.left(), office, r.DestFlag, c.CorpID)
		if err != nil || n <= 0 {
			continue
		}
		served++
		r.QtyDone += n
		_, _ = m.db.ExecContext(ctx, `
			UPDATE rolebot_corp_requisition SET qtyDone = qtyDone + ?, progressAt = ? WHERE reqID = ?`,
			n, clock.Unix(), r.ReqID)
		m.ceoLog(ctx, c, powerBusiness, "serve", r.TypeID, 0, "gave %d× %s from Sales to %s, which had asked for it",
			n, m.typeNameOr(ctx, r.TypeID), armLabel(reqRequesterArm(*r)))
		if r.left() <= 0 {
			m.closeReq(ctx, r, "done", "from our own stock")
		}
	}
	return served
}

// unfiledFills is what the corporation's bids bought since they were last swept, by (station,
// type): it stands in Sales but is not for sale.
func (m *Mod) unfiledFills(ctx context.Context, corpID int64) map[[2]int64]int64 {
	out := map[[2]int64]int64{}
	rows, err := m.db.QueryContext(ctx, `
		SELECT r.stationID, r.typeID, SUM(GREATEST(r.volSeen - o.volRemaining, 0))
		  FROM rolebot_corp_orders r JOIN market_orders o ON o.orderID = r.orderID
		 WHERE r.corporationID = ? AND r.bid <> 0 AND r.volSeen > o.volRemaining
		 GROUP BY r.stationID, r.typeID`, corpID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st, t, n int64
		if rows.Scan(&st, &t, &n) == nil {
			out[[2]int64{st, t}] = n
		}
	}
	return out
}

// stageForSale moves qty of a type from an office's Industry hangar to Sales, where the market
// sells from, and answers the stack to sell there: the one holding at least qty.
func (m *Mod) stageForSale(ctx context.Context, corpID, officeID, typeID, qty int64) (int64, error) {
	n, err := m.moveUnits(ctx, corpID, officeID, corpDivIndustry, typeID, qty, officeID, corpDivSales, corpID)
	if err != nil || n < qty {
		if n > 0 {
			m.unstage(ctx, corpID, officeID, typeID, n)
		}
		return 0, err
	}
	var id int64
	err = m.db.QueryRowContext(ctx, `
		SELECT itemID FROM entity
		 WHERE ownerID = ? AND locationID = ? AND flag = ? AND typeID = ? AND singleton = 0 AND quantity >= ?
		 ORDER BY quantity DESC, itemID LIMIT 1`, corpID, officeID, corpDivSales, typeID, qty).Scan(&id)
	if err != nil {
		m.unstage(ctx, corpID, officeID, typeID, n)
		return 0, nil
	}
	return id, nil
}

// unstage returns goods the market would not take from Sales to Industry.
func (m *Mod) unstage(ctx context.Context, corpID, officeID, typeID, qty int64) {
	if _, err := m.moveUnits(ctx, corpID, officeID, corpDivSales, typeID, qty, officeID, corpDivIndustry, corpID); err != nil {
		rlogf("rolebots: corp %d: returning %d of type %d to Industry: %v", corpID, qty, typeID, err)
	}
}
