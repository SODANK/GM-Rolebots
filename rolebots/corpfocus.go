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
// rung unlocks at. Pure.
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
		out = append(out, a)
	}
	return out
}
