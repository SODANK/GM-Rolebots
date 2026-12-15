package rolebots

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sync"

	evedb "gurimoon/db"
)

// The Sales shelf: one pass over hangar 1.
//
// The corporation sells only out of Sales (corphangarlayout.go), and this is the one pass that does
// it, apart from raw material, which the ore desk stages and lists itself (ceoListCorpStock), and
// tower goo at a staging station (listTowerGoods). What a lot is decides how it is priced:
//
//   - trade: what the Trade desk bought to resell, over what the run cost it (corptrade.go);
//   - product: what the corporation built, and hulls, at what the region trades them for and never
//     under cost (corptraderef.go);
//   - loot: the rest, what members handed in, at the hunter's own ask (lootAskPrice).
//
// Nothing somebody else is waiting for is listed: the sorter has been over the shelf first
// (corphangarsort.go), and what a planned kit, an open haul or an unfiled purchase still claims is
// held back here. Loot too cheap for a listing that nobody bids a fair price for is set aside to
// be reprocessed (corpMeltChore).

const (
	corpOrderStock   = "stock"
	corpOrderProduct = "product"
	corpOrderSpoils  = "spoils" // loot
	// corpOrderStore is the company store's order kind from earlier builds: only read, for
	// the store orders still on the books (they are left to fill or expire).
	corpOrderStore = "store"

	// salesListPerKind bounds one pass's new listings of each kind.
	salesListPerKind   = 6
	salesListDays      = 30
	spoilsListMinValue = 20000.0 // under this a loot listing is not worth a slot
	spoilsDumpMinFrac  = 0.6     // a bid this far under the ask is still a sale for a small lot
)

// armoryReserved is what the quartermaster holds back out of Sales for its planned kits, by typeID
// (corparmory.go). Nil until the Fleet Yard is stocking.
var armoryReserved = func(ctx context.Context, m *Mod, corpID int64) map[int64]int64 { return nil }

// salesLot is one stack in Sales that may be sold.
type salesLot struct {
	officeStack
	Kind string // corpOrderTrade, corpOrderProduct or corpOrderSpoils
}

// salesLotKind is what a lot is, "" for one this pass does not sell. Pure.
func salesLotKind(it hangarItem, trade, built bool) string {
	switch {
	case trade:
		return corpOrderTrade
	case it.Print() || it.Bulk():
		return ""
	case built || it.CatID == catShip || isTowerGood(it.GroupID):
		return corpOrderProduct
	}
	return corpOrderSpoils
}

// isTowerGood reports moon goo, reaction output and what is built of them at the first step.
func isTowerGood(groupID int64) bool {
	return groupID == moonMaterialGroup || groupID == intermediateGroup || groupID == compositeGroup
}

// salesLots is what stands in Sales free to sell: the biggest stack of each type at each station,
// less what is spoken for.
func (m *Mod) salesLots(ctx context.Context, corpID int64) ([]salesLot, error) {
	book, err := m.loadHangarBook(ctx, corpID)
	if err != nil {
		return nil, err
	}
	stacks, err := m.hangarStacks(ctx, corpID)
	if err != nil {
		return nil, err
	}
	built := map[int64]bool{}
	if ids, err := int64Column(ctx, m,
		`SELECT typeID FROM rolebot_corp_cost WHERE corporationID = ? AND units > 0`, corpID); err == nil {
		for _, id := range ids {
			built[id] = true
		}
	}
	kept := m.unfiledFills(ctx, corpID)
	for k, n := range m.peopleBought(ctx, corpID) {
		if !book.Trade[k] {
			kept[k] += n
		}
	}
	return pickSalesLots(book, stacks, built, m.hauledStock(ctx, corpID), kept,
		armoryReserved(ctx, m, corpID)), nil
}

// peopleBoughtDays is how long what a person bought stays off the corporation's own listings.
const peopleBoughtDays = 90

// peopleBought is what the corporation's human members bought lately, by (station, type). The core
// puts a purchase on the corporation's account in Sales, and the trade record does not say which
// account paid, so a person's every purchase counts: a ship the CEO just bought for the corporation
// must not go back on the market behind its back. What the chair had a bot bid for counts the same.
func (m *Mod) peopleBought(ctx context.Context, corpID int64) map[[2]int64]int64 {
	out := map[[2]int64]int64{}
	since := clock.Unix() - peopleBoughtDays*86400
	if _, human := humanChaired(corpID); human {
		rows, err := m.db.QueryContext(ctx, `
			SELECT payload FROM rolebot_corp_commands
			 WHERE corporationID = ? AND kind = ? AND status IN ('live', 'done') AND postedAt >= ?`, corpID, cmdKindBid, since)
		if err == nil {
			for rows.Next() {
				var s string
				if rows.Scan(&s) != nil {
					continue
				}
				if p, ok := (corpCommand{Kind: cmdKindBid, Payload: s}).board(); ok {
					out[[2]int64{p.StationID, p.TypeID}] += p.Qty
				}
			}
			rows.Close()
		}
	}
	people, err := int64Column(ctx, m, `
		SELECT characterID FROM character_
		 WHERE corporationID = ? AND characterID NOT IN (SELECT characterID FROM rolebot_characters)`, corpID)
	if err != nil || len(people) == 0 {
		return out
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT stationID, typeID, SUM(quantity) FROM market_transactions
		 WHERE characterID IN (`+placeholders(len(people))+`) AND transactionDateTime >= ? AND transactionType <> ?
		 GROUP BY stationID, typeID`,
		append(int64Args(people), evedb.UnixToWin32(since), mtSell)...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st, t, n int64
		if rows.Scan(&st, &t, &n) == nil {
			out[[2]int64{st, t}] += n
		}
	}
	return out
}

// pickSalesLots is salesLots over what was read. Pure but for the book.
func pickSalesLots(book *hangarBook, stacks []officeStack, built map[int64]bool,
	hauled map[divisionHold]int64, unfiled map[[2]int64]int64, kits map[int64]int64) []salesLot {
	var out []salesLot
	seen := map[[2]int64]bool{}
	for _, s := range stacks {
		key := [2]int64{s.StationID, s.TypeID}
		if s.Flag != corpDivSales || s.Singleton || seen[key] {
			continue
		}
		seen[key] = true
		kind := salesLotKind(s.hangarItem, book.Trade[key], built[s.TypeID])
		if kind == "" || book.Asked[key] != 0 {
			continue
		}
		if _, units := hangarResort(book, s.hangarItem, s.Flag, s.StationID, s.Qty); units > 0 {
			continue // the sorter's, on its next pass
		}
		s.Qty -= hauled[divisionHold{s.OfficeID, s.Flag, s.TypeID}] + unfiled[key]
		if kind != corpOrderTrade {
			s.Qty -= kits[s.TypeID]
		}
		if s.Qty > 0 {
			out = append(out, salesLot{s, kind})
		}
	}
	return out
}

// ceoListSales lists what stands in Sales, kinds naming which lots this caller sells.
func (m *Mod) ceoListSales(ctx context.Context, c *corpCEO, ch Charter, kinds ...string) error {
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = k != corpOrderSpoils || lootSalesOn.Load()
	}
	// Durables a counter elsewhere pulls harder for go there on the haul board first
	// (corpoutlet.go), so what is leaving the factory is off the shelf before it is priced.
	if want[corpOrderProduct] && c.Origin != ceoOriginHuman {
		if st, office := m.corpFactoryOffice(ctx, c.CorpID); office != 0 {
			m.ceoOutletHauls(ctx, c, st, office)
		}
	}
	lots, err := m.salesLots(ctx, c.CorpID)
	if err != nil {
		return err
	}
	if want[corpOrderSpoils] {
		meltLots.Delete(c.CorpID)
	}
	if len(lots) == 0 {
		return nil
	}
	ceo, err := m.loadRun(ctx, c.CharID)
	if err != nil || ceo == nil {
		return nil // a CEO that cannot be hydrated cannot price; try next think
	}
	staging := map[int64]bool{}
	if plans, err := m.corpTowerPlans(ctx, c.CorpID, true); err == nil {
		for _, p := range plans {
			staging[p.StagingStationID] = true
		}
	}
	listed := map[string]int{}
	var melt []meltLot
	for i, l := range lots {
		if ctx.Err() != nil {
			return nil
		}
		if !want[l.Kind] || (isTowerGood(l.GroupID) && staging[l.StationID]) {
			continue // another desk's, or the starbase desk's own
		}
		// No market at the station (a conquerable): nothing is listed there; the export legs carry
		// it home (corpoutlet.go exportFromNoMarket). Goo never lists in 0.0: it is exported too.
		if !evedb.StationHasService(ctx, m.db, l.StationID, evedb.ServiceMarket) ||
			(isTowerGood(l.GroupID) && m.systemSecurity(ctx, m.stationSystemID(ctx, l.StationID)) < 0) {
			continue
		}
		if listed[l.Kind] >= salesListPerKind {
			continue
		}
		// One order per commodity per station, as elsewhere in the module: there is no
		// quantity-modify on the wire and a twin order cannot be undone. The stock waits.
		var open int
		if err := m.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM rolebot_corp_orders
			 WHERE corporationID = ? AND stationID = ? AND typeID = ? AND bid = 0`,
			c.CorpID, l.StationID, l.TypeID).Scan(&open); err != nil || open > 0 {
			continue
		}
		placer := m.corpOrderPlacerFor(ctx, c.CorpID, c.CharID, l.Kind)
		if placer == 0 {
			addCorpOrderPressure(c.CorpID, len(lots)-i)
			break
		}
		price, note := m.salesPrice(ctx, c, ceo, ch, l)
		if price <= 0 {
			continue
		}
		intoBid := false
		if l.Kind == corpOrderSpoils && price*float64(l.Qty) < spoilsListMinValue {
			// Not worth a slot: a small lot goes into somebody else's bid when one pays a fair
			// share of the ask, and to the refinery otherwise.
			bp, n := m.outsideBidTake(ctx, c.CorpID, l.StationID, l.TypeID, l.Qty)
			if bp <= 0 || n <= 0 || bp < price*spoilsDumpMinFrac {
				melt = append(melt, meltLot{l.StationID, l.OfficeID, l.ItemID, l.TypeID, l.Qty})
				continue
			}
			price, l.Qty, intoBid = bp, n, true
		}
		ok, err := m.sellSalesLot(ctx, c, placer, l, price, note, intoBid)
		if err != nil {
			return err
		}
		if ok {
			listed[l.Kind]++
		}
	}
	if len(melt) > 0 {
		meltLots.Store(c.CorpID, &melt)
	}
	return nil
}

// salesPrice is what one unit of a lot is asked at, 0 for not now, with a note for the log.
func (m *Mod) salesPrice(ctx context.Context, c *corpCEO, ceo *botRun, ch Charter, l salesLot) (float64, string) {
	switch l.Kind {
	case corpOrderTrade:
		return m.tradeLotPrice(ctx, c, ceo, l)
	case corpOrderProduct:
		cost := m.corpUnitCost(ctx, c.CorpID, l.TypeID)
		// What the type has really traded for where it is listed, not the book's stale asks
		// (corptraderef.go).
		value := m.productTradeValue(ctx, l.TypeID, m.stationRegionID(ctx, l.StationID))
		price := corpListPrice(corpOrderProduct, cost, value, ch.StoreMarkup)
		// Priced for the market and never under the regional NPC band (npcanchor.go), since
		// TypeValueOf reads bot-dust asks.
		price, _ = liftToAnchor(price, m.askAnchor(ctx, l.StationID, l.TypeID), npcAnchorFrac(defaultTuning()))
		return price, ""
	}
	price, _ := m.anchoredAsk(ctx, ceo.Tune, l.StationID, l.TypeID, m.lootAskPrice(ctx, ceo, l.TypeID))
	return price, ""
}

// tradeLotPrice prices what the Trade desk's runs delivered, over what they cost landed.
func (m *Mod) tradeLotPrice(ctx context.Context, c *corpCEO, ceo *botRun, l salesLot) (float64, string) {
	minMargin := ceo.Tune.TradeFloorMarginFrac
	askMargin := math.Max(ceo.Tune.TradeMinMarginFrac, minMargin)
	var bid, ask sql.NullFloat64
	_ = m.db.QueryRowContext(ctx, `
		SELECT MAX(price) FROM market_orders
		 WHERE stationID = ? AND typeID = ? AND bid = 1 AND orderState = 1 AND volRemaining > 0`,
		l.StationID, l.TypeID).Scan(&bid)
	_ = m.db.QueryRowContext(ctx, `
		SELECT MIN(price) FROM market_orders
		 WHERE stationID = ? AND typeID = ? AND bid = 0 AND orderState = 1 AND volRemaining > 0 AND isCorp = 0`,
		l.StationID, l.TypeID).Scan(&ask)
	landed := m.tradeLandedCost(ctx, c.CorpID, l.StationID, l.TypeID)
	if landed <= 0 {
		landed = evedb.TypeValueOf(ctx, m.db, l.TypeID).Value
	}
	price := tradeListPrice(bid.Float64, ask.Float64, landed, minMargin)
	// At a factory that wants it (a supply run's shelf), priced off what its industrials would pay
	// otherwise (factorydemand.go).
	if alt := m.factoryAltAt(ctx, l.StationID, l.TypeID); alt > 0 {
		price = factoryListPrice(bid.Float64, ask.Float64, landed, alt, askMargin, minMargin)
	}
	return price, fmt.Sprintf(" (landed %s)", iskString(landed))
}

// sellSalesLot puts one lot on the market, books what sold on the spot and tracks the rest. ok is
// whether an order went up or filled.
func (m *Mod) sellSalesLot(ctx context.Context, c *corpCEO, placer int64, l salesLot, price float64,
	note string, intoBid bool) (bool, error) {
	name := m.typeNameOr(ctx, l.TypeID)
	days := int64(salesListDays)
	if l.Kind == corpOrderTrade {
		days = tradeDeskListDays
	}
	out, err := evedb.PlaceSellOrder(ctx, m.db, placer, l.StationID, l.TypeID, l.ItemID, price, l.Qty,
		-1 /*station*/, 1, days, true)
	if err != nil {
		return false, fmt.Errorf("list corp %s: %w", name, err)
	}
	if out.ErrorMsg != "" {
		m.logBot(c.CharID, logInfo, "ceo", "the market refused the corporation's %s listing: %s", name, out.ErrorMsg)
		return false, nil
	}
	power, verb, what := powerProduction, "list", ""
	switch l.Kind {
	case corpOrderTrade:
		power, verb, what = powerBusiness, "tradelist", " (trade desk)"
	case corpOrderSpoils:
		power, verb, what = powerBusiness, "spoils", " (loot)"
	}
	filled := 0.0
	for _, f := range out.Fills {
		filled += f.Price * float64(f.Quantity)
	}
	if filled > 0 {
		m.corpBook(ctx, c.CorpID, lineSales, filled, l.TypeID, fmt.Sprintf("%d× %s%s", out.FilledQty, name, what))
		m.creditSalesSeat(ctx, c.CorpID, placer, filled)
	}
	if out.RestingOrderID != 0 {
		if _, err := m.db.ExecContext(ctx, `
			INSERT INTO rolebot_corp_orders
				(orderID, corporationID, stationID, typeID, bid, price, volSeen, placedAt, kind, placedBy)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
			out.RestingOrderID, c.CorpID, l.StationID, l.TypeID, price, l.Qty-out.FilledQty,
			clock.Unix(), l.Kind, placer); err != nil {
			return true, err
		}
	}
	if intoBid {
		m.ceoLog(ctx, c, power, verb, l.TypeID, filled, "sold %d× %s%s into a bid at %s", out.FilledQty, name,
			what, m.stationLabel(ctx, l.StationID))
		return true, nil
	}
	if out.FilledQty > 0 {
		note += fmt.Sprintf(" (%d sold on the spot)", out.FilledQty)
	}
	m.ceoLog(ctx, c, power, verb, l.TypeID, price*float64(l.Qty), "listed %d× %s%s from Sales at %s for %s each%s",
		l.Qty, name, what, m.stationLabel(ctx, l.StationID), iskString(price), note)
	return true, nil
}

// ── loot nobody will buy ─────────────────────────────────────────────────────

// meltLot is a loot stack the lister set aside.
type meltLot struct{ StationID, OfficeID, ItemID, TypeID, Qty int64 }

// meltLots is what each corporation's last listing pass set aside, corpID to *[]meltLot (a pointer, so
// two bots can race for it with CompareAndSwap). Memory
// only: the next pass works it out again.
var meltLots sync.Map

func init() { registerCorpForget("meltlots", func(id int64) { meltLots.Delete(id) }) }

// meltPerChore bounds one visit's reprocessing.
const meltPerChore = 12

// corpMeltChore reprocesses cheap loot into minerals for Industry, at any office with a refinery
// where a bot of Sales or Industry happens to be docked. It costs the pilot no travel.
func (m *Mod) corpMeltChore(ctx context.Context, b *botRun) {
	if b == nil || b.CorpID == 0 || b.StationID == 0 {
		return
	}
	v, ok := meltLots.Load(b.CorpID)
	if !ok || !m.meltsLoot(ctx, b.CorpID) {
		return
	}
	if seat, ok := armOf(b.CharID, b.CorpID); !ok || (seat.Arm != armSales && seat.Arm != armIndustry) {
		return
	}
	var here, rest []meltLot
	for _, l := range *v.(*[]meltLot) {
		if l.StationID == b.StationID && len(here) < meltPerChore {
			here = append(here, l)
		} else {
			rest = append(rest, l)
		}
	}
	if len(here) == 0 ||
		(!m.stationOffers(ctx, b.StationID, serviceReprocessing) && !m.stationOffers(ctx, b.StationID, serviceRefinery)) {
		return
	}
	// Claimed before it is worked: a second bot docked here finds what is left.
	if !meltLots.CompareAndSwap(b.CorpID, v, &rest) {
		return
	}
	c := m.deskCEO(ctx, b.CorpID)
	if c == nil {
		return
	}
	stacks, out := 0, map[int64]int64{}
	for _, l := range here {
		// Still the same loose stack in Sales, or somebody has found a use for it.
		var qty int64
		if m.db.QueryRowContext(ctx, `
			SELECT quantity FROM entity WHERE itemID = ? AND ownerID = ? AND locationID = ? AND flag = ? AND singleton = 0`,
			l.ItemID, b.CorpID, l.OfficeID, corpDivSales).Scan(&qty); qty != l.Qty {
			continue
		}
		yield := m.refineHandAt(ctx, b, b.StationID, m.hangarItemOf(ctx, l.TypeID, false).GroupID).Net()
		if yield <= 0 {
			continue
		}
		got, used, err := evedb.RefineCorpStack(ctx, m.db, b.CorpID, l.OfficeID, corpDivSales, l.ItemID, yield)
		if err != nil {
			m.logBot(b.CharID, logError, "corp", "reprocessing the corporation's %s: %v", m.typeNameOr(ctx, l.TypeID), err)
			continue
		}
		if used <= 0 {
			continue
		}
		stacks++
		for t, n := range got {
			if _, err := m.moveUnits(ctx, b.CorpID, l.OfficeID, corpDivSales, t, n, l.OfficeID, corpDivIndustry, b.CorpID); err != nil {
				rlogf("rolebots: corp %d: filing reprocessed %d: %v", b.CorpID, t, err)
			}
			out[t] += n
		}
	}
	if stacks == 0 {
		return
	}
	units := int64(0)
	for _, n := range out {
		units += n
	}
	m.ceoLog(ctx, c, powerBusiness, "melt", b.CharID, 0,
		"%s reprocessed %d stack(s) of loot not worth a listing into %d units of material for Industry",
		m.charNameOr(ctx, b.CharID), stacks, units)
}

// salesSpokenFor is the types in Sales at a station no outlet haul may carry off: what the Trade
// desk bought to sell there, what a requisition wants, what the planned kits are to be built from.
func (m *Mod) salesSpokenFor(ctx context.Context, corpID, stationID int64) map[int64]bool {
	out := map[int64]bool{}
	book, err := m.loadHangarBook(ctx, corpID)
	if err != nil {
		return out
	}
	for k := range book.Trade {
		if k[0] == stationID {
			out[k[1]] = true
		}
	}
	for k := range book.Asked {
		if k[0] == stationID {
			out[k[1]] = true
		}
	}
	for t, n := range armoryReserved(ctx, m, corpID) {
		out[t] = out[t] || n > 0
	}
	return out
}
