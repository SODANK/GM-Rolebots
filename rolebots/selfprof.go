package rolebots

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// A profile on request, with no panel, no port and no login.
//
// The panel's /debug/pprof sits behind the ESP login. This is the same Go profiler reached
// through the file system instead: create data/rolebots-profile.request (its content, if any, is
// the CPU window in seconds) and the module answers with a folder under data/profiles holding a
// CPU profile, a heap profile, a goroutine dump and a text summary of what the module's own loops
// and the embodied and warm tiers cost (loopstats.go, projstats.go). Read the profiles with
// `go tool pprof -top <file>`.
//
// Idle, it costs one stat call every selfProfPollTicks. The profiler itself runs only for the
// window asked for, and one capture at a time.

const (
	selfProfRequest   = "data/rolebots-profile.request"
	selfProfDir       = "data/profiles"
	selfProfPollTicks = 10
	selfProfDefSec    = 30
	selfProfMinSec    = 5
	selfProfMaxSec    = 120
)

var selfProfBusy atomic.Bool

// startSelfProfLane registers the request poll.
func (m *Mod) startSelfProfLane() {
	m.registerPeriodic("rolebots-selfprof", selfProfPollTicks, func(uint64) bool {
		if selfProfBusy.Load() {
			return true
		}
		raw, err := os.ReadFile(selfProfRequest)
		if err != nil {
			return true // no request (the usual case)
		}
		// Taken: the request is removed first, so a failed capture is not retried every poll.
		_ = os.Remove(selfProfRequest)
		sec := selfProfDefSec
		if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			sec = n
		}
		sec = max(selfProfMinSec, min(selfProfMaxSec, sec))
		if !selfProfBusy.CompareAndSwap(false, true) {
			return true
		}
		goSafe("self-profile", func() {
			defer selfProfBusy.Store(false)
			if dir, err := m.captureSelfProfile(time.Duration(sec) * time.Second); err != nil {
				rlogf("rolebots: self-profile: %v", err)
			} else {
				rlogf("rolebots: self-profile written to %s", dir)
			}
		})
		return true
	})
}

// captureSelfProfile writes one capture's files and returns the folder.
func (m *Mod) captureSelfProfile(window time.Duration) (string, error) {
	stamp := time.Now().Format("20060102-150405")
	dir := filepath.Join(selfProfDir, stamp)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	// The CPU window first, so the summary written after it describes the same stretch.
	before := loopSnapshot()
	cpu, err := os.Create(filepath.Join(dir, "cpu.pprof"))
	if err != nil {
		return "", err
	}
	cpuErr := pprof.StartCPUProfile(cpu)
	if cpuErr == nil {
		time.Sleep(window)
		pprof.StopCPUProfile()
	}
	cpu.Close()
	if cpuErr != nil {
		// Another CPU profile is running (the panel's): the rest of the capture is still useful.
		_ = os.Remove(filepath.Join(dir, "cpu.pprof"))
	}

	writeNamed := func(name, file string, debug int) {
		if p := pprof.Lookup(name); p != nil {
			if f, err := os.Create(filepath.Join(dir, file)); err == nil {
				_ = p.WriteTo(f, debug)
				f.Close()
			}
		}
	}
	writeNamed("heap", "heap.pprof", 0)
	writeNamed("goroutine", "goroutines.txt", 1)

	var sb strings.Builder
	fmt.Fprintf(&sb, "self-profile %s, window %s\n", stamp, window)
	if cpuErr != nil {
		fmt.Fprintf(&sb, "cpu profile skipped: %v\n", cpuErr)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Fprintf(&sb, "goroutines %d, heap in use %d MB, heap objects %d, sys %d MB, GC cycles %d, GC CPU %.1f%%\n\n",
		runtime.NumGoroutine(), ms.HeapInuse>>20, ms.HeapObjects, ms.Sys>>20, ms.NumGC, 100*ms.GCCPUFraction)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ps := m.projStats(ctx)
	fmt.Fprintf(&sb, "embodied: %d loaded system(s) (player %d, docked %d, ring %d, other %d), %d live projection(s), %d off a player's system\n",
		ps.Loaded, ps.PlayerSys, ps.DockedSys, ps.RingSys, ps.OtherSys, ps.Live, ps.RingLive)
	fmt.Fprintf(&sb, "reconcile: last %.1f ms (worst %.1f ms), %d queries, %d births wanted\n",
		ps.ReconcileMs, ps.ReconcileWorstMs, ps.ReconcileQueries, ps.Births)
	w := ps.Warm
	fmt.Fprintf(&sb, "warm tier: on=%v, %d system(s) in %d constellation(s), %d leg(s), %d fight(s); since boot %d started, %d settled, %d handed in, %d handed out, %d rebased births\n\n",
		w.On, w.Systems, w.Constellations, w.Legs, w.Fights, w.Started, w.Settled, w.HandedIn, w.HandedOut, w.Rebased)

	cs := conflictStatus()
	fmt.Fprintf(&sb, "conflict layer: on=%v, %d battle(s) with %d pilot(s); since boot %d opened, %d closed, %d kills, %d escapes, %d to grid; last pass %.1f ms\n\n",
		cs.On, cs.Battles, cs.Pilots, cs.Opened, cs.Closed, cs.Kills, cs.Escapes, cs.ToGrid, cs.LastPassMs)

	// Loop time spent during the window: the difference of the two snapshots, busiest first.
	prev := map[string]loopRow{}
	for _, r := range before {
		prev[r.Label] = r
	}
	type delta struct {
		label      string
		runs, fire uint64
		run        time.Duration
	}
	var ds []delta
	for _, r := range loopSnapshot() {
		p := prev[r.Label]
		d := delta{label: r.Label, runs: r.Runs - p.Runs, fire: r.Fires - p.Fires}
		d.run = time.Duration(r.Runs)*r.RunAvg - time.Duration(p.Runs)*p.RunAvg +
			time.Duration(r.Fires)*r.InlineAvg - time.Duration(p.Fires)*p.InlineAvg
		ds = append(ds, d)
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].run > ds[j].run })
	fmt.Fprintf(&sb, "loop wall time in the window (inline + background):\n")
	for _, d := range ds {
		if d.run <= 0 {
			continue
		}
		fmt.Fprintf(&sb, "  %-32s %8s  %4d fire(s) %4d run(s)\n", d.label, d.run.Round(time.Millisecond), d.fire, d.runs)
	}
	_ = os.WriteFile(filepath.Join(dir, "summary.txt"), []byte(sb.String()), 0o644)
	return dir, nil
}
