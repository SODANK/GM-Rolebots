package rolebots

import (
	"context"
	"fmt"

	evedb "gurimoon/db"
)

// Corporation minerals on the market. A corporation refinery (posrefinery.go) brings the
// corporation's minerals home to the Industry hangar of an office, and the business pass
// (ceoListCorpStock) decides what of them to sell:
//   - a mining house with an industry wing and no desk lists them all at its station: its wing
//     buys there like anyone else, through ordinary market search;
//   - an industry house keeps them for its work board. Only a surplus over
//     corpMineralCoverMul times the open orders' bill at that station, held corpOreHoldDays,
//     is listed, and only when the station's ask is at least the region's value.
// Aging rides on rolebot_corp_orehold: a mineral row's keepQty is the surplus last seen,
// heldSince when it first appeared.

// corpMineralCoverMul is how many times the open work board's bill an industry house
// holds before calling minerals surplus.
const corpMineralCoverMul = 2

// mineralSurplusPlan is how much of an industry house's mineral stack the business pass
// lists now: the surplus over cover × need, once it has been there corpOreHoldDays. surplus
// and since are what to record; surplus 0 means forget the row. Pure.
func mineralSurplusPlan(qty, need int64, heldSince, now int64) (list, surplus, since int64) {
	surplus = qty - corpMineralCoverMul*max(0, need)
	if surplus <= 0 {
		return 0, 0, 0
	}
	since = heldSince
	if since == 0 {
		since = now
	}
	if now-since >= corpOreHoldDays*86400 {
		return surplus, surplus, since
	}
	return 0, surplus, since
}

// mineralMarginOK reports whether an ask at the station is worth taking against the
// region's value of the mineral (a price the house would have to pay to buy it back). A
// region with no value known passes. Pure.
func mineralMarginOK(ask, regionValue float64) bool {
	return ask > 0 && (regionValue <= 0 || ask >= regionValue)
}

// corpMineralLister holds what one business pass reads once for every mineral lot.
type corpMineralLister struct {
	m       *Mod
	corpID  int64
	desk    bool
	bills   map[int64]map[int64]int64 // station -> mineral -> units the open orders still need
	regions map[int64]map[int64]float64
	base    map[int64]float64
}

func (m *Mod) newCorpMineralLister(ctx context.Context, corpID int64) *corpMineralLister {
	l := &corpMineralLister{m: m, corpID: corpID, bills: map[int64]map[int64]int64{}}
	if facts, err := getAnyCorpFacts(ctx, m.db, corpID); err == nil && facts != nil {
		l.desk = m.corpHasIndustryDesk(ctx, corpID, facts.Policy.Tags)
	}
	return l
}

// need is what the open build orders at a station still need of a mineral.
func (l *corpMineralLister) need(ctx context.Context, stationID, typeID int64) int64 {
	b, ok := l.bills[stationID]
	if !ok {
		b = map[int64]int64{}
		if bills, err := l.m.corpOrderBills(ctx, l.corpID, stationID); err == nil {
			for _, bill := range bills {
				for t, n := range bill {
					b[t] += n
				}
			}
		}
		l.bills[stationID] = b
	}
	return b[typeID]
}

// regionValue is the region's best standing bid for a mineral, else its catalogue price.
func (l *corpMineralLister) regionValue(ctx context.Context, stationID, typeID int64) float64 {
	if l.regions == nil {
		l.regions, _ = l.m.mineralBidsByRegion(ctx)
		if l.regions == nil {
			l.regions = map[int64]map[int64]float64{}
		}
		l.base = l.m.mineralBasePrices(ctx)
	}
	region, _ := evedb.GetRegionForStation(ctx, l.m.db, stationID)
	if v := l.regions[region][typeID]; v > 0 {
		return v
	}
	return l.base[typeID]
}

// listQty is how much of one mineral stack to list now, and a note when it lists none for a
// reason worth a line. It records the industry house's surplus age as it goes.
func (l *corpMineralLister) listQty(ctx context.Context, stationID, typeID, qty int64, h oreHold) int64 {
	if !l.desk {
		return qty
	}
	list, surplus, since := mineralSurplusPlan(qty, l.need(ctx, stationID, typeID), h.since, clock.Unix())
	if surplus <= 0 {
		l.m.dropOreHold(ctx, l.corpID, stationID, typeID)
		return 0
	}
	l.m.saveOreHold(ctx, l.corpID, stationID, typeID, surplus, since)
	return list
}

// listCorpMineral prices and lists qty of one corporation mineral stack at its station, on
// the corporation's account, as ceoListCorpStock does an ore lot. ok is whether an order
// went up (or filled on the spot).
func (m *Mod) listCorpMineral(ctx context.Context, c *corpCEO, ceo *botRun, placer int64, l *corpMineralLister,
	stationID, officeID, typeID, qty int64) (bool, error) {
	name := m.typeNameOr(ctx, typeID)
	price, why, err := m.mineralAsk(ctx, ceo, stationID, typeID, qty)
	if err != nil || price <= 0 {
		return false, nil
	}
	if note := l.marginNote(ctx, stationID, typeID, price); note != "" {
		m.logBot(c.CharID, logInfo, "ceo", "not listing the corporation's surplus %d× %s — %s", qty, name, note)
		return false, nil
	}
	if price*float64(qty) < oreListMinValue {
		m.logBot(c.CharID, logInfo, "ceo", "not listing the corporation's %d× %s — worth %s at %.2f each, under the %s a listing is worth an order slot for",
			qty, name, iskString(price*float64(qty)), price, iskString(oreListMinValue))
		return false, nil
	}
	itemID, err := m.stageForSale(ctx, c.CorpID, officeID, typeID, qty)
	if err != nil || itemID == 0 {
		return false, err
	}
	out, err := evedb.PlaceSellOrder(ctx, m.db, placer, stationID, typeID, itemID, price, qty, -1 /*station*/, 1, oreSellDays, true)
	if err != nil {
		m.unstage(ctx, c.CorpID, officeID, typeID, qty)
		return false, fmt.Errorf("list corp %s: %w", name, err)
	}
	if out.ErrorMsg != "" {
		m.unstage(ctx, c.CorpID, officeID, typeID, qty)
		m.logBot(c.CharID, logInfo, "ceo", "the market refused the corporation's %s listing: %s", name, out.ErrorMsg)
		return false, nil
	}
	filled := 0.0
	for _, f := range out.Fills {
		filled += f.Price * float64(f.Quantity)
	}
	if filled > 0 {
		m.corpBook(ctx, c.CorpID, lineSales, filled, typeID, fmt.Sprintf("%d× %s", out.FilledQty, name))
	}
	if out.RestingOrderID != 0 {
		if _, err := m.db.ExecContext(ctx, `
			INSERT INTO rolebot_corp_orders
				(orderID, corporationID, stationID, typeID, bid, price, volSeen, placedAt, placedBy)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			out.RestingOrderID, c.CorpID, stationID, typeID, price, qty-out.FilledQty, clock.Unix(), placer); err != nil {
			return true, err
		}
	}
	what := "its refined"
	if l.desk {
		what = "its surplus"
	}
	if why != "" {
		why = " — " + why
	}
	m.ceoLog(ctx, c, powerBusiness, "list", typeID, price*float64(qty),
		"listed the corporation's %d× %s (%s minerals) at %s for %s each%s",
		qty, name, what, m.stationLabel(ctx, stationID), iskString(price), why)
	return true, nil
}

// marginNote is "" when the ask clears the region's value, else why the lot waits.
func (l *corpMineralLister) marginNote(ctx context.Context, stationID, typeID int64, ask float64) string {
	if !l.desk {
		return ""
	}
	v := l.regionValue(ctx, stationID, typeID)
	if mineralMarginOK(ask, v) {
		return ""
	}
	return fmt.Sprintf("the station would take %.2f each, under the %.2f the region pays — it keeps them", ask, v)
}
