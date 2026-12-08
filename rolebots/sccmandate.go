//go:build scc

package rolebots

// Corporations as investors. A trade corporation (tagged trade, retail or hauling) puts
// part of its free capital into other corporations' stock. Its CEO reviews the board on
// the think, as a pilot does at a desk, with the CEO's own investor profile, and writes
// what it wants into mandates: orders for its exchange office (corpexchangeoffice.go).
// A human chair writes them itself on its Finance page (corpfinance_igb.go). A bot in
// the Finance department takes the mandates (sccMandateDue), flies to the office's Stock
// Exchange (sccdesk.go) and places them there in the corporation's name, at that desk's
// fee. Sales trades goods, never the corporation's stock. A mandate not placed within
// sccMandateDeadlineSec lapses.

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	evedb "gurimoon/db"
)

const (
	// sccCorpInvestMaxFrac caps the share of a corporation's capital held in stocks.
	sccCorpInvestMaxFrac = 0.25
	// sccCorpInvestMinISK is the smallest buy worth sending a pilot for.
	sccCorpInvestMinISK = 5_000_000.0
	// sccMandateDeadlineSec is how long a mandate waits to be placed.
	sccMandateDeadlineSec = 2 * 86400
	// sccMandateTakenSec is how long a pilot may hold mandates before another may take them.
	sccMandateTakenSec = 86400
	// sccMandateKeepSec is how long closed mandates are kept for the CEO pages.
	sccMandateKeepSec = 30 * 86400
	// sccCommitKind is the rolebot_corp_commit refKind of a buy mandate's ISK.
	sccCommitKind = "scc"

	settingSCCCorpLedgerCursor = "rolebots.scc.corpLedgerCursor"
)

var (
	// sccCorpReviewAt holds when each investing corporation last reviewed. In memory only.
	sccCorpReviewAt sync.Map // corpID → unix

	sccMandatesPosted atomic.Int64
	sccMandatesPlaced atomic.Int64
	sccMandatesLapsed atomic.Int64
)

func init() {
	registerCorpForget("sccCorpReviewAt", func(id int64) { sccCorpReviewAt.Delete(id) })
}

// sccMandate is one rolebot_scc_mandate row: an order (or a cancel, CancelOrderID set) a
// corporation wants placed at its exchange office.
type sccMandate struct {
	ID, CorpID, StationID, TargetCorpID int64
	IsBuy                               bool
	Qty                                 int64
	Price                               float64
	ExpiryDays                          int
	CancelOrderID                       int64
	CharID                              int64
}

const sccMandateCols = `mandateID, corpID, stationID, targetCorpID, isBuy, qty, price, expiryDays, cancelOrderID, charID`

func scanSCCMandate(row interface{ Scan(...any) error }) (sccMandate, error) {
	var md sccMandate
	err := row.Scan(&md.ID, &md.CorpID, &md.StationID, &md.TargetCorpID, &md.IsBuy, &md.Qty, &md.Price,
		&md.ExpiryDays, &md.CancelOrderID, &md.CharID)
	return md, err
}

// sccMandateTable creates the mandate table (startSCCBots).
func (m *Mod) sccMandateTable(ctx context.Context) {
	if _, err := m.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rolebot_scc_mandate (
		mandateID     BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
		corpID        BIGINT NOT NULL,
		stationID     BIGINT NOT NULL,
		targetCorpID  BIGINT NOT NULL,
		isBuy         TINYINT NOT NULL DEFAULT 0,
		qty           BIGINT NOT NULL DEFAULT 0,
		price         DOUBLE NOT NULL DEFAULT 0,
		expiryDays    INT NOT NULL DEFAULT 0,
		cancelOrderID BIGINT NOT NULL DEFAULT 0,
		status        VARCHAR(8) NOT NULL DEFAULT 'open',
		charID        BIGINT NOT NULL DEFAULT 0,
		postedAt      BIGINT NOT NULL,
		takenAt       BIGINT NOT NULL DEFAULT 0,
		deadline      BIGINT NOT NULL,
		closedAt      BIGINT NOT NULL DEFAULT 0,
		note          VARCHAR(255) NOT NULL DEFAULT '',
		KEY corp_status (corpID, status),
		KEY char_status (charID, status)
	) ENGINE=InnoDB`); err != nil {
		rlogf("rolebots: scc mandate table: %v", err)
	}
}

// ── the CEO ──────────────────────────────────────────────────────────────────

// sccCorpInvestFrac is the share of its capital a corporation keeps in stocks: half
// what its CEO would keep as a pilot, capped. Pure.
func sccCorpInvestFrac(ceoStockFrac float64) float64 {
	return math.Max(0, math.Min(sccCorpInvestMaxFrac, 0.5*ceoStockFrac))
}

// sccCorpBudget is what a corporation may put into stocks now: its target share of
// free capital plus portfolio, less the portfolio it already holds. Pure.
func sccCorpBudget(frac, free, portfolio float64) float64 {
	return math.Max(0, frac*(free+portfolio)-portfolio)
}

// sccMandatesPending counts a corporation's mandates not yet placed or lapsed.
func (m *Mod) sccMandatesPending(ctx context.Context, corpID int64) int {
	var n int
	_ = m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rolebot_scc_mandate
		WHERE corpID = ? AND status IN ('open', 'taken')`, corpID).Scan(&n)
	return n
}

// sccCorpInvest is a trade corporation's portfolio review on the CEO's think: what to buy,
// sell or take off the book, written as mandates for its exchange office.
func (m *Mod) sccCorpInvest(ctx context.Context, c *corpCEO, ch Charter) {
	if c == nil || c.Paused || c.PowersOff[powerShares] || !tradeDeskTagged(ch.Tags) || !m.sccBotsOn(ctx) {
		return
	}
	office := m.corpExchangeOffice(ctx, c.CorpID)
	if office == 0 || m.sccMandatesPending(ctx, c.CorpID) > 0 {
		return
	}
	traits, _ := getTraits(ctx, m.db, c.CharID)
	inv := sccInvestorFor(traits)
	now := clock.Unix()
	if v, ok := sccCorpReviewAt.Load(c.CorpID); ok && float64(now-v.(int64)) < inv.ReviewHours*3600 {
		return
	}
	sccCorpReviewAt.Store(c.CorpID, now)
	board := m.sccBoard(ctx)
	if len(board) == 0 {
		return
	}
	free, _, err := m.corpFreeCapital(ctx, c.CorpID, ch)
	if err != nil {
		return
	}
	holdings, _ := evedb.SCCHoldings(ctx, m.db, c.CorpID)
	var port float64
	held := map[int64]int64{}
	for _, h := range holdings {
		port += float64(h.Free+h.Escrowed) * h.LastPrice
		held[h.CorpID] = h.Free
	}
	budget := sccCorpBudget(sccCorpInvestFrac(inv.StockFrac), free, port)
	rules := m.sccRules(ctx)
	rate := evedb.SCCDeskOperator(ctx, m.db, c.CharID, office, rules.BrokerFee).Rate

	// Its open orders in other stocks; the treasury's own orders are sccTreasury's.
	var open []evedb.SCCOrderRow
	all, _ := evedb.ListShareOrders(ctx, m.db, 0, c.CorpID)
	for _, o := range all {
		if o.CorpID != c.CorpID {
			open = append(open, o)
		}
	}
	st := sccBoardStatsOf(board, evedb.SCCNow())
	avg := map[int64]float64{}
	if pos, _ := evedb.SCCPositions(ctx, m.db, c.CorpID); len(pos) > 0 {
		for _, p := range pos {
			if p.Shares > 0 {
				avg[p.CorpID] = p.Cost / float64(p.Shares)
			}
		}
	}
	byID := map[int64]evedb.SCCBoardRow{}
	for _, r := range board {
		byID[r.CorpID] = r
	}
	heldIDs := make([]int64, 0, len(held))
	for id := range held {
		heldIDs = append(heldIDs, id)
	}
	cands := sccCandidates(c.CorpID, heldIDs, st.Inputs, st.Sectors,
		[2]float64{sccRoll(c.CorpID, now), sccRoll(c.CorpID, now+1)})
	recent := m.sccBoughtSince(ctx, c.CorpID, now-sccMinHoldSec)

	var lines []string
	var committed float64
	placed := 0
	post := func(md sccMandate, what string) {
		if _, err := m.sccPostMandate(ctx, md, rate); err == nil {
			lines = append(lines, what)
			if md.IsBuy && md.CancelOrderID == 0 {
				committed += float64(md.Qty) * md.Price
			}
		}
	}
	for _, id := range cands {
		row, ok := byID[id]
		if id == c.CorpID || !ok {
			continue // its own stock is the treasury's
		}
		if placed >= sccMaxPlacements {
			break
		}
		view := m.sccViewOf(ctx, c.CorpID, c.CorpID, inv, row, st, held[id], avg[id])
		in, ok := sccReview(inv, view, budget, free)
		if !ok {
			// A bid left from an earlier opinion comes down with the opinion.
			for _, o := range open {
				if o.CorpID == id && o.IsBuy {
					post(sccMandate{CorpID: c.CorpID, StationID: office, TargetCorpID: id, CancelOrderID: o.OrderID},
						fmt.Sprintf("withdraw its bid for [%s]", row.Ticker))
				}
			}
			continue
		}
		if !in.IsBuy && recent[id] {
			continue
		}
		keep := false
		for _, o := range open {
			if o.CorpID == id && o.IsBuy == in.IsBuy {
				if !sccShouldReplace(o.Price, in.Price) {
					keep = true
				} else {
					post(sccMandate{CorpID: c.CorpID, StationID: office, TargetCorpID: id, CancelOrderID: o.OrderID},
						fmt.Sprintf("withdraw its order for [%s] at %s", row.Ticker, iskString(o.Price)))
				}
			}
		}
		if keep {
			continue
		}
		if in.IsBuy {
			px := in.Price
			if px <= 0 {
				px = view.Band.MarketPrice(true)
			}
			if px <= 0 {
				continue
			}
			in.Qty = min(in.Qty, int64((budget-committed)/(px*(1+rate))))
			if float64(in.Qty)*px < sccCorpInvestMinISK {
				continue
			}
			in.Price = px
		} else {
			in.Qty = min(in.Qty, held[id])
			if in.Qty <= 0 {
				continue
			}
		}
		side := "sell"
		if in.IsBuy {
			side = "buy"
		}
		post(sccMandate{CorpID: c.CorpID, StationID: office, TargetCorpID: id, IsBuy: in.IsBuy, Qty: in.Qty,
			Price: in.Price, ExpiryDays: in.ExpiryDays},
			fmt.Sprintf("%s %d [%s] at %s", side, in.Qty, row.Ticker, iskString(in.Price)))
		placed++
	}
	if len(lines) == 0 {
		return
	}
	m.ceoLog(ctx, c, powerShares, "sccinvest", office, committed,
		"sent orders for the Stock Exchange at %s, to be placed by a trader: %s",
		stationNameOf(ctx, m, office), strings.Join(lines, "; "))
}

// sccPostMandate writes a mandate, and for a buy promises its ISK (rolebot_corp_commit), so
// the corporation's other desks do not spend it first.
func (m *Mod) sccPostMandate(ctx context.Context, md sccMandate, rate float64) (int64, error) {
	now := clock.Unix()
	res, err := m.db.ExecContext(ctx, `INSERT INTO rolebot_scc_mandate
		(corpID, stationID, targetCorpID, isBuy, qty, price, expiryDays, cancelOrderID, postedAt, deadline)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, md.CorpID, md.StationID, md.TargetCorpID, md.IsBuy, md.Qty,
		md.Price, md.ExpiryDays, md.CancelOrderID, now, now+sccMandateDeadlineSec)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if md.IsBuy && md.CancelOrderID == 0 {
		_ = m.openCommit(ctx, md.CorpID, sccCommitKind, id, float64(md.Qty)*md.Price*(1+rate))
	}
	sccMandatesPosted.Add(1)
	return id, nil
}

// ── the member ───────────────────────────────────────────────────────────────

// sccTakenMandate is the first mandate a pilot holds.
func (m *Mod) sccTakenMandate(ctx context.Context, charID int64) (sccMandate, bool) {
	md, err := scanSCCMandate(m.db.QueryRowContext(ctx, `SELECT `+sccMandateCols+` FROM rolebot_scc_mandate
		WHERE charID = ? AND status = 'taken' ORDER BY mandateID LIMIT 1`, charID))
	return md, err == nil
}

// sccMandateHere is whether the pilot carries mandates for this station.
func (m *Mod) sccMandateHere(ctx context.Context, charID, stationID int64) bool {
	var n int
	_ = m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rolebot_scc_mandate
		WHERE charID = ? AND status = 'taken' AND stationID = ?`, charID, stationID).Scan(&n)
	return n > 0
}

// sccReleaseMandates hands a pilot's mandates back to the corporation.
func (m *Mod) sccReleaseMandates(ctx context.Context, charID int64) {
	_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_scc_mandate SET status = 'open', charID = 0, takenAt = 0
		WHERE charID = ? AND status = 'taken'`, charID)
}

// sccMandateFor is the mandate a Finance pilot carries: one it holds, or its corporation's
// open mandates, all taken at once, since they are for one office.
func (m *Mod) sccMandateFor(ctx context.Context, b *botRun) (sccMandate, bool) {
	if md, ok := m.sccTakenMandate(ctx, b.CharID); ok {
		if md.CorpID == b.CorpID && sccMandateCarrier(b.CharID, b.CorpID) {
			return md, true
		}
		m.sccReleaseMandates(ctx, b.CharID) // it left the corporation, or Finance
		return sccMandate{}, false
	}
	if !sccMandateCarrier(b.CharID, b.CorpID) {
		return sccMandate{}, false
	}
	if b.CorpID == 0 {
		return sccMandate{}, false
	}
	now := clock.Unix()
	var n int
	_ = m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rolebot_scc_mandate
		WHERE corpID = ? AND status = 'open' AND deadline > ?`, b.CorpID, now).Scan(&n)
	if n == 0 {
		return sccMandate{}, false
	}
	res, err := m.db.ExecContext(ctx, `UPDATE rolebot_scc_mandate SET status = 'taken', charID = ?, takenAt = ?
		WHERE corpID = ? AND status = 'open' AND deadline > ?`, b.CharID, now, b.CorpID, now)
	if err != nil {
		return sccMandate{}, false
	}
	if k, _ := res.RowsAffected(); k == 0 {
		return sccMandate{}, false
	}
	md, ok := m.sccTakenMandate(ctx, b.CharID)
	if ok {
		m.logBot(b.CharID, logInfo, "corp", "took its corporation's orders for the Stock Exchange at %s",
			m.stationLabel(ctx, md.StationID))
	}
	return md, ok
}

// sccCloseMandate ends a mandate and releases whatever ISK it still promised.
func (m *Mod) sccCloseMandate(ctx context.Context, id int64, status, note string) {
	_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_scc_mandate SET status = ?, closedAt = ?, note = ?
		WHERE mandateID = ?`, status, clock.Unix(), truncate(note, 255), id)
	m.closeCommit(ctx, sccCommitKind, id)
	switch status {
	case "done":
		sccMandatesPlaced.Add(1)
	case "lapsed":
		sccMandatesLapsed.Add(1)
	}
}

// sccRunMandate places the corporation's orders a pilot carries for the desk it stands at,
// in the corporation's name and at this desk's fee (the pilot's standing sets it).
func (m *Mod) sccRunMandate(ctx context.Context, b *botRun, desk evedb.SCCOperator) {
	rows, err := m.db.QueryContext(ctx, `SELECT `+sccMandateCols+` FROM rolebot_scc_mandate
		WHERE charID = ? AND status = 'taken' AND stationID = ? ORDER BY mandateID`, b.CharID, b.StationID)
	if err != nil {
		return
	}
	var mds []sccMandate
	for rows.Next() {
		if md, err := scanSCCMandate(rows); err == nil {
			mds = append(mds, md)
		}
	}
	rows.Close()
	if len(mds) == 0 {
		return
	}
	corpID := mds[0].CorpID
	if b.CorpID != corpID {
		m.sccReleaseMandates(ctx, b.CharID)
		return
	}
	var office int
	_ = m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM crpoffices WHERE corporationID = ? AND stationID = ?`,
		corpID, b.StationID).Scan(&office)
	rules := m.sccRules(ctx)
	var lines []string
	for _, md := range mds {
		if office == 0 {
			m.sccCloseMandate(ctx, md.ID, "lapsed", "the corporation no longer has an office here")
			continue
		}
		ticker := sccTickerOf(ctx, m, md.TargetCorpID)
		if md.CancelOrderID != 0 {
			_, err := evedb.CancelShareOrder(ctx, m.db, md.CancelOrderID, corpID)
			note := "withdrawn"
			if err != nil {
				note = err.Error()
			}
			m.sccCloseMandate(ctx, md.ID, "done", note)
			lines = append(lines, fmt.Sprintf("withdrew an order for [%s]", ticker))
			continue
		}
		l, has, err := evedb.GetSCCListing(ctx, m.db, md.TargetCorpID)
		if err != nil || !has || l.Status != evedb.SCCListingListed {
			m.sccCloseMandate(ctx, md.ID, "lapsed", "no longer listed")
			continue
		}
		// The CEO priced it on the think; the band may have moved since.
		price := md.Price
		if price > 0 {
			price = sccClampBand(price, evedb.SCCPriceBand(l.Reference(), rules.BandPct))
		}
		qty := md.Qty
		if !md.IsBuy {
			qty = min(qty, evedb.ShareHolding(ctx, m.db, corpID, md.TargetCorpID))
			if qty <= 0 {
				m.sccCloseMandate(ctx, md.ID, "lapsed", "no shares left to sell")
				continue
			}
		}
		res, err := evedb.PlaceShareOrder(ctx, m.db, rules.SCCConfig, evedb.SCCPlaceRequest{CorpID: md.TargetCorpID,
			OwnerID: corpID, IsBuy: md.IsBuy, Qty: qty, Price: price, ExpiryDays: md.ExpiryDays,
			Source: evedb.SCCSourceBot, FeeBy: desk.CorpID, FeeRate: desk.Rate})
		if err != nil {
			m.sccCloseMandate(ctx, md.ID, "lapsed", err.Error())
			continue
		}
		sccBotOrders.Add(1)
		m.sccCloseMandate(ctx, md.ID, "done", fmt.Sprintf("%d filled", res.FilledQty()))
		side := "sold"
		if md.IsBuy {
			side = "bought"
		}
		lines = append(lines, fmt.Sprintf("%s %d of %d [%s] at %s", side, res.FilledQty(), qty, ticker, iskString(price)))
	}
	if len(lines) == 0 {
		return
	}
	what := strings.Join(lines, "; ")
	m.logBot(b.CharID, logInfo, "corp", "placed its corporation's orders at the Stock Exchange (%.2f%% fee): %s",
		desk.Rate*100, what)
	if c := m.deskCEOFor(ctx, corpID, armFinance); c != nil {
		actx := withStaffActor(ctx, staffActor{CharID: b.CharID, Name: m.charNameOr(ctx, b.CharID), Office: "Finance"})
		m.ceoLog(actx, c, powerShares, "sccmandate", b.CharID, 0, "placed the corporation's orders at %s: %s",
			stationNameOf(ctx, m, b.StationID), what)
	}
}

// sccTickerOf is a listing's ticker from the board memo, or its corporation's ID.
func sccTickerOf(ctx context.Context, m *Mod, corpID int64) string {
	if r, ok := m.sccListed(ctx, corpID); ok {
		return r.Ticker
	}
	return fmt.Sprint(corpID)
}

// ── upkeep ───────────────────────────────────────────────────────────────────

// sccMandateSweep lapses mandates past their deadline, frees those a pilot has sat on or
// can no longer place, and drops old closed rows. It runs on the maker pass.
func (m *Mod) sccMandateSweep(ctx context.Context) {
	now := clock.Unix()
	rows, err := m.db.QueryContext(ctx, `SELECT mandateID FROM rolebot_scc_mandate
		WHERE status IN ('open', 'taken') AND deadline <= ?`, now)
	if err == nil {
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			m.sccCloseMandate(ctx, id, "lapsed", "no trader placed it in time")
		}
	}
	// A carrier that left the corporation or its Finance department hands them back too: orders a
	// trader took before Finance carried them are not placed by it.
	_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_scc_mandate md JOIN character_ c ON c.characterID = md.charID
		SET md.status = 'open', md.charID = 0, md.takenAt = 0
		WHERE md.status = 'taken' AND (c.corporationID <> md.corpID OR md.takenAt < ?
		  OR NOT EXISTS (SELECT 1 FROM rolebot_corp_arm_members a
		                  WHERE a.characterID = md.charID AND a.corporationID = md.corpID AND a.arm = ?))`,
		now-sccMandateTakenSec, string(armFinance))
	_, _ = m.db.ExecContext(ctx, `DELETE FROM rolebot_scc_mandate WHERE closedAt > 0 AND closedAt < ?`,
		now-sccMandateKeepSec)
}

// sccBookCorpFills writes an investing corporation's fills in other stocks into its books
// (lineInvest), from a cursor over sccTrades. It runs on the maker pass.
func (m *Mod) sccBookCorpFills(ctx context.Context) {
	var cursor int64
	v, ok, err := evedb.GetServerSetting(ctx, m.db, settingSCCCorpLedgerCursor)
	if err != nil {
		return
	}
	if !ok || strings.TrimSpace(v) == "" {
		// The first pass starts at the tape's end: fills before the books existed stay unbooked.
		_ = m.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(tradeID), 0) FROM sccTrades`).Scan(&cursor)
		_ = evedb.SetServerSetting(ctx, m.db, settingSCCCorpLedgerCursor, fmt.Sprint(cursor))
		return
	}
	fmt.Sscan(v, &cursor)
	investors := map[int64]bool{}
	if ids, err := int64Column(ctx, m, `SELECT DISTINCT corpID FROM rolebot_scc_mandate`); err == nil {
		for _, id := range ids {
			investors[id] = true
		}
	}
	rows, err := m.db.QueryContext(ctx, `SELECT tradeID, corpID, buyerID, sellerID, qty, price, tax FROM sccTrades
		WHERE tradeID > ? AND isTreasury = 0 ORDER BY tradeID LIMIT 500`, cursor)
	if err != nil {
		return
	}
	type fill struct {
		id, corp, buyer, seller, qty int64
		price, tax                   float64
	}
	var fills []fill
	for rows.Next() {
		var f fill
		if rows.Scan(&f.id, &f.corp, &f.buyer, &f.seller, &f.qty, &f.price, &f.tax) == nil {
			fills = append(fills, f)
		}
	}
	rows.Close()
	for _, f := range fills {
		cursor = f.id
		gross := float64(f.qty) * f.price
		ticker := sccTickerOf(ctx, m, f.corp)
		if investors[f.buyer] {
			m.corpBook(ctx, f.buyer, lineInvest, -gross, f.seller,
				fmt.Sprintf("bought %d [%s] on the SCC Exchange", f.qty, ticker))
		}
		if investors[f.seller] {
			m.corpBook(ctx, f.seller, lineInvest, gross-f.tax, f.buyer,
				fmt.Sprintf("sold %d [%s] on the SCC Exchange", f.qty, ticker))
		}
	}
	if len(fills) > 0 {
		_ = evedb.SetServerSetting(ctx, m.db, settingSCCCorpLedgerCursor, fmt.Sprint(cursor))
	}
}

// sccPortfolioNAV is what a corporation holds in other corporations' stock at the last
// price, with the ISK its open bids hold in escrow (corpNAV).
func (m *Mod) sccPortfolioNAV(ctx context.Context, corpID int64) float64 {
	var v float64
	if hs, err := evedb.SCCHoldings(ctx, m.db, corpID); err == nil {
		for _, h := range hs {
			v += float64(h.Free+h.Escrowed) * h.LastPrice
		}
	}
	if ords, err := evedb.ListShareOrders(ctx, m.db, 0, corpID); err == nil {
		for _, o := range ords {
			if o.CorpID != corpID && o.IsBuy {
				v += o.EscrowISK
			}
		}
	}
	return v
}
