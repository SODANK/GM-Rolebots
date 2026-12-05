package rolebots

import (
	"math/rand"
	"testing"

	evedb "gurimoon/db"
)

// Hidden facial implants are worn by about one pilot in implantOdds, even where an implant is the
// only accessory offered (Civire female), and the other accessories still appear.
func TestBuildAppearanceImplantOdds(t *testing.T) {
	opt := func(ids ...int64) []evedb.ESPAppearanceOption {
		out := make([]evedb.ESPAppearanceOption, len(ids))
		for i, id := range ids {
			out[i].ID = id
		}
		return out
	}
	required := map[string][]evedb.ESPAppearanceOption{}
	for _, s := range requiredSlots {
		required[s] = opt(1)
	}
	cases := []struct {
		name          string
		bl, g         int64
		accessories   []int64
		implants      map[int64]bool
		wantOtherWorn bool
	}{
		{"Civire female", 2, genderFemale, []int64{33}, map[int64]bool{33: true}, false},
		{"Sebiestor male", 3, genderMale, []int64{1, 12, 13, 14, 35, 36}, map[int64]bool{35: true, 36: true}, true},
	}
	const n = 20000
	for _, c := range cases {
		ac := newAppearanceCache()
		o := map[string][]evedb.ESPAppearanceOption{}
		for k, v := range required {
			o[k] = v
		}
		o["accessory"] = opt(c.accessories...)
		ac.opts[[2]int64{c.bl, c.g}] = o
		rng := rand.New(rand.NewSource(1))
		implant, other := 0, 0
		for i := 0; i < n; i++ {
			app, _, err := ac.buildAppearance(nil, nil, rng, c.bl, c.g)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			id, ok := app["accessoryID"].(int64)
			switch {
			case !ok:
			case c.implants[id]:
				implant++
			default:
				other++
			}
		}
		rate := float64(implant) / n
		if rate < 0.235 || rate > 0.265 {
			t.Errorf("%s: implant rate %.3f, want about %.2f", c.name, rate, 1/float64(implantOdds))
		}
		if c.wantOtherWorn != (other > 0) {
			t.Errorf("%s: %d pilots wore a non-implant accessory, want some=%v", c.name, other, c.wantOtherWorn)
		}
		t.Logf("%s: implant %.1f%%, other accessory %.1f%%", c.name, 100*rate, 100*float64(other)/n)
	}
}
