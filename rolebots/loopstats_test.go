package rolebots

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

func loopRowFor(t *testing.T, label string) loopRow {
	t.Helper()
	for _, r := range loopSnapshot() {
		if r.Label == label {
			return r
		}
	}
	t.Fatalf("no row for %s", label)
	return loopRow{}
}

// A firing while a background run is in flight counts as an overlap; one after it
// finished does not. Inline and run time land in their own columns.
func TestLoopStatsOverlapAndRuns(t *testing.T) {
	const label = "test-loop-overlap"
	release := make(chan struct{})
	started := make(chan struct{})
	fn := timedPeriodic(label, 10, func(uint64) bool {
		go func() {
			defer loopSpan(label)()
			close(started)
			<-release
		}()
		return true
	})

	fn(1)
	<-started
	// The run is in flight: this firing overlaps (its own go func would be dropped by a
	// busy guard in a real loop; here it only must not be counted as a fresh start).
	timedPeriodic(label, 10, func(uint64) bool { return true })(2)
	r := loopRowFor(t, label)
	if !r.Running || r.Overlaps != 1 || r.Fires != 2 {
		t.Fatalf("mid-run: running=%v overlaps=%d fires=%d, want true/1/2", r.Running, r.Overlaps, r.Fires)
	}

	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for loopRowFor(t, label).Running {
		if time.Now().After(deadline) {
			t.Fatal("run never finished")
		}
		time.Sleep(time.Millisecond)
	}
	r = loopRowFor(t, label)
	if r.Runs != 1 || !r.Async || r.LastRunAgo < 0 || r.EverySec != 10 {
		t.Fatalf("after run: runs=%d async=%v lastAgo=%v every=%d", r.Runs, r.Async, r.LastRunAgo, r.EverySec)
	}
}

// A loop that only runs inline shows no background columns and a slow firing is counted.
func TestLoopStatsInlineSlow(t *testing.T) {
	const label = "test-loop-inline"
	fn := timedPeriodic(label, 5, func(uint64) bool {
		time.Sleep(loopInlineSlow + 10*time.Millisecond)
		return true
	})
	fn(1)
	r := loopRowFor(t, label)
	if r.Async || r.SlowInline != 1 || r.InlineMax < loopInlineSlow || !r.Hot() {
		t.Fatalf("inline: async=%v slow=%d max=%v hot=%v", r.Async, r.SlowInline, r.InlineMax, r.Hot())
	}
	if r.RunAvgStr() != "—" || r.DutyStr() != "—" {
		t.Fatalf("inline-only loop shows run columns: %q %q", r.RunAvgStr(), r.DutyStr())
	}
}

// The Loop Health template parses and renders a row of each kind.
func TestLoopsTemplateRenders(t *testing.T) {
	tm, err := template.New("loops").Parse(tmplLoops)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rows := []loopRow{
		{Label: "async", EverySec: 5, Fires: 4, Runs: 3, Async: true, RunAvg: time.Second, Duty: 0.2, LastRunAgo: time.Minute},
		{Label: "inline", EverySec: 300, Fires: 2, InlineMax: time.Second, LastRunAgo: -1},
		{Label: "stuck", EverySec: 5, Async: true, Running: true, RunningFor: time.Hour, LastRunAgo: -1},
	}
	var b strings.Builder
	err = tm.ExecuteTemplate(&b, "content", map[string]any{
		"Rows": rows, "Hot": 2, "Pool": dbPoolView{MaxOpen: 64, InUse: 64, Saturated: true},
		"Since": "1m", "SlowMs": loopInlineSlow.Milliseconds(), "Workers": 8, "Count": "3",
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for _, want := range []string{"inline only", "running 1h0m0s", "saturated", `class="hot"`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("rendered page lacks %q", want)
		}
	}
}

func TestDurShort(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{0, "0"},
		{500 * time.Microsecond, "500µs"},
		{2500 * time.Microsecond, "2.5ms"},
		{120 * time.Millisecond, "120ms"},
		{1500 * time.Millisecond, "1.5s"},
		{125 * time.Second, "2m5s"},
	} {
		if got := durShort(c.d); got != c.want {
			t.Errorf("durShort(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}
