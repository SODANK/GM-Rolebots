package rolebots

import (
	"context"

	evedb "gurimoon/db"
)

// A courier's cargo at risk.
//
// The core keeps a courier contract's goods in the issuer's escrow box at the
// pickup station; what the courier carries is an empty Plastic Wrap standing for
// them (db/courierdb.go AcceptCourierMissionDB). Left at that, a courier is worth
// nothing to a gank scout, a ransom asks only for the wrapper, and the ship's
// death costs nobody anything until the contract times out a week later. So the
// module reads the wrapper for what it stands for:
//
//   - a scan of the hold (gankStrike, the embodied gank scout) prices the goods
//     behind every wrapper aboard (courierCargoAboard);
//   - a cargo demand never takes a wrapper (takeableCargo, the jettison): handing it
//     over would strand the contract, so the pirate asks for ISK instead;
//   - a courier that dies with the wrapper aboard loses the goods with the ship:
//     they are spilled into the hold before the wreck is rolled (courierSpillIntoHold),
//     so they drop or burn and show on the killmail like any cargo, and the
//     contract then fails with the issuer paid the collateral (courierFailLost).

// courierLoad is one accepted contract whose wrapper rides in a given ship.
type courierLoad struct {
	missionID   int64
	crateID     int64
	containerID int64
	collateral  float64
}

// courierLoadsAboard lists the accepted contracts whose wrapper is in this ship, whoever
// accepted them.
func (m *Mod) courierLoadsAboard(ctx context.Context, shipID int64) []courierLoad {
	if shipID == 0 {
		return nil
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT cm.missionID, cm.craterID, COALESCE(cm.crateContainerID, 0), cm.collateral
		FROM couriermissions cm
		JOIN entity cr ON cr.itemID = cm.craterID
		WHERE cm.state = ? AND cr.locationID = ?`, evedb.CourierStateAccepted, shipID)
	if err != nil {
		rlogf("rolebots: courier loads aboard ship=%d: %v", shipID, err)
		return nil
	}
	defer rows.Close()
	var out []courierLoad
	for rows.Next() {
		var l courierLoad
		if rows.Scan(&l.missionID, &l.crateID, &l.containerID, &l.collateral) == nil {
			out = append(out, l)
		}
	}
	return out
}

// courierCargoAboard is the goods behind every courier wrapper in this ship, as scan lines:
// what a cargo scanner reading the package would price.
func (m *Mod) courierCargoAboard(ctx context.Context, shipID int64) []gankCargoItem {
	if shipID == 0 {
		return nil
	}
	rows, err := m.db.QueryContext(ctx, `
		SELECT e.typeID, COALESCE(e.quantity, 1)
		FROM couriermissions cm
		JOIN entity cr ON cr.itemID = cm.craterID AND cr.locationID = ?
		JOIN entity e ON e.locationID = cm.crateContainerID
		WHERE cm.state = ? AND cm.crateContainerID IS NOT NULL`, shipID, evedb.CourierStateAccepted)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []gankCargoItem
	for rows.Next() {
		var it gankCargoItem
		if rows.Scan(&it.TypeID, &it.Qty) == nil {
			out = append(out, it)
		}
	}
	return out
}

// shipCargoScan is a hold as a cargo scanner reads it: the loose cargo plus the goods behind
// any courier wrapper. The gank scouts price this.
func (m *Mod) shipCargoScan(ctx context.Context, shipID int64) ([]gankCargoItem, error) {
	items, err := evedb.GetShipCargoByShip(ctx, m.db, shipID)
	if err != nil {
		return nil, err
	}
	cargo := make([]gankCargoItem, 0, len(items))
	for _, it := range items {
		if it.TypeID == evedb.TypePlasticWrap {
			continue // priced by what it stands for, below
		}
		cargo = append(cargo, gankCargoItem{TypeID: it.TypeID, Qty: it.Quantity})
	}
	return append(cargo, m.courierCargoAboard(ctx, shipID)...), nil
}

// takeableCargo drops courier wrappers from a hold listing: the goods a pirate can be handed.
// Pure.
func takeableCargo(items []evedb.CargoItem) []evedb.CargoItem {
	out := items[:0:0]
	for _, it := range items {
		if it.TypeID != evedb.TypePlasticWrap {
			out = append(out, it)
		}
	}
	return out
}

// courierSpillIntoHold moves each load's escrowed goods into the dying ship's cargo hold and
// removes the wrapper, so the wreck roll (dropWreckLoot) and the killmail treat them as the
// cargo they are. Called by loseHull before the roll; the contracts are failed after it
// (courierFailLost). The goods change hands to the pilot carrying them, as a wreck's do.
func (m *Mod) courierSpillIntoHold(ctx context.Context, charID, shipID int64, loads []courierLoad) {
	for _, l := range loads {
		if l.containerID != 0 {
			if _, err := m.db.ExecContext(ctx, `
				UPDATE entity SET locationID = ?, flag = 5, ownerID = ?
				WHERE locationID = ?`, shipID, charID, l.containerID); err != nil {
				rlogf("rolebots: courier spill mission=%d: %v", l.missionID, err)
				continue
			}
		}
		if err := evedb.DeleteEntity(ctx, m.db, l.crateID); err != nil {
			rlogf("rolebots: courier wrapper %d: %v", l.crateID, err)
		}
	}
}

// courierFailLost fails the contracts whose goods went down with the ship. The escrow box is
// empty by now (courierSpillIntoHold), so the core's failure pays the issuer the collateral and
// returns nothing: the goods are in the wreck or gone. The pilot's own courier state, and with
// it the claim other couriers steer around, is dropped too. Called after loseHull's reset,
// which keeps courier state on purpose (idleData) and would otherwise leave it standing.
func (m *Mod) courierFailLost(ctx context.Context, charID int64, loads []courierLoad) {
	if len(loads) == 0 {
		return
	}
	lost := map[int64]bool{}
	for _, l := range loads {
		lost[l.missionID] = true
		if err := evedb.FailCourierMission(ctx, m.db, l.missionID); err != nil {
			rlogf("rolebots: fail lost courier mission=%d: %v", l.missionID, err)
			continue
		}
		m.logBot(charID, logError, "courier",
			"courier contract %d failed — the cargo went down with the ship; %s collateral forfeit",
			l.missionID, iskWords(l.collateral))
	}
	st, err := loadState(ctx, m.db, charID)
	if err != nil || st == nil || !lost[st.Data.CourierMissionID] {
		return
	}
	st.Data.CourierState = CourierState{}
	if err := saveState(ctx, m.db, st); err != nil {
		rlogf("rolebots: clear lost courier state %d: %v", charID, err)
	}
}
