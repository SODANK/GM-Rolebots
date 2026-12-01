package rolebots

// The NPC ore bid is a sink: whatever it buys leaves the game. For most rock that
// is the point (a miner needs cash today), but the seeded bid does not follow
// the mineral book: it pays a fixed share of a catalogue price, so when the metal
// in a rock grows scarce the bid keeps paying the old number. Live, it pays a
// fifth to a third of what deep-core rock refines into, and every hold of
// Crokite or Arkonor sold to it is Zydrine and Megacyte nobody can build with.
//
// The gate: a pilot standing at a counter that reprocesses, holding rock that
// yields a scarce mineral (oreBidGateMinerals), will not fill an NPC bid paying
// less than oreBidMinRefinedShare of what it would net by refining that rock
// right here. It refines instead and puts the metal on the market
// (listRefinedMinerals), which sells into any standing player bid first, so a
// hurting wallet still gets its cash. Player bids (a corporation's buyback, a
// factory's ore bid) are never gated: a player buyer is a refiner, not a sink.
// A destitute pilot (Broke) is exempt and takes the bid as before.

import (
	"context"

	evedb "gurimoon/db"
)

const (
	// oreBidMinRefinedShare is the least share of this pilot's own refined value an
	// NPC ore bid must pay before the pilot sells into it. Under 1.0 so a bid close
	// to the refine still wins: the sale is cash now and needs no broker fee.
	oreBidMinRefinedShare = 0.85
)

// oreBidGateMinerals are the minerals whose presence in a rock puts it behind the
// gate: the cruiser-and-up bottleneck metals. Nocxium is deliberately left out:
// its book is deep, and the only rock it alone would gate is Pyroxeres, a
// common highsec ore whose refine is mostly Tritanium and Pyerite, books that
// are already glutted. Every Zydrine or Megacyte rock still carries Nocxium.
var oreBidGateMinerals = []int64{
	39, // Zydrine
	40, // Megacyte
}

// oreBidGated reports whether this rock yields any gated mineral. Pure.
func oreBidGated(v oreValue) bool {
	for _, id := range oreBidGateMinerals {
		if v.PerUnit[id] > 0 {
			return true
		}
	}
	return false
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
// not apply: a destitute pilot, a counter that cannot reprocess, a rock with no
// gated mineral, or a value nobody prices.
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
	return oreRefinedValue(v, net) * oreBidMinRefinedShare
}

// refineInsteadOfBid refines the largest hangar stack of typeID at this station
// and lists the metal, for a rock the gate kept off the NPC bid. Reports the
// ore units refined; 0 when nothing made a whole portion (the rock stays for
// the next load or the stray sweep, orestrays.go).
func (m *Mod) refineInsteadOfBid(ctx context.Context, b *botRun, typeID int64, bestBid, fair float64) (int64, error) {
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
				"too little for a whole portion yet, holding it", qty, name, bestBid, fair/oreBidMinRefinedShare)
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
		out.UnitsIn, name, bestBid, fair/oreBidMinRefinedShare, listed, held)
	return out.UnitsIn, nil
}
