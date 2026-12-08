package rolebots

import (
	"context"
	"sort"
)

// Mineral priority: a mining fleet is told the minerals it is wanted for, first to last, and digs the
// ore richest in the first it can find, then the next. The chair writes the list on the fleet order
// (corporders_igb.go); a bot CEO's Operations desk derives one from what its factory is short of
// (corpstaff_dept.go). Both become the ore families a fleet ranks rock by (gangMiningPlan).

// fleetMinerals is the minerals a mining fleet can be sent for, in the usual cascade order. Morphite
// is absent: only Mercoxit yields it, and fleets never work Mercoxit.
var fleetMinerals = []int64{typeTritanium, typePyerite, typeMexallon, typeIsogen, typeNocxium, typeZydrine, typeMegacyte}

// fleetMineralNames names them without a database read.
var fleetMineralNames = map[int64]string{
	typeTritanium: "Tritanium", typePyerite: "Pyerite", typeMexallon: "Mexallon", typeIsogen: "Isogen",
	typeNocxium: "Nocxium", typeZydrine: "Zydrine", typeMegacyte: "Megacyte",
}

// fleetMineralValue is a mineral's rough worth a unit, to order a shortfall by when the market has
// nothing to say. Only the order matters.
var fleetMineralValue = map[int64]float64{
	typeTritanium: 4, typePyerite: 8, typeMexallon: 30, typeIsogen: 60, typeNocxium: 150, typeZydrine: 900, typeMegacyte: 1800,
}

// isFleetMineral reports whether a mining fleet can be sent for a type. Pure.
func isFleetMineral(id int64) bool {
	_, ok := fleetMineralNames[id]
	return ok
}

// mineralSourceFloor is how rich in a mineral an ore family must be, against the richest, to count
// as a source of it: a trace of Pyerite in Veldspar's cousins is not a reason to dig them for it.
const mineralSourceFloor = 0.15

// mineralOrePriority turns minerals, first to last, into the ore families a fleet ranks rock by: for
// each mineral its sources richest first (per m³), each family once, where it first counts. Families
// no listed mineral comes from are left off: chooseMiningOre and findMiningTargetIn take them only
// as a last resort. Mercoxit is left off unless the fleet can work it. Pure.
func mineralOrePriority(vals map[int64]oreValue, minerals []int64, canMerc bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, mineral := range minerals {
		dens := mineralDensityByFamily(vals, mineral)
		if !canMerc {
			delete(dens, oreMercoxit)
		}
		top := 0.0
		for _, d := range dens {
			top = max(top, d)
		}
		if top <= 0 {
			continue
		}
		type fam struct {
			name string
			d    float64
		}
		var fams []fam
		for name, d := range dens {
			if d < top*mineralSourceFloor || seen[name] {
				continue
			}
			fams = append(fams, fam{name, d})
		}
		sort.Slice(fams, func(i, j int) bool {
			if fams[i].d != fams[j].d {
				return fams[i].d > fams[j].d
			}
			return fams[i].name < fams[j].name
		})
		for _, f := range fams {
			seen[f.name] = true
			out = append(out, f.name)
		}
	}
	return out
}

// mineralsByNeed orders a shortfall's minerals by what the missing units are worth, most first; the
// minerals a fleet cannot dig are dropped. Pure.
func mineralsByNeed(short map[int64]int64, price func(int64) float64) []int64 {
	var out []int64
	for id, n := range short {
		if n > 0 && isFleetMineral(id) {
			out = append(out, id)
		}
	}
	worth := func(id int64) float64 { return float64(short[id]) * price(id) }
	sort.Slice(out, func(i, j int) bool {
		if wi, wj := worth(out[i]), worth(out[j]); wi != wj {
			return wi > wj
		}
		return out[i] < out[j]
	})
	return out
}

// withRestOf completes an order with the fleet minerals it leaves out, in cascade order. Pure.
func withRestOf(order []int64) []int64 {
	out := append([]int64(nil), order...)
	have := map[int64]bool{}
	for _, id := range order {
		have[id] = true
	}
	for _, id := range fleetMinerals {
		if !have[id] {
			out = append(out, id)
		}
	}
	return out
}

// mineralPrice is a mineral's base price, else its rough worth.
func (m *Mod) mineralPrice(ctx context.Context, id int64) float64 {
	if p := m.typeBasePrice(ctx, id); p > 0 {
		return p
	}
	return fleetMineralValue[id]
}

// fleetMineralDefault is the order a mining fleet form offers: what the factory is short of, the
// most-wanted first, then the rest in cascade order.
func (m *Mod) fleetMineralDefault(ctx context.Context, corpID int64) []int64 {
	st, office := m.corpFactoryOffice(ctx, corpID)
	if office == 0 {
		return append([]int64(nil), fleetMinerals...)
	}
	short, err := m.corpMaterialShortfall(ctx, corpID, st, office)
	if err != nil {
		return append([]int64(nil), fleetMinerals...)
	}
	return withRestOf(mineralsByNeed(short, func(id int64) float64 { return m.mineralPrice(ctx, id) }))
}

// mineralListWords names minerals in order. Pure.
func mineralListWords(ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if n := fleetMineralNames[id]; n != "" {
			out = append(out, n)
		}
	}
	return out
}
