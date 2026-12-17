package rolebots

// Bot courier contract acceptance and delivery.
// A bot scans the available courier contracts, filters by volume, collateral and route,
// picks the best reward per jump, flies to the pickup, accepts, hauls and delivers.
// The collateral is real ISK at risk, so courier tasks are non-interruptible.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	evedb "gurimoon/db"
)

// ── activity & config ─────────────────────────────────────────────────────

const ActCourier = "courier"

// openCouriers returns every posted contract in the game, shared across the roster for a
// minute. The question is table-wide, so asking it per pilot would repeat the same query.
func (m *Mod) openCouriers(ctx context.Context) ([]evedb.CourierListing, error) {
	sctx, cancel := snapContext(ctx)
	defer cancel()
	shared, err := snapshotFor(snapKey("couriers-open"), time.Minute, func() ([]evedb.CourierListing, error) {
		return evedb.ListAllAvailableCouriers(sctx, m.db)
	})
	if err != nil {
		return nil, err
	}
	out := make([]evedb.CourierListing, len(shared))
	copy(out, shared)
	return out, nil
}

// courierAcceptMinISKPerJump is the default minimum reward per jump to accept a contract.
// The server_settings key courier.acceptMinISKPerJump overrides it.
const courierAcceptMinISKPerJump = 8000.0

// courierMaxJumps is the maximum total jumps (pickup to drop) a bot will accept.
const courierMaxJumps = 30

// ── opportunity probe ─────────────────────────────────────────────────────

// courierOpportunity checks whether any available courier contract passes this bot's
// filters. It returns a value above 0 if something is worth hauling.
func courierOpportunity(m *Mod, ctx context.Context, b *botRun) (float64, string) {
	if b.StationID == 0 {
		return 0, "in space"
	}

	// A trade ship is needed. canWorkJob checks skills and grid with no wallet and no side
	// effects; selectFitForActivity would log an upgrade and return a purchase proposal.
	if ok, err := m.canWorkJob(ctx, b.CharID, JobTrade); err != nil || !ok {
		return 0, "no hauler fit"
	}

	contracts, err := m.openCouriers(ctx)
	if err != nil {
		return 0, "db error"
	}
	if len(contracts) == 0 {
		return 0, "no contracts available"
	}
	// The same pick the planner makes (courierBest), so "worth doing" here is a contract the
	// planner will then find.
	best, why, err := m.courierBest(ctx, b, contracts)
	if err != nil {
		return 0, "no route data"
	}
	if best == nil {
		return 0, "no contracts worth taking (" + why + ")"
	}
	return 1.0 + best.score/100000, fmt.Sprintf("%.0f ISK/jump best contract", best.score)
}

// ── planner ───────────────────────────────────────────────────────────────

// courierAcceptPlan picks the best available contract and starts travel to the pickup
// station.
func (m *Mod) courierAcceptPlan(ctx context.Context, b *botRun) error {
	st := b.State
	st.Activity = ActCourier

	// A hauler is required: the trader's fit (jobFor), flown as a courier, so a fetch or a purchase
	// resumes courier work rather than trading.
	ready, err := m.ensureActivityShip(ctx, b, ActCourier)
	if err != nil {
		return err
	}
	if !ready {
		return nil // procurement kicked off
	}

	contracts, err := m.openCouriers(ctx)
	if err != nil {
		return fmt.Errorf("listing courier contracts: %w", err)
	}
	best, why, err := m.courierBest(ctx, b, contracts)
	if err != nil {
		return err
	}
	if best == nil {
		return fmt.Errorf("%w: no courier contracts pass the filters (%s)", errNoFitAvailable, why)
	}

	// Record the contract being pursued.
	st.Data.CourierMissionID = best.listing.MissionID
	st.Data.CourierPickupStation = best.listing.PickupStationID
	st.Data.CourierDropStation = best.listing.DropStationID
	st.Data.CourierReward = best.listing.TotalReward
	st.Data.CourierCollateral = best.listing.Collateral
	st.Data.CourierVolumeM3 = best.listing.Volume

	m.logBot(b.CharID, logInfo, "courier",
		"accepting contract %d: %.0f ISK reward, %.0f ISK collateral, %.0f m³, %d jumps (%.0f ISK/jump after a %.0f%% loss risk)",
		best.listing.MissionID, best.listing.TotalReward, best.listing.Collateral,
		best.listing.Volume, best.jumps, best.score, best.risk*100)

	// Resolve the pickup station's system.
	pickupSysID := m.stationSystemOf(ctx, best.listing.PickupStationID)

	// Travel to the pickup station.
	return m.beginTravel(ctx, b, pickupSysID, best.listing.PickupStationID,
		string(TaskCourierPickup))
}

// ── steps ─────────────────────────────────────────────────────────────────

// courierStep dispatches the current courier phase.
func (m *Mod) courierStep(ctx context.Context, b *botRun) (bool, error) {
	st := b.State
	d := &st.Data
	now := clock.Unix()

	switch TaskKind(st.Phase) {
	case TaskCourierPickup:
		// Docked at pickup: accept the contract.
		if b.StationID != d.CourierPickupStation {
			// Not at the right station: travel there.
			sysID := m.stationSystemOf(ctx, d.CourierPickupStation)
			return true, m.beginTravel(ctx, b, sysID, d.CourierPickupStation,
				string(TaskCourierPickup))
		}

		// A dispatch released on the way (corpdispatch.go) is not taken up.
		if m.dispatchReleased(ctx, d.CourierMissionID, b.CharID) {
			m.logBot(b.CharID, logInfo, "courier", "contract %d was taken off it — standing down", d.CourierMissionID)
			m.clearCourierState(st)
			return true, saveState(ctx, m.db, st)
		}
		corpID, _ := evedb.GetCharCorpID(ctx, m.db, b.CharID)
		crateID, err := evedb.AcceptCourierMissionDB(ctx, m.db,
			d.CourierMissionID, b.CharID, corpID, true)
		if err != nil {
			m.logBot(b.CharID, logError, "courier",
				"accept mission %d failed: %v — aborting", d.CourierMissionID, err)
			// Contract gone (someone else took it): go idle.
			m.clearCourierState(st)
			return true, saveState(ctx, m.db, st)
		}

		d.CourierCrateID = crateID
		d.CourierLoadTries = 0
		m.logBot(b.CharID, logInfo, "courier",
			"accepted contract %d, crate %d — loading for the drop", d.CourierMissionID, crateID)

		// Dwell briefly, then load and travel to the drop station (TaskCourierHaul). The load is
		// checked there, so a package that will not go into the hold is never flown without.
		st.Phase = string(TaskCourierHaul)
		d.LegEndsAt = now + 15 // 15s dwell at pickup
		return true, saveState(ctx, m.db, st)

	case TaskCourierHaul:
		// Waiting at pickup before departure.
		if now < d.LegEndsAt {
			return false, nil
		}
		// The package goes in the hold first: delivery checks it is at the drop station, so a
		// trip without it is a trip for nothing.
		if !m.courierCrateAboard(ctx, b, d.CourierCrateID) {
			if err := m.courierLoadCrate(ctx, b, d.CourierCrateID); err != nil {
				d.CourierLoadTries++
				if d.CourierLoadTries >= courierMaxLoadTries {
					m.logBot(b.CharID, logError, "courier",
						"could not load package %d for contract %d after %d tries (%v) — giving the contract up",
						d.CourierCrateID, d.CourierMissionID, d.CourierLoadTries, err)
					if ferr := evedb.FailCourierMission(ctx, m.db, d.CourierMissionID); ferr != nil {
						rlogf("rolebots: give up courier mission=%d: %v", d.CourierMissionID, ferr)
					}
					m.clearCourierState(st)
					return true, saveState(ctx, m.db, st)
				}
				m.logBot(b.CharID, logWarn, "courier",
					"package %d would not load (%v) — trying again shortly", d.CourierCrateID, err)
				d.LegEndsAt = now + 60
				return false, saveState(ctx, m.db, st)
			}
		}
		// Travel to the drop station.
		dropSysID := m.stationSystemOf(ctx, d.CourierDropStation)
		return true, m.beginTravel(ctx, b, dropSysID, d.CourierDropStation,
			string(TaskCourierDeliver))

	case TaskCourierDeliver:
		// Docked at drop: deliver the package.
		if b.StationID != d.CourierDropStation {
			sysID := m.stationSystemOf(ctx, d.CourierDropStation)
			return true, m.beginTravel(ctx, b, sysID, d.CourierDropStation,
				string(TaskCourierDeliver))
		}

		err := evedb.DeliverCourierMissionDB(ctx, m.db,
			d.CourierMissionID, b.CharID, b.StationID)
		if err != nil {
			m.logBot(b.CharID, logError, "courier",
				"deliver mission %d failed: %v", d.CourierMissionID, err)
			// Contract gone: go idle.
			m.clearCourierState(st)
			return true, saveState(ctx, m.db, st)
		}

		m.logBot(b.CharID, logInfo, "courier",
			"delivered contract %d — earned %.0f ISK reward + %.0f ISK collateral returned",
			d.CourierMissionID, d.CourierReward, d.CourierCollateral)

		m.clearCourierState(st)
		return true, saveState(ctx, m.db, st)

	default:
		rlogf("rolebots: courier: unknown phase %q for charID=%d", st.Phase, b.CharID)
		m.clearCourierState(st)
		return true, saveState(ctx, m.db, st)
	}
}

// clearCourierState resets the courier fields and returns to idle.
func (m *Mod) clearCourierState(st *SimState) {
	st.Activity = ""
	st.Phase = string(TaskIdle)
	st.Data.CourierMissionID = 0
	st.Data.CourierPickupStation = 0
	st.Data.CourierDropStation = 0
	st.Data.CourierReward = 0
	st.Data.CourierCollateral = 0
	st.Data.CourierVolumeM3 = 0
	st.Data.CourierCrateID = 0
}

// ── helpers ───────────────────────────────────────────────────────────────

// shipCargoCapacity returns the cargo capacity of the bot's current ship in m3, the
// fitted number the core checks a player's cargo move against. dgmTypeAttributes 38 alone
// is not enough: most hulls carry the value only as invTypes.capacity.
func (m *Mod) shipCargoCapacity(ctx context.Context, b *botRun) float64 {
	if b.ShipID == 0 {
		return 0
	}
	var shipTypeID int64
	if m.db.QueryRowContext(ctx,
		`SELECT typeID FROM entity WHERE itemID = ?`, b.ShipID).Scan(&shipTypeID) != nil {
		return 0
	}
	cap, _ := evedb.GetShipCargoCapacityFitted(ctx, m.db, shipTypeID, b.ShipID)
	return cap
}

// courierStationSystems resolves every pickup station in the listing to its solar system
// in one query, so the plan's loop reads a map instead of querying per contract.
func (m *Mod) courierStationSystems(ctx context.Context, contracts []evedb.CourierListing) map[int64]int64 {
	out := map[int64]int64{}
	if len(contracts) == 0 {
		return out
	}
	ids := make([]int64, 0, len(contracts))
	seen := map[int64]bool{}
	for _, c := range contracts {
		if !seen[c.PickupStationID] {
			seen[c.PickupStationID] = true
			ids = append(ids, c.PickupStationID)
		}
	}
	rows, err := m.db.QueryContext(ctx,
		`SELECT stationID, COALESCE(solarSystemID, 0) FROM staStations WHERE stationID IN (`+
			placeholders(len(ids))+`)`, int64Args(ids)...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st, sys int64
		if rows.Scan(&st, &sys) == nil && sys != 0 {
			out[st] = sys
		}
	}
	return out
}

// courierRoute returns the systems from one system to another under r, the bot's own travel rules,
// hauler's danger price included (travelRulesFor), so a contract is judged on the road the bot
// would really fly. nil with ok for a same-system contract; ok false when there is no road. A
// Dijkstra per call: pickCourier asks it only of contracts that could still be the best.
func (m *Mod) courierRoute(ctx context.Context, r travelRules, fromSys, toSys int64) (path []int64, ok bool) {
	if fromSys == 0 || toSys == 0 {
		return nil, false
	}
	if fromSys == toSys {
		return nil, true
	}
	path, err := m.route(ctx, fromSys, toSys, r)
	if err != nil || len(path) == 0 {
		return nil, false
	}
	return path, true
}

// ── the pick ──────────────────────────────────────────────────────────────

// courierLossPerDanger is the chance of losing the cargo per unit of a lane's recorded
// violence (laneDanger), and courierMaxLoss caps a route's total: a courier prices the gates
// it must cross against the collateral it would forfeit there.
const (
	courierLossPerDanger = 0.03
	courierMaxLoss       = 0.6
	// courierExpirySlackSec is the margin a pick keeps under the contract's deadline.
	courierExpirySlackSec = 15 * 60
)

// courierPick is one contract the pilot could fly, scored.
type courierPick struct {
	listing evedb.CourierListing
	jumps   int     // pickup to drop
	risk    float64 // chance of losing the cargo on the way (courierRouteRisk)
	score   float64 // expected ISK per jump, the leg to the pickup included
}

// courierRouteRisk is the chance of losing the cargo along path, from the week's gate kills
// (laneDanger). Pure apart from the gate-kill cache the route search primed.
func courierRouteRisk(from int64, path []int64) float64 {
	risk := 0.0
	prev := from
	for _, sys := range path {
		risk += courierLossPerDanger * gateDangerBetween(prev, sys)
		prev = sys
	}
	if risk > courierMaxLoss {
		risk = courierMaxLoss
	}
	return risk
}

// courierScore is a contract's expected ISK per jump: the reward less the collateral the route
// may cost, over every jump flown, the leg to the pickup included. A same-system contract counts
// one leg, so it is worth doing for what it pays. Pure.
func courierScore(reward, collateral, risk float64, jumps, pickupJumps int) float64 {
	legs := jumps + pickupJumps
	if legs < 1 {
		legs = 1
	}
	return (reward*(1-risk) - collateral*risk) / float64(legs)
}

// courierCand is a contract that has passed every gate a route is not needed for.
type courierCand struct {
	listing     evedb.CourierListing
	pickupSys   int64
	dropSys     int64
	pickupJumps int
	bound       float64 // the most it can score whatever its route turns out to be
	order       int     // its place in the listing, which settles a tie
}

// courierGates remembers the gates between two systems on the bare map: static, so a pair is walked
// once for the whole roster. Dropped whole past courierGatesMax.
var (
	courierGatesMu sync.Mutex
	courierGates   = map[[2]int64]int{}
)

const courierGatesMax = 50_000

// courierMinJumps is the fewest gates between two systems, which no pilot's own road can undercut;
// ok is false when there are none. It is a gate count where a pilot's reach is a price
// (systemsWithin). walks holds the maps this search has already made.
func (m *Mod) courierMinJumps(ctx context.Context, from, to int64, walks map[int64]map[int64]int) (int, bool) {
	if from == to {
		return 0, true
	}
	k := [2]int64{from, to}
	courierGatesMu.Lock()
	n, ok := courierGates[k]
	courierGatesMu.Unlock()
	if ok {
		return n, true
	}
	if walks[from] == nil {
		dist, err := m.corpJumpMap(ctx, from)
		if err != nil {
			return 1, true // unknown: the route search has the answer
		}
		walks[from] = dist
	}
	if n, ok = walks[from][to]; !ok {
		return 0, false
	}
	courierGatesMu.Lock()
	if len(courierGates) >= courierGatesMax {
		courierGates = map[[2]int64]int{}
	}
	courierGates[k] = n
	courierGatesMu.Unlock()
	return n, true
}

// pickCourier returns the best-scoring contract, asking score (which routes it) only of those that
// could still win: the candidates are taken by their bound, and the first one that cannot pay floor
// or beat the pick so far ends the search. score returns nil for a contract that will not do.
// unpaid is how many the floor ended the search on. The pick is the one a full search makes. Pure
// given score.
func pickCourier(cands []courierCand, floor float64, score func(courierCand) *courierPick) (best *courierPick, unpaid int) {
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].bound > cands[j].bound })
	bestOrder := 0
	for i, c := range cands {
		if c.bound < floor {
			return best, len(cands) - i
		}
		if best != nil && c.bound < best.score {
			break
		}
		p := score(c)
		if p == nil {
			continue
		}
		if best == nil || p.score > best.score || (p.score == best.score && c.order < bestOrder) {
			best, bestOrder = p, c.order
		}
	}
	return best, 0
}

// courierInTime reports whether a trip of legs jumps lands before the contract expires, with
// slack. A contract with no deadline is always in time. Pure.
func courierInTime(now, expires int64, legs int, alignSec float64) bool {
	if expires <= 0 {
		return true
	}
	if alignSec <= 0 {
		alignSec = alignUnknownSec
	}
	perLeg := float64(jumpLegMaxSec) + alignSec*alignLegFactor
	return now+int64(float64(legs)*perLeg)+courierExpirySlackSec <= expires
}

// courierBest is the contract this pilot would take now, or nil with a tally of why none
// passed. courierOpportunity and courierAcceptPlan both ask it, so the probe never promises a
// contract the planner then cannot find.
func (m *Mod) courierBest(ctx context.Context, b *botRun, contracts []evedb.CourierListing) (*courierPick, string, error) {
	return m.courierPickFor(ctx, b, contracts, false)
}

// courierPickFor is courierBest's search. anyPay drops the pay floor: a contract the
// corporation sends the pilot on (corpdispatch.go) is flown for what it pays.
func (m *Mod) courierPickFor(ctx context.Context, b *botRun, contracts []evedb.CourierListing, anyPay bool) (*courierPick, string, error) {
	var balance float64
	m.db.QueryRowContext(ctx,
		`SELECT balance FROM character_ WHERE characterID = ?`,
		b.CharID).Scan(&balance)
	spend := spendable(balance)

	cargoM3 := m.shipCargoCapacity(ctx, b)
	if cargoM3 <= 0 {
		cargoM3 = 5000 // not boarded: an estimate
	}
	minISK := courierAcceptMinISKPerJump
	if vs, ok, _ := evedb.GetServerSetting(ctx, m.db, "courier.acceptMinISKPerJump"); ok {
		if v, err := strconv.ParseFloat(vs, 64); err == nil && v > 0 {
			minISK = v
		}
	}
	// Skip contracts other pilots are already flying for: the accept happens at the pickup
	// station, so all but the first pilot would arrive to find it taken.
	claimed := m.claimedCouriers(ctx, b.CharID)
	// The pilot's own horizon (reach) is the reachability test and gives the length of the
	// leg to the pickup, which the score includes.
	reach, err := m.reachFrom(ctx, b.SystemID, rulesForBot(b))
	if err != nil {
		return nil, "", err
	}
	stationSys := m.courierStationSystems(ctx, contracts)
	alignSec := 0.0
	if b.ShipID != 0 {
		alignSec = m.shipAlignSec(ctx, b.ShipID)
	}
	now := clock.Unix()

	var nSelf, nPriv, nClaim, nVol, nCollat, nReach, nRoute, nLate, nPay int
	var cands []courierCand
	walks := map[int64]map[int64]int{}
	for i, c := range contracts {
		switch {
		case c.IssuerID == b.CharID:
			nSelf++
			continue
		case !evedb.CourierVisibleTo(c.AssigneeID, b.CharID, b.CorpID):
			// Made out to somebody else: the core refuses anyone else's accept.
			nPriv++
			continue
		case claimed[c.MissionID] != 0:
			nClaim++
			continue
		case c.Volume > cargoM3:
			nVol++
			continue
		case c.Collateral > spend:
			nCollat++
			continue
		}
		pickupSys := stationSys[c.PickupStationID]
		pickupJumps, ok := reach[pickupSys]
		if !ok {
			nReach++
			continue
		}
		// A drop outside the pilot's horizon has no road from the pickup either: both run on its rules.
		dropSys := m.stationSystemOf(ctx, c.DropStationID)
		if _, ok := reach[dropSys]; !ok {
			nRoute++
			continue
		}
		least, ok := m.courierMinJumps(ctx, pickupSys, dropSys, walks)
		if !ok || least > courierMaxJumps {
			nRoute++
			continue
		}
		if !courierInTime(now, c.DateExpires, least+pickupJumps, alignSec) {
			nLate++
			continue
		}
		cands = append(cands, courierCand{listing: c, pickupSys: pickupSys, dropSys: dropSys, pickupJumps: pickupJumps,
			bound: courierScore(c.TotalReward, c.Collateral, 0, least, pickupJumps), order: i})
	}
	floor := minISK
	if anyPay {
		floor = math.Inf(-1)
	}
	var rules travelRules
	if len(cands) > 0 {
		rules = m.travelRulesFor(ctx, b)
		m.primeGateDanger(ctx, rules)
	}
	best, unpaid := pickCourier(cands, floor, func(c courierCand) *courierPick {
		path, ok := m.courierRoute(ctx, rules, c.pickupSys, c.dropSys)
		if !ok || len(path) > courierMaxJumps {
			nRoute++
			return nil
		}
		if !courierInTime(now, c.listing.DateExpires, len(path)+c.pickupJumps, alignSec) {
			nLate++
			return nil
		}
		risk := courierRouteRisk(c.pickupSys, path)
		score := courierScore(c.listing.TotalReward, c.listing.Collateral, risk, len(path), c.pickupJumps)
		if score < floor {
			nPay++
			return nil
		}
		return &courierPick{listing: c.listing, jumps: len(path), risk: risk, score: score}
	})
	nPay += unpaid
	why := fmt.Sprintf("%d own/%d private/%d claimed/%d vol/%d collat/%d reach/%d route/%d late/%d pay",
		nSelf, nPriv, nClaim, nVol, nCollat, nReach, nRoute, nLate, nPay)
	return best, why, nil
}

// ── the package ───────────────────────────────────────────────────────────

// courierMaxLoadTries is how many times a pilot tries to get a package into its hold before it
// gives the contract up rather than fly without it.
const courierMaxLoadTries = 3

// courierCrateAboard reports whether the package rides in the pilot's ship.
func (m *Mod) courierCrateAboard(ctx context.Context, b *botRun, crateID int64) bool {
	if crateID == 0 || b.ShipID == 0 {
		return false
	}
	var loc int64
	err := m.db.QueryRowContext(ctx, `SELECT locationID FROM entity WHERE itemID = ?`, crateID).Scan(&loc)
	return err == nil && loc == b.ShipID
}

// courierLoadCrate moves the package into the pilot's hold from where it stands in this station:
// its hangar, or the hold of another of its ships docked here. An error when it did not land.
func (m *Mod) courierLoadCrate(ctx context.Context, b *botRun, crateID int64) error {
	if b.ShipID == 0 || b.StationID == 0 {
		return fmt.Errorf("not docked in a ship")
	}
	if st := m.courierCrateStation(ctx, crateID); st != b.StationID {
		return fmt.Errorf("the package is not at this station")
	}
	if err := m.moveItemToCargo(ctx, b, crateID); err != nil {
		return err
	}
	if !m.courierCrateAboard(ctx, b, crateID) {
		return fmt.Errorf("the package did not move")
	}
	return nil
}

// courierCrateStation is the station the package sits in: its hangar location, or the station
// the ship holding it is docked at. 0 when it is in space or gone.
func (m *Mod) courierCrateStation(ctx context.Context, crateID int64) int64 {
	var loc int64
	if err := m.db.QueryRowContext(ctx, `SELECT locationID FROM entity WHERE itemID = ?`, crateID).Scan(&loc); err != nil {
		return 0
	}
	if inStationBand(loc) {
		return loc
	}
	var parent int64
	if err := m.db.QueryRowContext(ctx, `SELECT locationID FROM entity WHERE itemID = ?`, loc).Scan(&parent); err != nil {
		return 0
	}
	if inStationBand(parent) {
		return parent
	}
	return 0
}

// courierResumeDue picks a contract this pilot holds back up after its trip was dropped: a ship
// lost (loseHull), a ship fetched or bought, a halt released. The courier state survives the
// reset on purpose (idleData) because the collateral is still on the line. Accepted with the
// package at hand: back to hauling it. Not accepted yet, or settled: the state is dropped and
// the pilot plans afresh.
func (m *Mod) courierResumeDue(ctx context.Context, b *botRun) (bool, error) {
	st := b.State
	d := &st.Data
	if d.CourierMissionID == 0 {
		return false, nil
	}
	var state int
	var acceptorID, crateID, dropStation int64
	err := m.db.QueryRowContext(ctx, `
		SELECT state, COALESCE(acceptorID, 0), COALESCE(craterID, 0), dropStationID
		FROM couriermissions WHERE missionID = ?`, d.CourierMissionID).Scan(&state, &acceptorID, &crateID, &dropStation)
	if err != nil || state != evedb.CourierStateAccepted || acceptorID != b.CharID {
		// Never accepted (the pick was dropped on the way), or done with: nothing to carry.
		d.CourierState = CourierState{}
		return false, saveState(ctx, m.db, st)
	}
	at := m.courierCrateStation(ctx, crateID)
	aboard := m.courierCrateAboard(ctx, b, crateID)
	if !aboard && at == 0 {
		// Accepted, but the package is neither in a station nor in this ship: it went with a
		// hull this module did not see die. The contract is lost; settle it now.
		m.logBot(b.CharID, logError, "courier",
			"the package for contract %d is gone — failing the contract", d.CourierMissionID)
		if ferr := evedb.FailCourierMission(ctx, m.db, d.CourierMissionID); ferr != nil {
			rlogf("rolebots: fail lost courier mission=%d: %v", d.CourierMissionID, ferr)
		}
		m.clearCourierState(st)
		return true, saveState(ctx, m.db, st)
	}
	// A hauler under it first: the package is no use in a pod.
	st.Activity = ActCourier
	ready, err := m.ensureActivityShip(ctx, b, ActCourier)
	if err != nil || !ready {
		return true, err
	}
	d.CourierCrateID = crateID
	d.CourierDropStation = dropStation
	m.logBot(b.CharID, logInfo, "courier", "picking contract %d back up", d.CourierMissionID)
	if m.courierCrateAboard(ctx, b, crateID) {
		return true, m.beginTravel(ctx, b, m.stationSystemOf(ctx, dropStation), dropStation,
			string(TaskCourierDeliver))
	}
	// Fetch the package from where it waits; the haul step loads it and sets off.
	d.LegEndsAt = 0
	return true, m.beginTravel(ctx, b, m.stationSystemOf(ctx, at), at, string(TaskCourierHaul))
}

// inStationBand reports whether an itemID is a station's: the band every station ID falls in. Pure.
func inStationBand(id int64) bool { return id >= stationBandFirst && id < stationBandPastLast }

// detailCourier is the panel's line for a courier task: the contract, what it pays and what it
// stakes, and where the package goes.
func detailCourier(m *Mod, ctx context.Context, st *SimState) string {
	d := st.Data
	if d.CourierMissionID == 0 {
		return ""
	}
	return fmt.Sprintf("contract %d to %s — %s reward, %s collateral at stake",
		d.CourierMissionID, m.nameOfStation(ctx, d.CourierDropStation),
		iskWords(d.CourierReward), iskWords(d.CourierCollateral))
}
