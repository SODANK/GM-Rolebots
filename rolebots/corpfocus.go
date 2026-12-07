package rolebots

import "slices"

// A corporation's focus and the order its departments form in.
//
// A corporation is one thing first (corpFocusOf, from its tags) and grows its line departments
// in that thing's order (focusOrder): a security outfit raises Security, then Industry to build
// its doctrines, then Mining to feed the factory; a laboratory raises R&D first. A rung forms
// once the corporation has the people for it (rungUnlock) and a hangar division for whatever the
// department keeps (armFitsHangars). Every corporation can in time hold every department; one
// that has no room waits until room frees up.
//
// Sales, Logistics, HR and Finance are support departments outside the order: Sales lists the
// corporation's output wherever it is not the focus, Logistics carries everything, HR and
// Finance own no hangar at all.

// corpFocus is what a corporation is first.
type corpFocus string

const (
	focusSecurity corpFocus = "security"
	focusIndustry corpFocus = "industry"
	focusResearch corpFocus = "research"
	focusTrade    corpFocus = "trade"
	focusMining   corpFocus = "mining"
)

// focusOrder is each focus's line departments, in the order they form.
var focusOrder = map[corpFocus][]corpArm{
	focusSecurity: {armSecurity, armIndustry, armMining, armResearch},
	focusIndustry: {armIndustry, armMining, armResearch, armSecurity},
	focusResearch: {armResearch, armIndustry, armMining, armSecurity},
	focusTrade:    {armSales, armMining, armIndustry, armResearch, armSecurity},
	focusMining:   {armMining, armIndustry, armSales, armResearch, armSecurity},
}

// rungUnlock is the membership at which the n-th department of the order may form.
var rungUnlock = []int{ceoHierarchyFrom, 10, 15, 22, 30}

// rungWeight is a formed department's base weight in the share of the membership, by its place
// in the order: the focus takes the most.
var rungWeight = []float64{2.0, 1.25, 1.0, 0.75, 0.6}

// salesSupportMin is the membership at which a corporation that is not a trade house keeps a
// Sales desk beside its order.
const salesSupportMin = 6

// corpFocusOf is a corporation's focus: the first tag that names one. A tag naming none (media,
// food, civil, education, finance) leaves the corporation a trade house. Pure.
func corpFocusOf(tags []string) corpFocus {
	for _, t := range tags {
		if a, ok := armFocusTags[t]; ok {
			switch a {
			case armSecurity:
				return focusSecurity
			case armIndustry:
				return focusIndustry
			case armResearch:
				return focusResearch
			case armMining:
				return focusMining
			}
		}
		if tradeDeskTags[t] {
			return focusTrade
		}
	}
	return focusTrade
}

// tradeDeskTags are the tags that make a corporation a trade house (tradeDeskTagged).
var tradeDeskTags = map[string]bool{"trade": true, "retail": true, "hauling": true}

// armFocusTags maps a tag to the department it makes a corporation's focus.
var armFocusTags = map[string]corpArm{
	tagCombat: armSecurity, tagSecurity: armSecurity, tagMercenary: armSecurity, tagOutlaw: armSecurity,
	"research": armResearch,
	"industry": armIndustry, "shipbuilding": armIndustry, "cartelindustry": armIndustry,
	"construction": armIndustry, "chemical": armIndustry,
	"mining": armMining,
}

// rungOf is a department's place in its corporation's order, -1 when it is not in it. Pure.
func rungOf(f corpFocus, a corpArm) int {
	return slices.Index(focusOrder[f], a)
}

// salesInOrder reports whether Sales is one of the corporation's ordered departments rather
// than a support desk. Pure.
func salesInOrder(f corpFocus) bool { return rungOf(f, armSales) >= 0 }

// formedArms is the line departments of the order that have formed: each needs the members its
// rung unlocks at and room in the hangars beside those formed before it. A rung without room is
// passed over, and the walk goes on. Pure.
func formedArms(s armSignals) []corpArm {
	if s.Members < ceoHierarchyFrom {
		return nil
	}
	f := corpFocusOf(s.Tags)
	var out []corpArm
	for i, a := range focusOrder[f] {
		if i >= len(rungUnlock) || s.Members < rungUnlock[i] {
			break
		}
		next := append(append([]corpArm(nil), out...), a)
		if !armFitsHangars(next, f, s) {
			continue
		}
		out = next
	}
	return out
}

// armFitsHangars reports whether these departments, with the support desks beside them, find a
// division for everything they keep: the desks their slots, the war chest a borrowed division
// each. Spoils may share the Armory; nothing else shares. Pure: a dry run of assignDivisions over
// the corporation's division snapshot (armSignals.Divs).
func armFitsHangars(arms []corpArm, f corpFocus, s armSignals) bool {
	all := append(append([]corpArm(nil), arms...), armInfrastructure)
	if !salesInOrder(f) {
		all = append(all, armSales)
	}
	in := s.Divs
	claimed := deskNeedsForArms(all, tradeDeskTagged(s.Tags))
	for d := range in.DeskClaimed {
		claimed[d] = true
	}
	need := warChestNeedsForArms(arms, s.MiningFleet)
	out, _ := assignDivisions(divNeeds{
		Need: need, Have: in.Have, DeskClaimed: claimed,
		HumanNamed: in.HumanNamed, Occupied: in.Occupied, Pin: in.Pin,
	})
	for pur := range need {
		if in.Pin[pur] == pinNone {
			continue // the chair keeps it out of every division: no room asked for
		}
		d := out[pur]
		if d <= 0 {
			return false
		}
		for other, od := range out {
			if other == pur || od != d {
				continue
			}
			pair := (pur == purSpoils && other == purArmory) || (pur == purArmory && other == purSpoils)
			if !pair {
				return false
			}
		}
	}
	return true
}

// deskNeedsForArms is the desk divisions a corporation's departments claim. Materials (1) is
// always claimed: every buy order delivers there. Industry builds from the Blueprint Library (2)
// into Production (3), R&D works the Library, a trade house shelves its runs on Trade (5) and
// Logistics keeps the starbase kit and fuel on its own division (6). tradeDesk is whether the
// corporation runs a Trade desk (tradeDeskTagged). Pure.
func deskNeedsForArms(arms []corpArm, tradeDesk bool) map[int]bool {
	out := map[int]bool{1: true}
	for _, a := range arms {
		switch a {
		case armIndustry:
			out[2], out[3] = true, true
		case armResearch:
			out[2] = true
		case armInfrastructure:
			out[corpDivLogisticsNo] = true
		}
	}
	if tradeDesk && slices.Contains(arms, armSales) {
		out[5] = true
	}
	return out
}

// warChestNeedsForArms is which war-chest purposes the departments keep: Security its Armory
// (and the Spoils it brings home), Mining the Fleet Yard. A corporation already running a mining
// fleet keeps its Yard whatever its departments. Pure; the feature switches are read here.
func warChestNeedsForArms(arms []corpArm, miningFleet bool) map[divPurpose]bool {
	out := map[divPurpose]bool{}
	if slices.Contains(arms, armSecurity) {
		if fleetArmoryOn.Load() {
			out[purArmory] = true
		}
		if lootSpoilsOn.Load() {
			out[purSpoils] = true
		}
	}
	if fleetYardOn.Load() && (miningFleet || slices.Contains(arms, armMining)) {
		out[purYard] = true
	}
	return out
}
