package rolebots

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Loop health: what each periodic loop costs, for the Loop Health page (esploops.go).
//
// Every loop registers through registerPeriodic, onto the core's default tick lane. The
// server's own sweeps (ram jobs, couriers, skill queues) share that lane and it runs one
// callback at a time, so whatever a loop does inline is time those sweeps wait. The
// wrapper in registerPeriodic times that inline part of every firing.
//
// Most loops do their real work on a goroutine and return at once. That work is timed by
// the line `defer loopSpan(label)()` at the top of the goroutine. A firing that arrives
// while that work is still running is counted as an overlap: the loop's own busy guard
// drops it, so a loop with many overlaps is not keeping its cadence.
//
// Durations are wall time on the monotonic clock, not the module's clock (clock.go),
// which the harness can fake: this measures the machine, not the simulated world.

const (
	// loopInlineSlow is the inline time counted as slow on the page.
	loopInlineSlow = 250 * time.Millisecond
	// loopInlineWarn is the inline time worth a console line: the core's sweeps sat
	// behind this loop for a second or more.
	loopInlineWarn = time.Second
	// loopWarnEvery throttles that line per loop.
	loopWarnEvery = 10 * time.Minute
)

// loopStat is one loop's counters since boot.
type loopStat struct {
	mu    sync.Mutex
	label string
	every uint64 // ticks between firings; 0 = never registered (a span with no loop)

	fires      uint64
	overlaps   uint64
	slowInline uint64

	inlineTotal time.Duration
	inlineMax   time.Duration
	inlineLast  time.Duration

	runs     uint64
	runTotal time.Duration
	runMax   time.Duration
	runLast  time.Duration
	runEnd   time.Time // when the last background run finished

	active      int       // background runs in flight
	activeSince time.Time // when the oldest in-flight run started

	warnedAt time.Time
}

var (
	loopStatsMu sync.Mutex
	loopStats   = map[string]*loopStat{}
	loopsSince  = time.Now()
)

// loopStatFor returns the label's counters, creating them on first use.
func loopStatFor(label string) *loopStat {
	loopStatsMu.Lock()
	defer loopStatsMu.Unlock()
	st, ok := loopStats[label]
	if !ok {
		st = &loopStat{label: label}
		loopStats[label] = st
	}
	return st
}

// timedPeriodic wraps a loop's callback so each firing's inline time is recorded.
func timedPeriodic(label string, everyTicks uint64, fn func(uint64) bool) func(uint64) bool {
	st := loopStatFor(label)
	st.mu.Lock()
	st.every = everyTicks
	st.mu.Unlock()
	return func(n uint64) bool {
		st.mu.Lock()
		busy := st.active > 0
		st.mu.Unlock()
		start := time.Now()
		keep := fn(n)
		st.fired(time.Since(start), busy)
		return keep
	}
}

// fired records one firing's inline time, and whether the previous run was still going.
func (st *loopStat) fired(d time.Duration, overlapped bool) {
	st.mu.Lock()
	st.fires++
	if overlapped {
		st.overlaps++
	}
	st.inlineTotal += d
	st.inlineLast = d
	if d > st.inlineMax {
		st.inlineMax = d
	}
	if d >= loopInlineSlow {
		st.slowInline++
	}
	warn := d >= loopInlineWarn && time.Since(st.warnedAt) >= loopWarnEvery
	if warn {
		st.warnedAt = time.Now()
	}
	st.mu.Unlock()
	if warn {
		rlogf("rolebots: loop %s held the core tick lane for %s (the server's own sweeps waited behind it)",
			st.label, d.Round(time.Millisecond))
	}
}

// loopSpan times one background run of a loop. Use it as the first line of the
// goroutine a loop hands its work to:
//
//	defer loopSpan("rolebot-gang-form")()
func loopSpan(label string) func() {
	st := loopStatFor(label)
	start := time.Now()
	st.mu.Lock()
	st.active++
	if st.active == 1 {
		st.activeSince = start
	}
	st.mu.Unlock()
	return func() {
		end := time.Now()
		d := end.Sub(start)
		st.mu.Lock()
		st.active--
		st.runs++
		st.runTotal += d
		st.runLast = d
		if d > st.runMax {
			st.runMax = d
		}
		st.runEnd = end
		st.mu.Unlock()
	}
}

// loopRow is one loop as the page shows it.
type loopRow struct {
	Label    string
	EverySec uint64

	Fires, Overlaps, SlowInline, Runs uint64

	InlineAvg, InlineMax, InlineLast time.Duration
	RunAvg, RunMax, RunLast          time.Duration

	// Async is set for a loop with a timed background run.
	Async bool
	// Running is a background run in flight, for RunningFor.
	Running    bool
	RunningFor time.Duration
	// LastRunAgo is how long since the last background run finished; -1 = never.
	LastRunAgo time.Duration
	// Duty is the average run as a share of the loop's period: near 1, the loop spends
	// its whole period working and is about to start overlapping itself.
	Duty float64
}

// Hot reports a loop worth looking at: it slows the shared lane, cannot keep its
// cadence, or has a run stuck far past its period.
func (r loopRow) Hot() bool {
	if r.InlineMax >= loopInlineSlow || r.Duty >= 0.8 {
		return true
	}
	if r.Fires >= 10 && r.Overlaps*4 >= r.Fires {
		return true
	}
	period := time.Duration(r.EverySec) * time.Second
	return r.Running && period > 0 && r.RunningFor > 3*period
}

// OverlapPct is the share of firings that found the previous run still going.
func (r loopRow) OverlapPct() float64 {
	if r.Fires == 0 {
		return 0
	}
	return 100 * float64(r.Overlaps) / float64(r.Fires)
}

// The display halves of the sort keys; the page sorts on the raw numbers.
func (r loopRow) InlineAvgStr() string  { return durShort(r.InlineAvg) }
func (r loopRow) InlineMaxStr() string  { return durShort(r.InlineMax) }
func (r loopRow) InlineLastStr() string { return durShort(r.InlineLast) }
func (r loopRow) RunAvgStr() string     { return durShortOr(r.RunAvg, r.Async) }
func (r loopRow) RunMaxStr() string     { return durShortOr(r.RunMax, r.Async) }
func (r loopRow) RunLastStr() string    { return durShortOr(r.RunLast, r.Async) }
func (r loopRow) RunningForStr() string { return durShort(r.RunningFor) }
func (r loopRow) DutyStr() string {
	if !r.Async {
		return "—"
	}
	return fmt.Sprintf("%.0f%%", 100*r.Duty)
}
func (r loopRow) LastRunStr() string {
	if r.LastRunAgo < 0 {
		return "—"
	}
	return durShort(r.LastRunAgo.Truncate(time.Second)) + " ago"
}

// loopSnapshot copies every loop's counters, slowest background run first.
func loopSnapshot() []loopRow {
	loopStatsMu.Lock()
	all := make([]*loopStat, 0, len(loopStats))
	for _, st := range loopStats {
		all = append(all, st)
	}
	loopStatsMu.Unlock()

	now := time.Now()
	out := make([]loopRow, 0, len(all))
	for _, st := range all {
		st.mu.Lock()
		r := loopRow{
			Label:      st.label,
			EverySec:   st.every,
			Fires:      st.fires,
			Overlaps:   st.overlaps,
			SlowInline: st.slowInline,
			Runs:       st.runs,
			InlineMax:  st.inlineMax,
			InlineLast: st.inlineLast,
			RunMax:     st.runMax,
			RunLast:    st.runLast,
			Async:      st.runs > 0 || st.active > 0,
			Running:    st.active > 0,
			LastRunAgo: -1,
		}
		if st.fires > 0 {
			r.InlineAvg = st.inlineTotal / time.Duration(st.fires)
		}
		if st.runs > 0 {
			r.RunAvg = st.runTotal / time.Duration(st.runs)
			r.LastRunAgo = now.Sub(st.runEnd)
		}
		if st.active > 0 {
			r.RunningFor = now.Sub(st.activeSince)
		}
		st.mu.Unlock()
		if r.EverySec > 0 && r.Runs > 0 {
			r.Duty = r.RunAvg.Seconds() / float64(r.EverySec)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunAvg != out[j].RunAvg {
			return out[i].RunAvg > out[j].RunAvg
		}
		if out[i].InlineAvg != out[j].InlineAvg {
			return out[i].InlineAvg > out[j].InlineAvg
		}
		return out[i].Label < out[j].Label
	})
	return out
}

// durShort renders a duration at the precision its size deserves.
func durShort(d time.Duration) string {
	switch {
	case d <= 0:
		return "0"
	case d < time.Millisecond:
		return fmt.Sprintf("%dµs", d.Microseconds())
	case d < 10*time.Millisecond:
		return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return d.Truncate(time.Second).String()
	}
}

// durShortOr is durShort for a background column, a dash for an inline-only loop.
func durShortOr(d time.Duration, async bool) string {
	if !async {
		return "—"
	}
	return durShort(d)
}
