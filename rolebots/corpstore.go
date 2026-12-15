package rolebots

import (
	"context"
	"math"

	evedb "gurimoon/db"
)

// What the corporation's goods cost it and what it asks for them.
//
// The doctrines come first: a planned kit requisitions its parts, a part the library can build
// becomes a work order (routeReqToBuild, corprequest.go), and its output is filed straight onto the
// kit's shelf (fileWorkOutput). Everything else the factory makes goes into Sales and is listed
// from there (corpsales.go) at market value (corptraderef.go) and never below cost. Output unsold
// past corpStockAgedSec is walked to just under its region's trades (corpstock.go). The market's
// earnings fund the capital program (corpprogram.go).

// corpUnitCost is what one unit of a product cost the corporation to make,
// 0 when it has never built one.
func (m *Mod) corpUnitCost(ctx context.Context, corpID, typeID int64) float64 {
	var units int64
	var cost float64
	_ = m.db.QueryRowContext(ctx, `
		SELECT units, cost FROM rolebot_corp_cost WHERE corporationID = ? AND typeID = ?`,
		corpID, typeID).Scan(&units, &cost)
	if units <= 0 {
		return 0
	}
	return cost / float64(units)
}

// corpStockOf is how many of a type the corporation holds at an office in
// the given divisions, plus what its open sell orders of that kind still carry.
func (m *Mod) corpStockOf(ctx context.Context, corpID, officeID, typeID int64, kind string, flags ...int64) int64 {
	var n int64
	for _, f := range flags {
		q, _ := evedb.GetMaterialQuantityAt(ctx, m.db, corpID, officeID, f, typeID)
		n += q
	}
	var listed int64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(o.volRemaining), 0) FROM rolebot_corp_orders r
		  JOIN market_orders o ON o.orderID = r.orderID
		 WHERE r.corporationID = ? AND r.typeID = ? AND r.bid = 0 AND r.kind = ? AND o.orderState = 1`,
		corpID, typeID, kind).Scan(&listed)
	return n + listed
}

// lastCEOActionOn is when the CEO last took a decision of this verb about
// one subject (a type, a pilot), 0 for never.
func (m *Mod) lastCEOActionOn(ctx context.Context, corpID int64, verb string, subjectID int64) int64 {
	var at int64
	_ = m.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(at), 0) FROM rolebot_ceo_actions
		 WHERE corporationID = ? AND verb = ? AND subjectID = ?`, corpID, verb, subjectID).Scan(&at)
	return at
}

// corpListPrice is what the corporation asks for one unit: a legacy store order
// was cost plus the markup (or just under market plus the markup for a type with
// no cost record); the market listing is market value, never
// below what the unit cost to make. Pure, for the test.
func corpListPrice(kind string, cost, value, markup float64) float64 {
	price := math.Max(value, cost*1.02)
	if kind == corpOrderStore {
		price = cost * (1 + markup)
		if cost <= 0 {
			price = value * (1 + markup) * 0.9
		}
	}
	return math.Round(price*100) / 100
}
