package rolebots

import "testing"

func TestCEOMusterNeed(t *testing.T) {
	cases := []struct {
		bots int
		pct  int64
		want int
	}{
		{0, 50, 0},
		{10, 0, 0},
		{10, 50, 5},
		{3, 50, 2}, // rounded up
		{1, 1, 1},  // any share above zero holds one
		{10, 100, 10},
		{7, 33, 3},
	}
	for _, c := range cases {
		if got := ceoMusterNeed(c.bots, c.pct); got != c.want {
			t.Errorf("ceoMusterNeed(%d, %d) = %d, want %d", c.bots, c.pct, got, c.want)
		}
	}
}

func TestCEOMusterOrder(t *testing.T) {
	mk := func(id int64, off, held, in bool, away int64) ceoMusterCand {
		return ceoMusterCand{b: &botRun{CharID: id}, off: off, held: held, inHrs: in, awayMn: away}
	}
	cs := []ceoMusterCand{
		mk(1, true, false, false, 300),
		mk(2, false, false, false, 0),
		mk(3, true, false, false, 30),
		mk(4, false, false, true, 0),
		mk(5, false, true, false, 0),
		mk(6, false, false, true, 0),
	}
	ceoMusterOrder(cs)
	want := []int64{5, 4, 6, 2, 3, 1}
	for i, c := range cs {
		if c.b.CharID != want[i] {
			got := make([]int64, len(cs))
			for j, x := range cs {
				got[j] = x.b.CharID
			}
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}
