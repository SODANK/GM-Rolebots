package rolebots

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestSkillDept(t *testing.T) {
	for _, c := range []struct {
		group int
		name  string
		want  corpArm
	}{
		{skGunnery, "Small Hybrid Turret", armSecurity},
		{skDrones, "Drones", armSecurity},
		{skMechanic, "Hull Upgrades", armSecurity},
		{skMechanic, "Cruiser Construction", armIndustry},
		{skLeadership, "Mining Foreman", armMining},
		{skLeadership, "Skirmish Warfare", armSecurity},
		{skIndustry, "Mining", armMining},
		{skIndustry, "Veldspar Processing", armMining},
		{skIndustry, "Refinery Efficiency", armMining},
		{skIndustry, "Mass Production", armIndustry},
		{skIndustry, "Gallente Tech", armIndustry},
		{skScience, "Science", armResearch},
		{skTrade, "Broker Relations", armSales},
		{skTrade, "General Freight", armInfrastructure},
		{skSocial, "Negotiation", armSales},
		{skCorpMgmt, "Anchoring", armInfrastructure},
		{skCorpMgmt, "Corporation Management", armHR},
		{skSpaceship, "Mining Barge", armMining},
		{skSpaceship, "Gallente Industrial", armInfrastructure},
		{skSpaceship, "Caldari Cruiser", armSecurity},
		{skSpaceship, "Spaceship Command", ""},
		{271, "Shield Operation", ""},
		{275, "Navigation", ""},
	} {
		if got := skillDept(c.group, c.name); got != c.want {
			t.Errorf("%d %q: %q, want %q", c.group, c.name, got, c.want)
		}
	}
}

func TestBestFit(t *testing.T) {
	f := bestFit(map[corpArm]int64{armSecurity: 600, armMining: 300, armSales: 100})
	if f.Best != armSecurity || f.SP != 1000 || f.Share != 0.6 {
		t.Errorf("got %+v", f)
	}
	// A tie goes to the department first in armOrder.
	if f := bestFit(map[corpArm]int64{armSecurity: 100, armIndustry: 100}); f.Best != armIndustry {
		t.Errorf("tie went to %q", f.Best)
	}
	if f := bestFit(nil); f.Best != "" || f.SP != 0 {
		t.Errorf("nothing counted: %+v", f)
	}
}

func TestOverlayPosition(t *testing.T) {
	seat := armPlacement{Arm: armMining, Tier: armTierJunior}
	// The chair moved a mining fleet commander into Security: Security it shows.
	if a, tier := overlayPosition(armSecurity, armTierMember, true, seat, false); a != armSecurity || tier != armTierMember {
		t.Errorf("chair's placement lost to a seat: %q/%d", a, tier)
	}
	// Placed by the dealing pass, the position still places.
	if a, _ := overlayPosition(armSecurity, armTierMember, false, seat, false); a != armMining {
		t.Errorf("a dealt placement was not overlaid: %q", a)
	}
	// In the pool, a position places.
	if a, _ := overlayPosition("", armTierMember, true, seat, false); a != armMining {
		t.Errorf("a pool member's position was ignored: %q", a)
	}
	// In the same department it raises the tier.
	if a, tier := overlayPosition(armMining, armTierMember, true, seat, false); a != armMining || tier != armTierJunior {
		t.Errorf("same department: %q/%d", a, tier)
	}
	// An appointed head shows as the head of its department.
	head := armPlacement{Arm: armIndustry, Tier: armTierHead}
	if a, tier := overlayPosition(armSecurity, armTierMember, true, head, true); a != armIndustry || tier != armTierHead {
		t.Errorf("an appointed head: %q/%d", a, tier)
	}
}

func TestHangarPlan(t *testing.T) {
	saved := [3]bool{fleetArmoryOn.Load(), fleetYardOn.Load(), lootSpoilsOn.Load()}
	fleetArmoryOn.Store(true)
	fleetYardOn.Store(true)
	lootSpoilsOn.Store(true)
	defer func() {
		fleetArmoryOn.Store(saved[0])
		fleetYardOn.Store(saved[1])
		lootSpoilsOn.Store(saved[2])
	}()
	base := divNeeds{Have: map[divPurpose]int{}, DeskClaimed: map[int]bool{}, HumanNamed: map[int]bool{4: true, 7: true},
		Occupied: map[int]bool{}, Pin: map[divPurpose]int{}}
	want, owner, chest := hangarPlan([]corpArm{armIndustry, armMining, armSecurity}, false, false, base)
	if want[1] != "[IND] Materials" || want[3] != "[IND] Production" || owner[2] != armResearch {
		t.Errorf("desk names: %v", want)
	}
	if want[corpDivLogisticsNo] != "[LOG] Logistics" {
		t.Errorf("Logistics: %q", want[corpDivLogisticsNo])
	}
	// The chair's own names give way: 4 and 7 are borrowed for the war chest.
	if chest[purArmory] != 4 || owner[4] != armSecurity || !strings.Contains(want[4], "Armory") {
		t.Errorf("armory: chest %v, want %v", chest, want)
	}
	if chest[purYard] == 0 || owner[chest[purYard]] != armMining {
		t.Errorf("yard: chest %v, owners %v", chest, owner)
	}
}

func TestHangarRowStatus(t *testing.T) {
	for _, c := range []struct {
		cur, want, status string
		change            bool
	}{
		{"", "", "free", false},
		{"Junk", "", "not needed", false},
		{"[IND] Production", "[IND] Production", "ready", false},
		{"", "[IND] Production", "will be created", true},
		{"Production", "[IND] Production", "will be renamed", true},
		{"My Stuff", "[SEC] Armory", "your name, will be replaced", true},
	} {
		if s, ch := hangarRowStatus(c.cur, c.want); s != c.status || ch != c.change {
			t.Errorf("%q→%q: %q %v", c.cur, c.want, s, ch)
		}
	}
}

func TestChairTitles(t *testing.T) {
	if k := chairHeadKey(armResearch, nil); k != tkHeadResearch {
		t.Errorf("research head: %q", k)
	}
	if k := chairHeadKey(armIndustry, map[string]bool{titleKindFactory: true}); k != titleKindFactory {
		t.Errorf("industry head: %q", k)
	}
	if k := chairHeadKey(armIndustry, nil); k != "" {
		t.Errorf("industry head without the slot: %q", k)
	}
	if r := chairRung(0, armTierJunior, true); r != chairOfficerRung {
		t.Errorf("officer rung %d", r)
	}
	if r := chairRung(5, armTierJunior, true); r != 5 {
		t.Errorf("a higher merit rank kept: %d", r)
	}
	if r := chairRung(0, armTierJunior, false); r != 0 {
		t.Errorf("a bot CEO's officer: %d", r)
	}
	if r := chairRung(0, armTierMember, true); r != 0 {
		t.Errorf("a member: %d", r)
	}
	if n := defaultTitleSet.Name(tkHeadResearch); n == "" {
		t.Error("the research head has no name")
	}
}

func TestManagementRoster(t *testing.T) {
	// The grid is one form around the table, with a picker per row and one button.
	page := managePage(t, newManageDB(), tCEO, true, url.Values{"div": {mgPeople}})
	for _, want := range []string{`name="arm_`, `name="ids"`, `value="Save all"`, "Fill the unassigned"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Characters page lacks %q", want)
		}
	}
	if strings.Contains(page, "Preview") {
		t.Error("the Characters page still previews")
	}
	id := fmt.Sprint(tMember)
	for _, c := range []struct {
		name  string
		q     url.Values
		posts string
		has   string
	}{
		{"a row moved", url.Values{"div": {mgPeople}, "form": {"roster"}, "ids": {id}, "arm_" + id: {"research"}, "n": {"0123456789abcd30"}},
			"|arm|", "Order given"},
		{"nothing changed", url.Values{"div": {mgPeople}, "form": {"roster"}, "ids": {id}, "n": {"0123456789abcd31"}}, "", "Nothing changed"},
		{"a row not drawn is not read", url.Values{"div": {mgPeople}, "form": {"roster"}, "ids": {""}, "arm_" + id: {"research"},
			"n": {"0123456789abcd32"}}, "", "Nothing changed"},
		{"a reload gives nothing twice", url.Values{"div": {mgPeople}, "form": {"roster"}, "ids": {id}, "arm_" + id: {"research"}}, "",
			"already been given"},
	} {
		t.Run(c.name, func(t *testing.T) {
			manageNonces.Range(func(k, _ any) bool { manageNonces.Delete(k); return true })
			f := newManageDB()
			got := managePage(t, f, tCEO, true, c.q)
			posted := strings.Join(f.posted(), "\n")
			if c.posts == "" && posted != "" {
				t.Errorf("it filed %s", posted)
			}
			if c.posts != "" && !strings.Contains(posted, c.posts) {
				t.Errorf("it filed %q, want %q", posted, c.posts)
			}
			if !strings.Contains(got, c.has) {
				t.Errorf("the page does not say %q", c.has)
			}
		})
	}
}

func TestManagementCorporationFirst(t *testing.T) {
	page := managePage(t, newManageDB(), tCEO, true, url.Values{})
	if !strings.Contains(page, "The corporation") || !strings.Contains(page, "Titles") {
		t.Error("the CEO does not open on the Corporation page")
	}
	if c, d := strings.Index(page, "?div=corp&"), strings.Index(page, "?div=desk&"); c < 0 || d < 0 || c > d {
		t.Error("Corporation is not first on the rail")
	}
	if desk := managePage(t, newManageDB(), tCEO, true, url.Values{"div": {mgDesk}}); !strings.Contains(desk, "Your desk") {
		t.Error("the desk is not on its own page")
	}
}
