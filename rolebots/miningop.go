package rolebots

import (
	"context"
)

// A mining op seats only an industrial to haul (haulerSeatSpec). Corporations
// run as many ops as they like: there is no ration on how often or how many.

// categoryAsteroid is invCategories 25: every ore and ice type.
const categoryAsteroid = 25

// haulerSeatSpec is the hauler's seat in a mining op: an industrial only.
// Recruiting asks for a hull in the band (hasSeatShipIn), the fit pipeline
// follows it (seatMatchesJob), and gangSeatReady excuses any other hull.
var haulerSeatSpec = seatSpec{Role: RoleHauler, HullMin: ClassIndustrial, HullMax: ClassIndustrial}

// isHaulerRole reports whether a fleet role carries the op's ore.
func isHaulerRole(role string) bool {
	return role == RoleHauler || role == RoleTrader
}

// recruitsHaveHauler reports whether a formation's picks seat anyone to haul.
func recruitsHaveHauler(picks []gangRecruitPick) bool {
	for _, p := range picks {
		if isHaulerRole(p.role) {
			return true
		}
	}
	return false
}

// narrowToHaulerSeat cuts a seated hauler's cargo candidates to the seat's
// hull band. If none is in band the list is returned whole, and
// gangSeatReady judges the hull picked. Other pilots and jobs pass through.
func (m *Mod) narrowToHaulerSeat(ctx context.Context, charID int64, job string, cands []*fitCandidate) []*fitCandidate {
	if job != JobTrade || len(cands) == 0 {
		return cands
	}
	s, ok := m.seatSpecFor(ctx, charID)
	if !ok || !isHaulerRole(s.Role) {
		return cands
	}
	byID, _, err := m.loadHullProfiles(ctx)
	if err != nil {
		return cands
	}
	in := cands[:0:0]
	for _, c := range cands {
		if h := byID[c.t.Fit.HullTypeID]; h != nil && hullInBand(h.Class, s) {
			in = append(in, c)
		}
	}
	if len(in) == 0 {
		return cands
	}
	return in
}

// gangStrayCanSystem finds ore the op left in a system other than its current
// site, after a belt move or a Director move. gangCansAt reads one system, so
// haulers never return to it. Returns the system with the oldest such ore and
// its m3 there, or 0 when there is none.
func (m *Mod) gangStrayCanSystem(ctx context.Context, gangID, siteSystemID int64) (int64, float64) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT c.canItemID, c.systemID,
		       CASE WHEN c.firstCreatedAt > 0 AND c.firstCreatedAt < c.createdAt
		            THEN c.firstCreatedAt ELSE c.createdAt END AS q
		FROM rolebot_gang_cans c
		JOIN entity e ON e.itemID = c.canItemID
		WHERE c.gangID = ? AND c.systemID <> ?
		ORDER BY q`, gangID, siteSystemID)
	if err != nil {
		rlogf("rolebots: stray cans for gang %d: %v", gangID, err)
		return 0, 0
	}
	type can struct{ id, sys int64 }
	var cans []can
	for rows.Next() {
		var c can
		var q int64
		if rows.Scan(&c.id, &c.sys, &q) == nil {
			cans = append(cans, c)
		}
	}
	rows.Close()
	var pick int64
	total := 0.0
	for _, c := range cans {
		if pick != 0 && c.sys != pick {
			continue
		}
		used, err := m.canUsedM3(ctx, c.id)
		if err != nil || used <= 0 {
			continue
		}
		pick = c.sys
		total += used
	}
	return pick, total
}
