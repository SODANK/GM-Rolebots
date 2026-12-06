//go:build scc

package rolebots

import "testing"

func TestSCCNearestDesks(t *testing.T) {
	desks := map[int64]int64{1: 100, 2: 200, 3: 200, 4: 400, 5: 500}
	reach := map[int64]int{100: 3, 200: 1, 500: 1} // system 400 out of reach
	got := sccNearestDesks(desks, reach, 5)        // standing at 5
	want := []int64{2, 3, 1}
	if len(got) != len(want) {
		t.Fatalf("%d sites, want %d: %+v", len(got), len(want), got)
	}
	for i, id := range want {
		if got[i].StationID != id {
			t.Errorf("site %d = %d, want %d", i, got[i].StationID, id)
		}
	}
}

func TestSCCPickDesk(t *testing.T) {
	sites := []sccDeskSite{{StationID: 1, Jumps: 1}, {StationID: 2, Jumps: 1}, {StationID: 3, Jumps: 2}}
	rates := map[int64]float64{1: 0.01, 2: 0.004, 3: 0.001}
	// The cheaper of the two nearest; the cheapest one further out is not worth the jump.
	s, ok := sccPickDesk(sites, func(s sccDeskSite) (float64, bool) { return rates[s.StationID], true })
	if !ok || s.StationID != 2 || s.Rate != 0.004 {
		t.Errorf("picked %+v %v, want station 2", s, ok)
	}
	// Both nearest turn the pilot away: the next distance.
	s, ok = sccPickDesk(sites, func(s sccDeskSite) (float64, bool) { return rates[s.StationID], s.Jumps > 1 })
	if !ok || s.StationID != 3 {
		t.Errorf("picked %+v %v, want station 3", s, ok)
	}
	if _, ok := sccPickDesk(sites, func(sccDeskSite) (float64, bool) { return 0, false }); ok {
		t.Error("picked a desk when every one refused")
	}
}

func TestSCCReviewLate(t *testing.T) {
	const h = 24.0
	now := int64(1_000_000)
	if sccReviewLate(now-int64(h*3600), now, h) {
		t.Error("one period is not late enough to fly for")
	}
	if !sccReviewLate(now-int64(sccDeskOverdue*h*3600), now, h) {
		t.Error("one and a half periods is")
	}
}

func TestSCCReviewSinceStaggers(t *testing.T) {
	now := int64(5_000_000)
	const period = 86400.0
	a := sccReviewSince(-101, now, period)
	defer sccLastReview.Delete(int64(-101))
	if a > now || float64(now-a) >= period {
		t.Errorf("first sight %d is not inside one period before %d", a, now)
	}
	if b := sccReviewSince(-101, now+10, period); b != a {
		t.Errorf("a second look moved the review: %d then %d", a, b)
	}
}

func TestSCCCorpBudget(t *testing.T) {
	if f := sccCorpInvestFrac(0.6); f != sccCorpInvestMaxFrac {
		t.Errorf("frac %v, want the cap", f)
	}
	if f := sccCorpInvestFrac(0.2); f != 0.1 {
		t.Errorf("frac %v, want 0.1", f)
	}
	if f := sccCorpInvestFrac(-1); f != 0 {
		t.Errorf("frac %v, want 0", f)
	}
	// A tenth of 1000 is 100; 40 held leaves 60.
	if b := sccCorpBudget(0.1, 960, 40); b != 60 {
		t.Errorf("budget %v, want 60", b)
	}
	if b := sccCorpBudget(0.1, 100, 500); b != 0 {
		t.Errorf("an overweight portfolio buys nothing: %v", b)
	}
}

func TestPickExchangeOffice(t *testing.T) {
	desks := map[int64]int64{20: 1, 30: 1}
	if s := pickExchangeOffice([]int64{10, 20, 30}, desks, 30); s != 30 {
		t.Errorf("got %d, want the headquarters 30", s)
	}
	if s := pickExchangeOffice([]int64{10, 20, 30}, desks, 10); s != 20 {
		t.Errorf("got %d, want 20", s)
	}
	if s := pickExchangeOffice([]int64{10}, desks, 10); s != 0 {
		t.Errorf("got %d, want none", s)
	}
}

func TestRankExchangeOfficeSites(t *testing.T) {
	sites := []exchangeOfficeSite{
		{StationID: 1, Liquidity: 5e8, Security: 0.9, FromHQ: 3},
		{StationID: 2, Liquidity: 9e8, Security: 0.9, FromHQ: 20}, // out of reach
		{StationID: 3, Liquidity: 9e8, Security: 0.2, FromHQ: 2},  // under the floor
		{StationID: 4, Liquidity: 5e8, Security: 0.6, FromHQ: 1},
		{StationID: 5, Liquidity: 7e8, Security: 0.5, FromHQ: 9},
	}
	got := rankExchangeOfficeSites(sites, 0.45, tradePostMaxJumps)
	want := []int64{5, 4, 1}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, id := range want {
		if got[i].StationID != id {
			t.Errorf("rank %d = %d, want %d", i, got[i].StationID, id)
		}
	}
}
