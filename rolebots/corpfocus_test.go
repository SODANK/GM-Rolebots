package rolebots

import (
	"slices"
	"testing"
)

func TestCorpFocusOf(t *testing.T) {
	cases := []struct {
		tags []string
		want corpFocus
	}{
		{[]string{tagSecurity}, focusSecurity},
		{[]string{tagOutlaw, "trade"}, focusSecurity},
		{[]string{"shipbuilding"}, focusIndustry},
		{[]string{"research", "industry"}, focusResearch},
		{[]string{"industry", "research"}, focusIndustry},
		{[]string{"hauling"}, focusTrade},
		{[]string{"retail", "mining"}, focusTrade},
		{[]string{"mining"}, focusMining},
		{[]string{"media"}, focusTrade},
		{nil, focusTrade},
	}
	for _, c := range cases {
		if got := corpFocusOf(c.tags); got != c.want {
			t.Errorf("corpFocusOf(%v) = %s, want %s", c.tags, got, c.want)
		}
	}
}

func TestFormedArmsLadder(t *testing.T) {
	cases := []struct {
		name string
		s    armSignals
		want []corpArm
	}{
		{"too small for any department", armSignals{Members: 4, Tags: []string{tagSecurity}}, nil},
		{"security focus first", armSignals{Members: 5, Tags: []string{tagSecurity}},
			[]corpArm{armSecurity}},
		{"security then industry", armSignals{Members: 10, Tags: []string{tagSecurity}},
			[]corpArm{armSecurity, armIndustry}},
		{"industry house grows mining then R&D", armSignals{Members: 15, Tags: []string{"industry"}},
			[]corpArm{armIndustry, armMining, armResearch}},
		{"laboratory leads with R&D", armSignals{Members: 9, Tags: []string{"research"}},
			[]corpArm{armResearch}},
		{"trade house sells first", armSignals{Members: 15, Tags: []string{"trade"}},
			[]corpArm{armSales, armMining, armIndustry}},
		{"mining outfit", armSignals{Members: 15, Tags: []string{"mining"}},
			[]corpArm{armMining, armIndustry, armSales}},
		{"every non-trade house reaches every department",
			armSignals{Members: 30, Tags: []string{"industry"}},
			[]corpArm{armIndustry, armMining, armResearch, armSecurity}},
		{"a trade house too",
			armSignals{Members: 30, Tags: []string{"trade"}},
			[]corpArm{armSales, armMining, armIndustry, armResearch, armSecurity}},
	}
	for _, c := range cases {
		if got := formedArms(c.s); !slices.Equal(got, c.want) {
			t.Errorf("%s: formedArms = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestFormedArmsWaitsForRoom(t *testing.T) {
	// A trade house whose people named hangars 4 and 7: the Yard takes Production while it is
	// free, so Industry has no room and waits; R&D needs only the Library and forms.
	s := armSignals{Members: 30, Tags: []string{"trade"},
		Divs: divNeeds{HumanNamed: map[int]bool{4: true, 7: true}}}
	want := []corpArm{armSales, armMining, armResearch}
	if got := formedArms(s); !slices.Equal(got, want) {
		t.Fatalf("formedArms = %v, want %v", got, want)
	}
	// The names cleared, it all fits.
	s.Divs = divNeeds{}
	if got := formedArms(s); len(got) != 5 {
		t.Errorf("formedArms with room = %v, want all five", got)
	}
}

func TestWarDoesNotOpenSecurity(t *testing.T) {
	s := armSignals{Members: 12, Tags: []string{"industry"}, War: true,
		Demand: map[string]float64{portSecurity: 1}}
	if armJustified(armSecurity, s) {
		t.Errorf("an industry house of 12 at war justified Security")
	}
}

func TestSalesSupportDesk(t *testing.T) {
	s := armSignals{Members: 30, Tags: []string{tagSecurity}}
	if !armJustified(armSales, s) {
		t.Fatalf("a security house of 30 keeps no Sales desk")
	}
	if armJustified(armSales, armSignals{Members: 5, Tags: []string{tagSecurity}}) {
		t.Errorf("Sales desk below salesSupportMin")
	}
	got := armTargets(s, justifiedArms(s), 28)
	if got[armSales] > salesSupportCap(30) {
		t.Errorf("support Sales target %d over cap %d", got[armSales], salesSupportCap(30))
	}
	sum := 0
	for _, n := range got {
		sum += n
	}
	if sum != 28 {
		t.Errorf("targets sum %d, want 28 (%v)", sum, got)
	}
}

func TestFocusTakesTheMost(t *testing.T) {
	s := armSignals{Members: 30, Tags: []string{"research"}}
	got := armTargets(s, justifiedArms(s), 28)
	for a, n := range got {
		if a != armResearch && n > got[armResearch] {
			t.Errorf("%s target %d over the focus R&D's %d (%v)", a, n, got[armResearch], got)
		}
	}
}

func TestFullHangarLayouts(t *testing.T) {
	all := []corpArm{armIndustry, armMining, armResearch, armSecurity, armSales, armInfrastructure}
	cases := []struct {
		name      string
		tradeDesk bool
		want      map[divPurpose]int
	}{
		{"non-trade house", false, map[divPurpose]int{purArmory: 4, purYard: 7, purSpoils: 5}},
		{"trade house", true, map[divPurpose]int{purArmory: 4, purYard: 7, purSpoils: 4}},
	}
	for _, c := range cases {
		got, moves := assignDivisions(divNeeds{
			Need:        warChestNeedsForArms(all, false),
			DeskClaimed: deskNeedsForArms(all, c.tradeDesk),
		})
		if len(moves) != 0 {
			t.Errorf("%s: unexpected moves %v", c.name, moves)
		}
		for pur, d := range c.want {
			if got[pur] != d {
				t.Errorf("%s: %s in %d, want %d (%v)", c.name, pur, got[pur], d, got)
			}
		}
	}
}

func TestIndustryFormingEvictsABorrow(t *testing.T) {
	// A security house's Armory borrowed Production before Industry formed.
	got, moves := assignDivisions(divNeeds{
		Need:        map[divPurpose]bool{purArmory: true},
		Have:        map[divPurpose]int{purArmory: 3},
		DeskClaimed: deskNeedsForArms([]corpArm{armSecurity, armIndustry, armInfrastructure}, false),
	})
	if got[purArmory] != 4 || len(moves) != 1 || moves[0].From != 3 || moves[0].To != 4 {
		t.Errorf("armory %d, moves %v; want moved 3 → 4", got[purArmory], moves)
	}
}

func TestLogisticsAlwaysOn(t *testing.T) {
	if !armJustified(armInfrastructure, armSignals{Members: 5, Tags: []string{"industry"}}) {
		t.Errorf("Logistics not justified without towers")
	}
	if armJustified(armInfrastructure, armSignals{Members: 4}) {
		t.Errorf("Logistics justified below the hierarchy")
	}
	small := logisticsArmCap(armSignals{Members: 12})
	towers := logisticsArmCap(armSignals{Members: 12, Towers: 2})
	haulers := logisticsArmCap(armSignals{Members: 12, Tags: []string{"hauling"}})
	if !(small == 3 && towers == 6 && haulers == 4) {
		t.Errorf("caps: plain %d (want 3), 2 towers %d (want 6), hauling %d (want 4)", small, towers, haulers)
	}
}

func TestLogisticsPullsCouriers(t *testing.T) {
	if armMultiplier(armInfrastructure, ActCourier, 1) <= 1 {
		t.Errorf("Logistics does not pull its members to couriering")
	}
	if armMultiplier(armSales, ActCourier, 1) >= 1 {
		t.Errorf("Sales still pulls to couriering")
	}
}

// A doctrine kit's part is built whatever the market charges; anything else is built only when it
// beats buying.
func TestDoctrineKitBuiltFirst(t *testing.T) {
	kit := requisition{RefKind: "kit"}
	other := requisition{RefKind: "tower"}
	if !reqBuildFirst(kit) || reqBuildFirst(other) {
		t.Fatalf("reqBuildFirst: kit %v, tower %v", reqBuildFirst(kit), reqBuildFirst(other))
	}
	// Building at 120% of market: a kit line builds, a tower line buys.
	if reqBuildWins(120, 100) {
		t.Fatalf("a dearer build should not win on price")
	}
	if !reqBuildWins(80, 100) {
		t.Fatalf("a cheaper build should win on price")
	}
}

// An Industry department gives a corporation an industry desk whatever its tags: a factory to
// find, ore the desk may keep, no ore flipping.
func TestIndustryDepartmentGivesDesk(t *testing.T) {
	sec := []string{"security"}
	if facilityNeedsFor(sec, false).Mfg || !facilityNeedsFor(sec, true).Mfg {
		t.Fatalf("a factory follows the desk, not the tag")
	}
	if b := deskOreBounds(sec, false); b.Max != 0 {
		t.Fatalf("no desk keeps no ore: %+v", b)
	}
	if b := deskOreBounds([]string{"mining"}, true); b.Min != 0 || b.Max != 1 {
		t.Fatalf("a department's desk judges the whole band: %+v", b)
	}
	if b := deskOreBounds([]string{"industry"}, true); b != oreBoundsFor([]string{"industry"}) {
		t.Fatalf("a tagged desk keeps its tags' band: %+v", b)
	}
	if !flipsOre([]string{"mining"}, false) || flipsOre([]string{"mining"}, true) {
		t.Fatalf("a mining house with an Industry department builds its ore instead of flipping it")
	}
	if wingKeepShare([]string{"mining"}, true, 3) != 0 {
		t.Fatalf("a desk judges the ore, not the wing share")
	}
}
