package rolebots

import (
	"strings"
	"testing"
)

// A cruiser bill is fed one mining trip at a time; the stall clock must read quiet time since the last
// progress, not age since the start, or every hull above a destroyer is abandoned mid-bill.
func TestIndustryStallReadsQuietTime(t *testing.T) {
	const start = int64(1_000_000)
	d := &StateData{IndState: IndState{IndTypeID: 621, IndStartedAt: start}}
	phase := string(TaskIndRefine)

	if industryStalled(d, phase, start+industryStallSec-60) {
		t.Fatal("stalled inside the quiet window")
	}
	if !industryStalled(d, phase, start+industryStallSec+60) {
		t.Fatal("a project that never moved did not stall")
	}
	if why := industryStallWhy(d, start+industryStallSec+60); !strings.Contains(why, "no progress") {
		t.Fatalf("quiet stall reason = %q", why)
	}

	// Fed every few hours, it lives well past one stall window.
	for now := start; now < start+3*industryStallSec; now += industryStallSec / 3 {
		industryNoteProgress(d, now)
		if industryStalled(d, phase, now+60) {
			t.Fatalf("stalled %ds after progress at %d", 60, now)
		}
	}

	// But not past the ceiling, however steadily fed.
	now := start + industryProjectMaxSec + 60
	industryNoteProgress(d, now-60)
	if !industryStalled(d, phase, now) {
		t.Fatal("a fed project ran past its ceiling")
	}
	if why := industryStallWhy(d, now); !strings.Contains(why, "short of its install") {
		t.Fatalf("ceiling stall reason = %q", why)
	}
}

func TestIndustryStallIgnoresInstalledAndOffPhases(t *testing.T) {
	const start = int64(1_000_000)
	late := start + industryProjectMaxSec + 3600
	d := &StateData{IndState: IndState{IndTypeID: 621, IndStartedAt: start}}
	if industryStalled(d, string(TaskMineWork), late) {
		t.Fatal("stall clock read outside a pre-install phase")
	}
	d.IndJobID = 42
	if industryStalled(d, string(TaskIndRefine), late) || industryStallWhy(d, late) != "" {
		t.Fatal("an installed project stalled")
	}
	industryNoteProgress(d, late)
	if d.IndProgressAt != 0 {
		t.Fatal("progress stamped on an installed project")
	}
}

// Hours logged off for the timezone push the stall stamps forward, so they are not counted as quiet.
func TestTZResumeShiftsStallClock(t *testing.T) {
	const start, away = int64(1_000_000), int64(20 * 3600)
	b := &botRun{State: &SimState{Data: StateData{IndState: IndState{
		IndTypeID: 621, IndStartedAt: start, IndProgressAt: start + 3600}}}}
	tzResume(b, away)
	d := &b.State.Data
	if d.IndStartedAt != start+away || d.IndProgressAt != start+3600+away {
		t.Fatalf("stamps not shifted: start=%d progress=%d", d.IndStartedAt, d.IndProgressAt)
	}
	if industryStalled(d, string(TaskIndRefine), start+3600+away+industryStallSec-60) {
		t.Fatal("logged-off hours counted against the bill")
	}
}

func TestProjectCountsAsBuildingReadsProgress(t *testing.T) {
	const start = int64(1_000_000)
	d := &StateData{IndState: IndState{IndTypeID: 621, IndStartedAt: start}}
	now := start + industryStallSec/2 + 60
	if projectCountsAsBuilding(d, now) {
		t.Fatal("a quiet project still counts as a builder")
	}
	industryNoteProgress(d, now-60)
	if !projectCountsAsBuilding(d, now) {
		t.Fatal("a project fed a minute ago does not count")
	}
	c := claimFromState("industry", false, d)
	if !c.buildingNow(now) {
		t.Fatal("the claim snapshot dropped the progress stamp")
	}
}
