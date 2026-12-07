package rolebots

import (
	"slices"
	"testing"
)

func TestIndustryHouseArmsIncludeMining(t *testing.T) {
	s := armSignals{Members: 20, Tags: []string{"industry"}}
	got := justifiedArms(s)
	if !slices.Contains(got, armIndustry) || !slices.Contains(got, armMining) {
		t.Fatalf("justified = %v, want Industry and Mining", got)
	}
	// The Operations Director comes with it.
	if !slices.Contains(armNeededPortfolios(got), portOperations) {
		t.Errorf("needed portfolios %v lack Operations", armNeededPortfolios(got))
	}
}

func TestArmFleetActivities(t *testing.T) {
	if got := armFleetActivities(nil, []corpArm{armIndustry, armMining}); !slices.Equal(got, []string{ActMining}) {
		t.Errorf("laboratory with Mining: got %v", got)
	}
	if got := armFleetActivities([]string{ActCombat}, []corpArm{armIndustry}); !slices.Equal(got, []string{ActCombat}) {
		t.Errorf("no Mining arm: got %v", got)
	}
	in := []string{ActMining, ActCombat}
	if got := armFleetActivities(in, []corpArm{armMining}); !slices.Equal(got, in) {
		t.Errorf("already seated: got %v", got)
	}
}

func TestPickOreRefiner(t *testing.T) {
	bots := map[int64]bool{10: true, 20: true}
	isBot := func(id int64) bool { return bots[id] }
	if got := pickOreRefiner(10, 20, isBot); got != 10 {
		t.Errorf("bot deputy: got %d", got)
	}
	if got := pickOreRefiner(99, 20, isBot); got != 20 {
		t.Errorf("human deputy: got %d, want the director", got)
	}
	if got := pickOreRefiner(0, 20, isBot); got != 20 {
		t.Errorf("no deputy: got %d, want the director", got)
	}
	if got := pickOreRefiner(99, 98, isBot); got != 0 {
		t.Errorf("both human: got %d", got)
	}
}
