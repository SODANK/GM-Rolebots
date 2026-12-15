package rolebots

import (
	"context"

	evedb "gurimoon/db"
)

// Hull handover and where a corporation works. The Ship Replacement Program that once lived here
// is gone: the corporation's own industry stocks its doctrines (corparmory_build.go) and lends
// kits from the Fleet Yard instead of replacing losses in kind.

// corpWorkRegions is where a corporation works: its offices' regions and its
// headquarters'.
func (m *Mod) corpWorkRegions(ctx context.Context, corpID int64) map[int64]bool {
	out := map[int64]bool{}
	ids, err := int64Column(ctx, m, `
		SELECT DISTINCT s.regionID FROM staStations s
		 WHERE s.stationID IN (SELECT stationID FROM crpoffices WHERE corporationID = ?)
		    OR s.stationID = (SELECT COALESCE(stationID, 0) FROM corporation WHERE corporationID = ?)`,
		corpID, corpID)
	if err == nil {
		for _, id := range ids {
			out[id] = true
		}
	}
	return out
}

// handOverHull moves one hull of a type from the factory's Sales or Industry hangar to a member's
// own hangar at the station: a capital program's hull to its pilot (corpprogram.go), a hauler
// to a supply pilot (gangsupply.go).
func (m *Mod) handOverHull(ctx context.Context, corpID, officeID, stationID, charID, typeID int64) (int64, error) {
	var itemID, qty int64
	err := m.db.QueryRowContext(ctx, `
		SELECT itemID, quantity FROM entity
		 WHERE ownerID = ? AND locationID = ? AND typeID = ? AND flag IN (?, ?) AND quantity > 0
		 ORDER BY quantity
		 LIMIT 1`, corpID, officeID, typeID, corpDivSales, corpDivIndustry).Scan(&itemID, &qty)
	if err != nil {
		return 0, nil // none on hand
	}
	if qty <= 1 {
		res, err := m.db.ExecContext(ctx, `
			UPDATE entity SET ownerID = ?, locationID = ?, flag = 4 WHERE itemID = ? AND ownerID = ?`,
			charID, stationID, itemID, corpID)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, nil
		}
		return itemID, nil
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := evedb.ReduceEntityQuantity(ctx, tx, itemID, 1); err != nil {
		return 0, err
	}
	newID, err := evedb.CreateItem(ctx, tx, typeID, charID, stationID, 1)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return newID, nil
}

