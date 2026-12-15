package rolebots

// The alliance supply web: the alliance's miners feed its builders.
//
// Every DwellSec the executor (allianceMatchSupply) pairs each bot member that builds nothing it is
// short of with the nearest bot member that is: a buyer is a corporation with an industry desk whose
// factory is short of minerals for its open build orders (corpMaterialShortfall) or bidding for ore
// there. The pair is a supply pact (rolebot_alliance_supply, one per supplier). The supplier's business
// pass (allianceSupplyShip, before its stock is listed) posts a 'supply' haul leg carrying the ore and
// minerals the buyer wants from its office hangar to the buyer's factory office; the stock on an open
// leg is held back from the market (supplyReserved). The carrier unloads into the buyer's Industry hangar
// division and the buyer pays per unit at the pact's price, half way between its own buyback bid and
// full value (supplyPriceFrac): better than the market's bid for the seller, cheaper than the market's
// ask for the buyer, and no broker or tax for either. A buyer that cannot pay supplyMissLimit times
// loses the pact. Setting rolebots.alliance.supply (default on).

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"

	evedb "gurimoon/db"
)

const (
	allianceSupplyKey = "rolebots.alliance.supply"

	haulKindSupply     = "supply" // rolebot_corp_haul.kind, planID = the supplier corporation
	lineAllianceSupply = "supply"

	supplyActive = "active"
	supplyEnded  = "ended"

	// supplyMaxJumps is how far from the supplier's headquarters a buyer's factory may lie.
	supplyMaxJumps = 15
	// supplyLegMaxM3 caps one leg's cargo: a few trips of an industrial, not the whole hangar.
	supplyLegMaxM3 = 25000
	// supplyMinISK is the least a leg is worth posting for.
	supplyMinISK = 2_000_000
	// supplyMissLimit is how many unpaid deliveries end a pact.
	supplyMissLimit = 3
)

func init() { corpLineLabel[lineAllianceSupply] = "Alliance supply" }

func allianceSupplyOn(ctx context.Context, db *sql.DB) bool {
	return escrowSettingInt(ctx, db, allianceSupplyKey, 1) != 0
}

// ── the pure half ───────────────────────────────────────────────────────────

// supplyPriceFrac is the share of value a supply pact pays: half way between the buyer's buyback bid
// (buybackBid) and full value. Pure.
func supplyPriceFrac(buybackFrac float64) float64 {
	return (buybackBid(buybackFrac) + 1) / 2
}

// supplyBuyer is a member that wants materials at its factory.
type supplyBuyer struct {
	CorpID, SystemID int64
	WantValue        float64
}

// matchSupply pairs each supplier with the nearest buyer within maxJumps of it (jumps answers the gate
// count from a supplier to a buyer's factory system, false when out of reach), ties to the buyer that
// wants more, then the lower corpID. A corporation never supplies itself. Pure.
func matchSupply(suppliers []int64, buyers []supplyBuyer, jumps func(supplier, sys int64) (int, bool), maxJumps int) map[int64]supplyBuyer {
	out := map[int64]supplyBuyer{}
	for _, s := range suppliers {
		best, bestJ := -1, 0
		for i, b := range buyers {
			if b.CorpID == s {
				continue
			}
			j, ok := jumps(s, b.SystemID)
			if !ok || j > maxJumps {
				continue
			}
			switch {
			case best < 0, j < bestJ,
				j == bestJ && b.WantValue > buyers[best].WantValue,
				j == bestJ && b.WantValue == buyers[best].WantValue && b.CorpID < buyers[best].CorpID:
				best, bestJ = i, j
			}
		}
		if best >= 0 {
			out[s] = buyers[best]
		}
	}
	return out
}

// supplyPick is the cargo of one leg: of each type the buyer wants, what the supplier holds, up to the
// want, cheapest-to-carry value first (value per m³), inside maxM3. Pure.
func supplyPick(stock, want map[int64]int64, vol, value map[int64]float64, maxM3 float64) []haulItem {
	types := make([]int64, 0, len(want))
	for t, q := range want {
		if q > 0 && stock[t] > 0 {
			types = append(types, t)
		}
	}
	density := func(t int64) float64 { return value[t] / math.Max(vol[t], 0.01) }
	sort.Slice(types, func(i, j int) bool {
		if density(types[i]) != density(types[j]) {
			return density(types[i]) > density(types[j])
		}
		return types[i] < types[j]
	})
	var out []haulItem
	room := maxM3
	for _, t := range types {
		qty := min(stock[t], want[t])
		if v := math.Max(vol[t], 0.01); float64(qty)*v > room {
			qty = int64(room / v)
		}
		if qty <= 0 {
			continue
		}
		room -= float64(qty) * math.Max(vol[t], 0.01)
		out = append(out, haulItem{TypeID: t, Qty: qty, Flag: corpDivIndustry})
	}
	return out
}

// ── pacts ───────────────────────────────────────────────────────────────────

// supplyPact is one rolebot_alliance_supply row.
type supplyPact struct {
	Supplier, AllianceID, Buyer, BuyerStation int64
	PriceFrac                                 float64
	Status                                    string
	Misses                                    int
}

// supplyPactOf is the supplier's active pact, nil with none.
func (m *Mod) supplyPactOf(ctx context.Context, supplier int64) *supplyPact {
	p := &supplyPact{}
	err := m.db.QueryRowContext(ctx, `
		SELECT supplierCorpID, allianceID, buyerCorpID, buyerStationID, priceFrac, status, misses
		  FROM rolebot_alliance_supply WHERE supplierCorpID = ? AND status = ?`, supplier, supplyActive).Scan(
		&p.Supplier, &p.AllianceID, &p.Buyer, &p.BuyerStation, &p.PriceFrac, &p.Status, &p.Misses)
	if err != nil {
		return nil
	}
	return p
}

// endSupplyPact closes a supplier's pact with the cause.
func (m *Mod) endSupplyPact(ctx context.Context, supplier int64, why string) {
	_, _ = m.db.ExecContext(ctx, `
		UPDATE rolebot_alliance_supply SET status = ?, reason = LEFT(?, 255), setAt = ?
		 WHERE supplierCorpID = ? AND status = ?`, supplyEnded, why, clock.Unix(), supplier, supplyActive)
}

// supplyWants is what a buyer's factory wants at its station: the minerals its build orders are short
// of, and the ore its buyback is bidding for there. value prices it at TypeValueOf.
func (m *Mod) supplyWants(ctx context.Context, buyer, station, office int64) (want map[int64]int64, value float64) {
	want = map[int64]int64{}
	if short, err := m.corpMaterialShortfall(ctx, buyer, station, office); err == nil {
		for t, q := range short {
			if q > 0 {
				want[t] += q
			}
		}
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT r.typeID, COALESCE(SUM(o.volRemaining), 0) FROM rolebot_corp_orders r
		  JOIN market_orders o ON o.orderID = r.orderID
		  JOIN invTypes t ON t.typeID = r.typeID
		  JOIN invGroups g ON g.groupID = t.groupID
		 WHERE r.corporationID = ? AND r.stationID = ? AND r.bid = 1 AND g.categoryID = 25
		   AND o.orderState = 1 AND o.volRemaining > 0
		 GROUP BY r.typeID`, buyer, station)
	if err == nil {
		for rows.Next() {
			var t, q int64
			if rows.Scan(&t, &q) == nil && q > 0 {
				want[t] += q
			}
		}
		rows.Close()
	}
	for t, q := range want {
		value += evedb.TypeValueOf(ctx, m.db, t).Value * float64(q)
	}
	return want, value
}

// allianceMatchSupply is the executor's pass: pair suppliers with builders, once per DwellSec.
func (m *Mod) allianceMatchSupply(ctx context.Context, c *corpCEO, ch Charter, seat *allianceSeat, members []allianceMemberFacts) error {
	if !allianceSupplyOn(ctx, m.db) {
		return nil
	}
	if now := clock.Unix(); now-m.lastCEOActionAt(ctx, c.CorpID, "supply") < ch.DwellSec {
		return nil
	}
	u, err := m.universe(ctx)
	if err != nil || u == nil {
		return err
	}
	var buyers []supplyBuyer
	buyerStation := map[int64]int64{}
	isBuyer := map[int64]bool{}
	home := map[int64]int64{}
	for _, f := range members {
		if f.HumanCEO {
			continue
		}
		facts, err := getAnyCorpFacts(ctx, m.db, f.CorpID)
		if err != nil {
			continue
		}
		home[f.CorpID] = facts.SystemID
		if !m.corpHasIndustryDesk(ctx, f.CorpID, facts.Policy.Tags) {
			continue
		}
		station, office := m.corpFactoryOffice(ctx, f.CorpID)
		if office == 0 {
			continue
		}
		if _, value := m.supplyWants(ctx, f.CorpID, station, office); value >= supplyMinISK {
			sys := m.stationSystemID(ctx, station)
			buyers = append(buyers, supplyBuyer{CorpID: f.CorpID, SystemID: sys, WantValue: value})
			buyerStation[f.CorpID] = station
			isBuyer[f.CorpID] = true
		}
	}
	var suppliers []int64
	for _, f := range members {
		if !f.HumanCEO && !isBuyer[f.CorpID] && home[f.CorpID] != 0 {
			suppliers = append(suppliers, f.CorpID)
		}
	}
	reach := map[int64]map[int64]int{}
	jumps := func(s, sys int64) (int, bool) {
		r, ok := reach[s]
		if !ok {
			r = bfsJumps(u, home[s], supplyMaxJumps)
			reach[s] = r
		}
		j, ok := r[sys]
		return j, ok
	}
	pairs := matchSupply(suppliers, buyers, jumps, supplyMaxJumps)
	now := clock.Unix()
	var added []string
	for _, s := range suppliers {
		b, ok := pairs[s]
		old := m.supplyPactOf(ctx, s)
		if !ok {
			if old != nil {
				m.endSupplyPact(ctx, s, "no builder of the alliance wants what it could carry")
			}
			continue
		}
		if old != nil && old.Buyer == b.CorpID {
			continue
		}
		bc, _ := getCEO(ctx, m.db, b.CorpID)
		if bc == nil {
			continue
		}
		frac := supplyPriceFrac(poCharterOf(ctx, m, bc).BuybackFrac)
		why := fmt.Sprintf("%s's factory wants %s of materials", corpNameOf(ctx, m.db, b.CorpID), iskString(b.WantValue))
		if _, err := m.db.ExecContext(ctx, `
			INSERT INTO rolebot_alliance_supply
			  (supplierCorpID, allianceID, buyerCorpID, buyerStationID, priceFrac, status, misses, setAt, reason)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)
			ON DUPLICATE KEY UPDATE allianceID = VALUES(allianceID), buyerCorpID = VALUES(buyerCorpID),
			  buyerStationID = VALUES(buyerStationID), priceFrac = VALUES(priceFrac), status = VALUES(status),
			  misses = 0, setAt = VALUES(setAt), reason = VALUES(reason)`,
			s, seat.AllianceID, b.CorpID, buyerStation[b.CorpID], frac, supplyActive, now, truncate(why, 255)); err != nil {
			return fmt.Errorf("alliance supply: %w", err)
		}
		line := fmt.Sprintf("%s supplies %s at %.0f%% of value — %s", corpNameOf(ctx, m.db, s), corpNameOf(ctx, m.db, b.CorpID), frac*100, why)
		added = append(added, line)
		m.allianceBook(ctx, seat.AllianceID, c.CorpID, "supply", s, b.WantValue, "%s", line)
		wakeCEO(s)
	}
	m.ceoLog(ctx, c, powerAlliance, "supply", 0, float64(len(pairs)), "pairs %d of %s's suppliers with its builders (%d new)",
		len(pairs), seat.Name, len(added))
	if len(added) > 0 {
		body := "The executor pairs the alliance's miners with its builders. Each supplier's haulers carry ore and minerals to its builder's factory, paid on delivery:\n"
		for _, l := range added {
			body += "\n- " + l
		}
		m.allianceBulletin(ctx, seat.AllianceID, c.CharID, fmt.Sprintf("%s: supply pacts", seat.Name), body)
	}
	return nil
}

// ── the supplier ────────────────────────────────────────────────────────────

// allianceSupplyShip is the supplier's side, in its business pass before its stock is listed: one leg
// at a time carrying what its builder wants from the office that holds most of it.
func (m *Mod) allianceSupplyShip(ctx context.Context, c *corpCEO) {
	p := m.supplyPactOf(ctx, c.CorpID)
	if p == nil {
		return
	}
	switch {
	case !allianceSupplyOn(ctx, m.db):
		m.endSupplyPact(ctx, c.CorpID, "the supply web is switched off")
		return
	case m.corpAllianceID(ctx, c.CorpID) != p.AllianceID || m.corpAllianceID(ctx, p.Buyer) != p.AllianceID:
		m.endSupplyPact(ctx, c.CorpID, "the pair no longer share an alliance")
		return
	case p.Misses >= supplyMissLimit:
		m.endSupplyPact(ctx, c.CorpID, fmt.Sprintf("the builder left %d deliveries unpaid", p.Misses))
		m.ceoLog(ctx, c, powerAlliance, "supplyleg", p.Buyer, 0, "stops supplying %s: %d deliveries unpaid",
			corpNameOf(ctx, m.db, p.Buyer), p.Misses)
		return
	}
	if m.openHaulFor(ctx, c.CorpID, haulKindSupply) != nil {
		return
	}
	office := m.officeAt(ctx, p.Buyer, p.BuyerStation)
	if office == 0 {
		m.endSupplyPact(ctx, c.CorpID, "the builder has no office at its factory")
		return
	}
	want, _ := m.supplyWants(ctx, p.Buyer, p.BuyerStation, office)
	if len(want) == 0 {
		return
	}
	types := make([]int64, 0, len(want))
	for t := range want {
		types = append(types, t)
	}
	// The supplier's division-1 stock of those types, per office.
	rows, err := m.db.QueryContext(ctx, `
		SELECT o.stationID, o.itemID, e.typeID, SUM(e.quantity)
		  FROM crpoffices o
		  JOIN entity e ON e.locationID = o.itemID AND e.ownerID = o.corporationID AND e.flag = ? AND e.singleton = 0
		 WHERE o.corporationID = ? AND e.typeID IN (`+int64CSV(types)+`)
		 GROUP BY o.stationID, o.itemID, e.typeID`, corpDivIndustry, c.CorpID)
	if err != nil {
		return
	}
	type office2 struct {
		station, office int64
		stock           map[int64]int64
	}
	byOffice := map[int64]*office2{}
	for rows.Next() {
		var st, off, t, q int64
		if rows.Scan(&st, &off, &t, &q) != nil {
			continue
		}
		o := byOffice[off]
		if o == nil {
			o = &office2{station: st, office: off, stock: map[int64]int64{}}
			byOffice[off] = o
		}
		o.stock[t] += q
	}
	rows.Close()
	vol, value := map[int64]float64{}, map[int64]float64{}
	for _, t := range types {
		vol[t] = m.typeVolume(ctx, t)
		value[t] = evedb.TypeValueOf(ctx, m.db, t).Value
	}
	var best *office2
	var bestItems []haulItem
	bestValue := 0.0
	for _, off := range allianceSortedOffices(byOffice) {
		o := byOffice[off]
		items := supplyPick(o.stock, want, vol, value, supplyLegMaxM3)
		v := 0.0
		for _, it := range items {
			v += value[it.TypeID] * float64(it.Qty)
		}
		if v > bestValue {
			best, bestItems, bestValue = o, items, v
		}
	}
	if best == nil || bestValue < supplyMinISK {
		return
	}
	buyer := corpNameOf(ctx, m.db, p.Buyer)
	if _, err := m.postHaul(ctx, c, haulLeg{Kind: haulKindSupply, PlanID: c.CorpID,
		FromKind: haulFromOffice, FromID: best.office, FromStationID: best.station, FromFlag: corpDivIndustry,
		ToKind: haulToYard, ToID: p.Buyer, ToStationID: p.BuyerStation, ToFlag: corpDivIndustry,
		Items: bestItems, PostedBy: "supply",
		Note: fmt.Sprintf("materials for %s's factory (alliance supply)", buyer)}); err != nil {
		m.logBot(c.CharID, logError, "ceo", "supply leg: %v", err)
		return
	}
	m.ceoLog(ctx, c, powerAlliance, "supplyleg", p.Buyer, bestValue*p.PriceFrac,
		"ships %s of materials to %s's factory at %s (%.0f%% of value, paid on delivery)",
		iskString(bestValue), buyer, m.stationLabel(ctx, p.BuyerStation), p.PriceFrac*100)
}

// allianceSortedOffices is a map's office keys in ascending order.
func allianceSortedOffices[V any](m map[int64]V) []int64 {
	out := make([]int64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// supplyReserved is the stock a corporation has on its open supply legs still in its offices, by
// (station, type): the listing pass holds it back so the market does not sell what a hauler is
// coming for.
func (m *Mod) supplyReserved(ctx context.Context, corpID int64) map[[2]int64]int64 {
	out := map[[2]int64]int64{}
	legs, err := m.queryHauls(ctx, `WHERE corporationID = ? AND kind = ? AND status IN ('open', 'claimed')`, corpID, haulKindSupply)
	if err != nil {
		return out
	}
	for _, l := range legs {
		for _, it := range l.Items {
			if it.Qty > 0 {
				out[[2]int64{l.FromStationID, it.TypeID}] += it.Qty
			}
		}
	}
	return out
}

// ── the delivery ────────────────────────────────────────────────────────────

// allianceSupplyDeliver is a supply leg's unload at the builder's factory: the cargo changes hands into
// the builder's Industry hangar and the builder pays the pact's price for what landed.
func (m *Mod) allianceSupplyDeliver(ctx context.Context, b *botRun, l *haulLeg) (int64, error) {
	office := m.officeAt(ctx, l.ToID, l.ToStationID)
	if office == 0 {
		return 0, fmt.Errorf("the builder has no office at %d", l.ToStationID)
	}
	var delivered int64
	for i := range l.Carrying {
		cg := &l.Carrying[i]
		if cg.Qty <= 0 {
			continue
		}
		got, err := m.moveUnits(ctx, b.CorpID, b.ShipID, 5, cg.TypeID, cg.Qty, office, l.ToFlag, l.ToID)
		if err != nil {
			return delivered, err
		}
		cg.Qty -= got
		delivered += got
		if got > 0 {
			m.allianceSupplyPay(ctx, l.ToID, b.CorpID, cg.TypeID, got)
		}
	}
	return delivered, nil
}

// allianceSupplyPay is the builder paying the supplier for units delivered under its pact. A builder that
// cannot pay keeps the goods and the pact counts a miss.
func (m *Mod) allianceSupplyPay(ctx context.Context, buyer, supplier, typeID, units int64) {
	p := m.supplyPactOf(ctx, supplier)
	frac := supplyPriceFrac(0)
	if p != nil && p.Buyer == buyer {
		frac = p.PriceFrac
	}
	amount := math.Floor(evedb.TypeValueOf(ctx, m.db, typeID).Value * frac * float64(units))
	if amount < 1 || buyer == supplier {
		return
	}
	bc, _ := getCEO(ctx, m.db, buyer)
	if bc == nil {
		return
	}
	what := fmt.Sprintf("%d× %s", units, m.typeNameOr(ctx, typeID))
	if !m.canPay(ctx, buyer, poCharterOf(ctx, m, bc), amount, 0) {
		_, _ = m.db.ExecContext(ctx, `UPDATE rolebot_alliance_supply SET misses = misses + 1 WHERE supplierCorpID = ?`, supplier)
		m.ceoLog(ctx, bc, powerProduction, "supplypay", supplier, amount, "took %s from %s under the alliance's supply pact and could not pay the %s",
			what, corpNameOf(ctx, m.db, supplier), iskString(amount))
		return
	}
	reason := evedb.JournalReason("Alliance supply: " + what)
	if _, _, err := m.corpWithdraw(ctx, buyer, supplier, amount, reason); err != nil {
		m.logBot(bc.CharID, logError, "ceo", "alliance supply payment: %v", err)
		return
	}
	m.corpBook(ctx, buyer, lineAllianceSupply, -amount, supplier, reason)
	m.corpBook(ctx, supplier, lineAllianceSupply, amount, buyer, reason)
	m.ceoLog(ctx, bc, powerProduction, "supplypay", supplier, amount, "paid %s %s for %s delivered to its factory",
		corpNameOf(ctx, m.db, supplier), iskString(amount), what)
	if aid := m.corpAllianceID(ctx, buyer); aid != 0 {
		m.allianceBook(ctx, aid, supplier, "supplied", buyer, amount, "%s delivered %s to %s for %s",
			corpNameOf(ctx, m.db, supplier), what, corpNameOf(ctx, m.db, buyer), iskString(amount))
	}
}
