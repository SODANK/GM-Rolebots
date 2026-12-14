package rolebots

// The NPC ore bid is a sink: whatever it buys leaves the game. For most rock that
// is the point (a miner needs cash today), but the seeded bid does not follow
// the mineral book: it pays a fixed share of a catalogue price, so when the metal
// in a rock grows scarce the bid keeps paying the old number. Live, it pays a
// fifth to a third of what deep-core rock refines into, and every hold of
// Crokite or Arkonor sold to it is Zydrine and Megacyte nobody can build with.
//
// The gate: a pilot standing at a counter that reprocesses will not fill an NPC
// bid paying less than a share (oreGateShare) of what it would net by refining
// that rock right here. It refines instead and puts the metal on the market
// (listRefinedMinerals), which sells into any standing player bid first, so a
// hurting wallet still gets its cash. Player bids (a corporation's buyback, a
// factory's ore bid) are never gated: a player buyer is a refiner, not a sink.
// A destitute pilot (Broke) is exempt and takes the bid as before.
//
// Every rock is behind the gate, judged by value, not a list of minerals. Once
// only Zydrine and Megacyte rock was gated, and about 5B ISK a week of Kernite and
// Plagioclase went to NPC bids while builders could not find Mexallon or Isogen.
// The test corrects itself: where Tritanium and Pyerite really are glutted, their
// player bids are low, the refine is worth little, and Veldspar and Scordite still
// go to the NPC bid. A mineral nobody bids on is priced cautiously
// (oreGateMineralPrice) so an empty book never reads as full catalogue value.

import (
	"context"
	"math"
	"time"

	evedb "gurimoon/db"
)

const (
	// oreBidMinRefinedShare is the least share of this pilot's own refined value an
	// NPC ore bid must pay before the pilot sells a rock carrying a scarce mineral
	// (oreBidScarceMinerals) into it. Under 1.0 so a bid close to the refine still
	// wins: the sale is cash now and needs no broker fee.
	oreBidMinRefinedShare = 0.85
	// oreBidMinRefinedShareCommon is the same share for every other rock: lower, so
	// the gate only stops a plainly lowball bid on common ore, whose metal sells slower.
	oreBidMinRefinedShareCommon = 0.70
	// oreGatePriceTTL is how long one read of the mineral bids the gate prices with stands.
	oreGatePriceTTL = 90 * time.Second
)

// oreBidScarceMinerals are the cruiser-and-up bottleneck metals: a rock carrying
// any of them takes the stricter share.
var oreBidScarceMinerals = []int64{
	39, // Zydrine
	40, // Megacyte
}

// oreBidGated reports whether this rock is behind the gate at all: anything that
// refines into metal. Pure.
func oreBidGated(v oreValue) bool {
	for _, q := range v.PerUnit {
		if q > 0 {
			return true
		}
	}
	return false
}

// oreGateShare is the share of the refined value an NPC bid must pay for this rock. Pure.
func oreGateShare(v oreValue) float64 {
	for _, id := range oreBidScarceMinerals {
		if v.PerUnit[id] > 0 {
			return oreBidMinRefinedShare
		}
	}
	return oreBidMinRefinedShareCommon
}

// oreGateMineralPrice is what the gate counts one unit of a mineral as worth, pure: the best
// live player bid when there is one; else the usual clearing price, never above basePrice;
// else the stable floor (askFloorFraction x base). A missing bid must not read as full
// catalogue value, or the gate refines rock into a book nobody buys from.
func oreGateMineralPrice(bid, norm, base float64) float64 {
	switch {
	case bid > 0:
		return bid
	case norm > 0 && base > 0:
		return math.Min(norm, base)
	case norm > 0:
		return norm
	}
	return base * askFloorFraction
}

// oreGateFloor is the least an NPC bid must pay per unit: the rock's metal at these prices,
// through the plant at net yield, times share. Pure.
func oreGateFloor(perUnit, prices map[int64]float64, net, share float64) float64 {
	v := 0.0
	for id, q := range perUnit {
		v += q * prices[id]
	}
	return v * net * share
}

// oreGateMineralPrices prices every cascade mineral for the gate at this pilot's station: the
// best player bid in its valuation regions (seeded NPC bids are a sink too, and the refined
// metal is listed to players: listRefinedMinerals), then oreGateMineralPrice.
func (m *Mod) oreGateMineralPrices(ctx context.Context, b *botRun) map[int64]float64 {
	regions := m.valuationRegions(ctx, b)
	bids, err := snapshotFor(snapKey("oregatebids", regions), oreGatePriceTTL, func() (map[int64]float64, error) {
		where, args := "", []any{evedb.MinPlayerEntityID}
		args = append(args, int64Args(mineralCascade)...)
		if len(regions) > 0 {
			where = ` AND regionID IN (` + placeholders(len(regions)) + `)`
			args = append(args, int64Args(regions)...)
		}
		rows, err := m.db.QueryContext(ctx, `
			SELECT typeID, MAX(price) FROM market_orders
			WHERE bid = 1 AND orderState = 1 AND volRemaining > 0 AND charID >= ?
			  AND typeID IN (`+placeholders(len(mineralCascade))+`)`+where+`
			GROUP BY typeID`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[int64]float64{}
		for rows.Next() {
			var id int64
			var p float64
			if rows.Scan(&id, &p) == nil {
				out[id] = p
			}
		}
		return out, rows.Err()
	})
	if err != nil {
		bids = nil
	}
	out := make(map[int64]float64, len(mineralCascade))
	for _, id := range mineralCascade {
		out[id] = oreGateMineralPrice(bids[id], m.usualPriceAt(ctx, b.StationID, id), m.basePriceCached(ctx, id))
	}
	return out
}

// oreSellCut is the lowest price an immediate ore sale may fill down to, walking
// the bids best first as the core's match does: every bid at or above
// dumpFloor is taken, except that the walk stops at the first NPC bid paying
// under fair (and every bid below it, which the core would fill after it).
// Zero means no bid is acceptable. Pure.
func oreSellCut(bids []reachBid, dumpFloor, fair float64) float64 {
	cut := 0.0
	for _, bd := range bids {
		if bd.Price < dumpFloor {
			break
		}
		if evedb.IsNPCSeeder(bd.CharID) && bd.Price < fair {
			break
		}
		cut = bd.Price
	}
	return cut
}

// oreBidFairFloor is the least an NPC bid must pay per unit of typeID before
// this pilot, at this station, sells the rock into it. Zero means the gate does
// not apply: a destitute pilot, a counter that cannot reprocess, a rock that
// refines into nothing, or a value nobody prices.
func (m *Mod) oreBidFairFloor(ctx context.Context, b *botRun, typeID int64) float64 {
	if b.Broke || b.StationID == 0 {
		return 0
	}
	if _, err := evedb.GetStationReprocessingInfo(ctx, m.db, b.StationID); err != nil {
		return 0
	}
	vals, err := m.oreValues(ctx, m.valuationRegions(ctx, b), oreValueBid)
	if err != nil {
		return 0
	}
	v, ok := vals[typeID]
	if !ok || !oreBidGated(v) {
		return 0
	}
	net := m.refineHandAt(ctx, b, b.StationID, v.GroupID).Net()
	floor := oreGateFloor(v.PerUnit, m.oreGateMineralPrices(ctx, b), net, oreGateShare(v))
	// A Freelance Job sale contract pays its premium on top of the bid (gmmjobs.go): the rock is
	// worth that much more sold than refined.
	if p := gmmSellPremium(b.CharID, typeID, m.stationSystemOf(ctx, b.StationID)); p > 0 && floor > 0 {
		floor = max(0.01, floor-p)
	}
	return floor
}

// oreBidGateShareFor is the share the gate cuts this rock at, for the refusal's log. 0 when it is
// not gated or not priced.
func (m *Mod) oreBidGateShareFor(ctx context.Context, b *botRun, typeID int64) float64 {
	vals, err := m.oreValues(ctx, m.valuationRegions(ctx, b), oreValueBid)
	if err != nil {
		return 0
	}
	if v, ok := vals[typeID]; ok && oreBidGated(v) {
		return oreGateShare(v)
	}
	return 0
}

// refineInsteadOfBid refines the largest hangar stack of typeID at this station
// and lists the metal, for a rock the gate kept off the NPC bid. Reports the
// ore units refined; 0 when nothing made a whole portion (the rock stays for
// the next load or the stray sweep, orestrays.go).
func (m *Mod) refineInsteadOfBid(ctx context.Context, b *botRun, typeID int64, bestBid, fair float64) (int64, error) {
	// fair is the gate's floor; the log says what the rock is worth refined, so undo the share it was cut at.
	share := m.oreBidGateShareFor(ctx, b, typeID)
	if share <= 0 {
		share = 1
	}
	var itemID, qty int64
	if err := m.db.QueryRowContext(ctx, `
		SELECT itemID, quantity FROM entity
		WHERE ownerID = ? AND locationID = ? AND typeID = ? AND flag = 4 AND singleton = 0
		ORDER BY quantity DESC LIMIT 1`,
		b.CharID, b.StationID, typeID).Scan(&itemID, &qty); err != nil || qty <= 0 {
		return 0, nil
	}
	out, err := m.refineStack(ctx, b, itemID)
	if err != nil {
		return 0, err
	}
	name := m.typeNameOr(ctx, typeID)
	if out == nil || out.UnitsIn == 0 || len(out.Minerals) == 0 {
		m.logBot(b.CharID, logInfo, "market",
			"keeping %d× %s off the NPC bid (%.2f against the %.2f it is worth refined here) — "+
				"too little for a whole portion yet, holding it", qty, name, bestBid, fair/share)
		return 0, nil
	}
	listed, _, held, lerr := m.listRefinedMinerals(ctx, b, out.Minerals,
		m.projectReservations(ctx, b), mineralHoldMaxSec)
	if lerr != nil {
		return out.UnitsIn, lerr
	}
	m.logBot(b.CharID, logInfo, "market",
		"refused the NPC bid for %d× %s (%.2f against the %.2f it is worth refined here) — "+
			"refined it and put the metal on the market: %d line(s) listed or sold, %d held toward a lot",
		out.UnitsIn, name, bestBid, fair/share, listed, held)
	return out.UnitsIn, nil
}
