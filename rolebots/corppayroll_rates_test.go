package rolebots

import (
	"math"
	"testing"
)

func TestChairBuildWageDefaultIsNeutralCharter(t *testing.T) {
	if got := resolveCharter(humanChairPilot()).WageFrac; math.Abs(got-chairBuildWageDefault) > 1e-9 {
		t.Fatalf("neutral charter builder credit %v, chairBuildWageDefault %v", got, chairBuildWageDefault)
	}
}

func TestPayrollRatesOverDefaults(t *testing.T) {
	def := defaultChairPayRates()
	if r := (cmdBudgetPayload{}).rates(def); r != def {
		t.Fatalf("an order naming no rate changed them: %+v", r)
	}
	ore, zero, big := 0.25, 0.0, 9.0
	r := cmdBudgetPayload{OreWage: &ore, ServiceRate: &zero, BuildWage: &big}.rates(def)
	if r.Ore != 0.25 || r.Service != 0 || r.Build != chairBuildWageMax {
		t.Fatalf("rates %+v", r)
	}
}

func TestChairServiceWage(t *testing.T) {
	r := chairPayRates{Ore: 0.15, Service: 0.5}
	if got := chairServiceWage(1000.7, oreWageWhy, r); got != 1000 {
		t.Fatalf("ore wage scaled by the service rate: %v", got)
	}
	if got := chairServiceWage(1000, "courier haul", r); got != 500 {
		t.Fatalf("haul wage %v", got)
	}
}

func TestGroupPayDue(t *testing.T) {
	rows := []owedRow{
		{ID: 1, CharID: 7, At: 100, Amount: 500, Why: oreWageWhy},
		{ID: 2, CharID: 9, At: 110, Amount: 200, Why: "moon survey"},
		{ID: 3, CharID: 7, At: 120, Amount: 300, Why: "4 run(s) of Rifter"},
		{ID: 4, CharID: 7, At: 130, Amount: 100, Why: oreWageWhy},
	}
	due := groupPayDue(rows)
	if len(due) != 2 || due[0].CharID != 7 || due[1].CharID != 9 {
		t.Fatalf("order %+v", due)
	}
	d := due[0]
	if d.Items != 3 || d.Total != 900 || d.Since != 100 || d.Kinds["mining"] != 2 || d.ByKind["industry"] != 300 {
		t.Fatalf("member 7 %+v", d)
	}
}

func TestPctText(t *testing.T) {
	for in, want := range map[float64]string{0.15: "15%", 0.125: "12.5%", 1: "100%", 0: "0%"} {
		if got := pctText(in); got != want {
			t.Fatalf("pctText(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestBidOrAsk(t *testing.T) {
	got := bidOrAsk(map[int64]float64{1: 80, 2: 0}, map[int64]float64{1: 100, 2: 50, 3: 10})
	if got[1] != 80 || got[2] != 50 || got[3] != 10 {
		t.Fatalf("bidOrAsk %v", got)
	}
}
