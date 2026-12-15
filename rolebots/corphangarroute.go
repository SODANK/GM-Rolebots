package rolebots

import (
	"context"
	"math"
	"slices"
	"time"

	evedb "gurimoon/db"
)

// Which hangar a thing belongs in.
//
// Everything that puts goods into a corporation office asks here: a member handing in loot, a
// hauler unloading, a job's output, the sorter going over the shelves. The answer is the fixed
// layout (corphangarlayout.go) plus what the corporation is waiting for (hangarBook). Goods with a
// use inside the corporation go to the department that uses them, goods meant for the market go to
// Sales, and Sales is where anything nobody asked for ends up.

// hangarItem is what the routing needs to know about a stack.
type hangarItem struct {
	TypeID, GroupID, CatID int64
	Copy                   bool // a blueprint copy rather than an original
}

// Bulk is ore and minerals: raw material, whose home is Industry until the ore desk
// decides to sell some.
func (it hangarItem) Bulk() bool { return it.CatID == catAsteroid || it.GroupID == groupMineral }

// Print is any blueprint.
func (it hangarItem) Print() bool { return it.CatID == catBlueprint }

// Gear is what a pilot flies or fits.
func (it hangarItem) Gear() bool {
	return it.CatID == catShip || it.CatID == catModule || it.CatID == catCharge || it.CatID == catDrone
}

// printDivision is where a blueprint is shelved. Pure.
func printDivision(isCopy bool) int64 {
	if isCopy {
		return corpDivCopies
	}
	return corpDivOriginals
}

// hangarBook is what one corporation is waiting for, read once per pass.
type hangarBook struct {
	Human bool // a person chairs it
	// Asked is the hangar an open requisition wants a type in, by (station, type).
	Asked map[[2]int64]int64
	// Trade is the types the Trade desk bought to resell at a station.
	Trade map[[2]int64]bool
	// Yard is one kit's worth of every type the corporation's kits use: what the Fleet Yard keeps.
	Yard map[int64]int64
	// Parts is what the corporation's capital programs are built from.
	Parts map[int64]bool
	// Input is every type some blueprint consumes.
	Input map[int64]bool
	// Work is what the builders at a station use. Read on demand.
	Work func(stationID int64) stationWork
}

// stationWork is what the open work at one Industry base takes: every type it uses, and how many
// units of each its Industry hangar is still short of.
type stationWork struct {
	Uses  map[int64]bool
	Short map[int64]int64
}

func (b *hangarBook) work(stationID, typeID int64) (short int64, used bool) {
	if b.Work == nil {
		return 0, false
	}
	w := b.Work(stationID)
	return w.Short[typeID], w.Uses[typeID]
}

// hangarForItem is where goods arriving at an office go. yardHeld is how much of the type its Fleet
// Yard already holds. Pure over the book.
func hangarForItem(b *hangarBook, it hangarItem, stationID, yardHeld int64) int64 {
	if it.Print() {
		return printDivision(it.Copy)
	}
	if f := b.Asked[[2]int64{stationID, it.TypeID}]; flagDiv(f) > 0 {
		return f
	}
	if short, _ := b.work(stationID, it.TypeID); it.Bulk() || short > 0 || b.Parts[it.TypeID] {
		return corpDivIndustry
	}
	if it.Gear() && yardHeld < b.Yard[it.TypeID] {
		return corpDivYard
	}
	return corpDivSales
}

// hangarResort is where the sorter sends a stack that already stands in a division, and how much of
// it (0 = it stays). Pure over the book.
//
// Goods leave Sales only when something waits for them. Under a person's chair the sorter is
// gentler still: it never takes anything out of the Fleet Yard or Industry but a blueprint. Raw
// material bought or handed in goes to Industry under either; the ore desk decides what is sold.
func hangarResort(b *hangarBook, it hangarItem, flag, stationID, qty int64) (to, units int64) {
	key := [2]int64{stationID, it.TypeID}
	if it.Print() {
		home := printDivision(it.Copy)
		if flag == home || (flag == corpDivSales && b.Trade[key]) {
			return flag, 0
		}
		return home, qty
	}
	short, used := b.work(stationID, it.TypeID)
	switch flag {
	case corpDivSales:
		switch {
		case b.Trade[key]:
			return flag, 0
		case it.Bulk():
			return corpDivIndustry, qty
		case short > 0:
			return corpDivIndustry, min(short, qty)
		case b.Parts[it.TypeID]:
			return corpDivIndustry, qty
		}
		return flag, 0
	case corpDivIndustry:
		if b.Human || used || b.Parts[it.TypeID] || it.Bulk() || (b.Input[it.TypeID] && !it.Gear()) {
			return flag, 0
		}
		if it.Gear() && b.Yard[it.TypeID] > 0 {
			return corpDivYard, qty
		}
		return corpDivSales, qty
	case corpDivYard:
		if b.Human {
			return flag, 0
		}
		if it.Bulk() {
			return corpDivIndustry, qty
		}
		// With no kit planned there is nothing to tell surplus from stock by: leave it.
		if it.Gear() && (len(b.Yard) == 0 || b.Yard[it.TypeID] > 0) {
			return flag, 0
		}
		return corpDivSales, qty
	case corpDivOriginals, corpDivCopies:
		if it.Bulk() || short > 0 {
			return corpDivIndustry, qty
		}
		if it.Gear() && b.Yard[it.TypeID] > 0 {
			return corpDivYard, qty
		}
		return corpDivSales, qty
	}
	return flag, 0
}

// loadHangarBook reads what a corporation is waiting for.
func (m *Mod) loadHangarBook(ctx context.Context, corpID int64) (*hangarBook, error) {
	b := &hangarBook{Asked: map[[2]int64]int64{}, Trade: map[[2]int64]bool{}, Yard: map[int64]int64{}}
	_, b.Human = humanChaired(corpID)

	rows, err := m.db.QueryContext(ctx, `
		SELECT destStationID, typeID, destFlag FROM rolebot_corp_requisition
		 WHERE corporationID = ? AND status IN ('open', 'bidding', 'buying') AND qtyDone < qty AND destFlag <> ?`,
		corpID, corpDivSales)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st, t, f int64
		if rows.Scan(&st, &t, &f) == nil {
			b.Asked[[2]int64{st, t}] = f
		}
	}
	rows.Close()
	rows, err = m.db.QueryContext(ctx, `
		SELECT DISTINCT destStationID, typeID FROM rolebot_corp_requisition
		 WHERE corporationID = ? AND requester = ? AND refKind <> ? AND destFlag = ? AND (qtyDone > 0 OR status IN ('open', 'buying'))`,
		corpID, reqTrade, refGooSale, corpDivSales)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st, t int64
		if rows.Scan(&st, &t) == nil {
			b.Trade[[2]int64{st, t}] = true
		}
	}
	rows.Close()

	kits, err := m.corpKits(ctx, corpID, "")
	if err != nil {
		return nil, err
	}
	for _, k := range kits {
		for t, q := range kitParts(k.Fit) {
			b.Yard[t] = max(b.Yard[t], q)
		}
	}
	b.Parts = m.programGoods(ctx, corpID)
	b.Input = m.blueprintInputs(ctx)

	factory, factoryOffice := m.corpFactoryOffice(ctx, corpID)
	bases := m.industryBaseStations(ctx, corpID)
	cache := map[int64]stationWork{}
	b.Work = func(stationID int64) stationWork {
		if w, ok := cache[stationID]; ok {
			return w
		}
		w := stationWork{Uses: map[int64]bool{}, Short: map[int64]int64{}}
		cache[stationID] = w
		if stationID != factory && !slices.Contains(bases, stationID) {
			return w
		}
		office := m.officeAt(ctx, corpID, stationID)
		if office == 0 {
			return w
		}
		if bills, err := m.corpOrderBills(ctx, corpID, stationID); err == nil {
			for _, bill := range bills {
				for t, n := range bill {
					w.Uses[t] = true
					w.Short[t] += n
				}
			}
		}
		held := m.divisionHeld(ctx, corpID, office, corpDivIndustry)
		for t, n := range w.Short {
			w.Short[t] = max(0, n-held[t])
		}
		// Moon goo and components the library's own prints are built from are all kept at the
		// factory: its Tech II line runs on them.
		if office == factoryOffice {
			for t := range m.factoryInputs(ctx, corpID) {
				w.Uses[t], w.Short[t] = true, math.MaxInt64
			}
		}
		return w
	}
	return b, nil
}

// hangarFor is where goods arriving at a corporation's office at a station go.
func (m *Mod) hangarFor(ctx context.Context, b *hangarBook, corpID, stationID, officeID, typeID int64, isCopy bool) int64 {
	it := m.hangarItemOf(ctx, typeID, isCopy)
	if b == nil {
		if it.Print() {
			return printDivision(isCopy)
		}
		if it.Bulk() {
			return corpDivIndustry
		}
		return corpDivSales
	}
	held, _ := evedb.GetMaterialQuantityAt(ctx, m.db, corpID, officeID, corpDivYard, typeID)
	return hangarForItem(b, it, stationID, held)
}

// hangarForType is hangarFor for a single delivery, reading the book itself.
func (m *Mod) hangarForType(ctx context.Context, corpID, stationID, officeID, typeID int64) int64 {
	b, err := m.loadHangarBook(ctx, corpID)
	if err != nil {
		b = nil
	}
	return m.hangarFor(ctx, b, corpID, stationID, officeID, typeID, false)
}

func (m *Mod) hangarItemOf(ctx context.Context, typeID int64, isCopy bool) hangarItem {
	it := hangarItem{TypeID: typeID, Copy: isCopy}
	_ = m.db.QueryRowContext(ctx, `
		SELECT t.groupID, g.categoryID FROM invTypes t JOIN invGroups g ON g.groupID = t.groupID
		 WHERE t.typeID = ?`, typeID).Scan(&it.GroupID, &it.CatID)
	return it
}

// blueprintInputs is every type some blueprint is built from. Static data, read once an hour.
func (m *Mod) blueprintInputs(ctx context.Context) map[int64]bool {
	in, _ := snapshotFor("hangar-blueprint-inputs", time.Hour, func() (map[int64]bool, error) {
		ids, err := int64Column(ctx, m,
			`SELECT DISTINCT requiredTypeID FROM tl2materialsfortypewithactivity WHERE activity = 1`)
		if err != nil {
			return nil, err
		}
		out := make(map[int64]bool, len(ids))
		for _, id := range ids {
			out[id] = true
		}
		return out, nil
	})
	return in
}

// factoryInputs is the moon goo, reaction output and components the corporation's library is built
// from: what tower output is filed into Industry for rather than sold.
func (m *Mod) factoryInputs(ctx context.Context, corpID int64) map[int64]bool {
	out := map[int64]bool{}
	ids, err := int64Column(ctx, m, `
		SELECT DISTINCT mm.requiredTypeID FROM rolebot_corp_library l
		  JOIN tl2materialsfortypewithactivity mm ON mm.typeID = l.bpTypeID AND mm.activity = 1
		  JOIN invTypes t ON t.typeID = mm.requiredTypeID
		 WHERE l.corporationID = ? AND t.groupID IN (?, ?, ?, ?)`, corpID,
		componentGroup, compositeGroup, intermediateGroup, moonMaterialGroup)
	if err == nil {
		for _, id := range ids {
			out[id] = true
		}
	}
	return out
}

// programGoods is what the corporation's capital programs hold between stages: their components and
// their hulls. Never sold, never sorted out of Industry.
func (m *Mod) programGoods(ctx context.Context, corpID int64) map[int64]bool {
	out := m.programPartTypes(ctx, corpID)
	if hulls, err := int64Column(ctx, m, `
		SELECT hullTypeID FROM rolebot_corp_program WHERE corporationID = ? AND stage NOT IN (?, ?)`,
		corpID, programStageCrewed, programStageClosed); err == nil {
		for _, h := range hulls {
			out[h] = true
		}
	}
	return out
}
