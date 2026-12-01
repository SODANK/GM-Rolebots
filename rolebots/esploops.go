package rolebots

import (
	"fmt"
	"net/http"
	"time"
)

// The Loop Health page: every periodic loop's cost since boot (loopstats.go), and the
// database pool the loops share with the server. It reads only memory and sql.DB's own
// counters, so it costs nothing to open and cannot slow the shard it is diagnosing.

// dbPoolView is the shared connection pool as the page shows it.
type dbPoolView struct {
	MaxOpen, Open, InUse, Idle int
	WaitCount                  int64
	WaitTotal, WaitAvg         string
	MaxIdleClosed              int64
	MaxLifetimeClosed          int64
	// Saturated is a pool with every connection in use right now.
	Saturated bool
}

func (m *Mod) dbPool() dbPoolView {
	s := m.db.Stats()
	v := dbPoolView{
		MaxOpen:           s.MaxOpenConnections,
		Open:              s.OpenConnections,
		InUse:             s.InUse,
		Idle:              s.Idle,
		WaitCount:         s.WaitCount,
		WaitTotal:         durShort(s.WaitDuration),
		WaitAvg:           "0",
		MaxIdleClosed:     s.MaxIdleClosed,
		MaxLifetimeClosed: s.MaxLifetimeClosed,
		Saturated:         s.MaxOpenConnections > 0 && s.InUse >= s.MaxOpenConnections,
	}
	if s.WaitCount > 0 {
		v.WaitAvg = durShort(s.WaitDuration / time.Duration(s.WaitCount))
	}
	return v
}

func (m *Mod) handleLoops(w http.ResponseWriter, r *http.Request) {
	rows := loopSnapshot()
	hot := 0
	for _, row := range rows {
		if row.Hot() {
			hot++
		}
	}
	espRender(w, "rolebots_loops.html", map[string]any{
		"Page":    "rolebot-loops",
		"Rows":    rows,
		"Hot":     hot,
		"Pool":    m.dbPool(),
		"Since":   durShort(time.Since(loopsSince).Truncate(time.Second)),
		"SlowMs":  loopInlineSlow.Milliseconds(),
		"Workers": m.simWorkers(),
		"Count":   fmt.Sprint(len(rows)),
	})
}

const tmplLoops = `{{define "content"}}
` + listKit + `
<style>
#rbLoops td.n, #rbLoops th.n { text-align:right; }
#rbLoops tr.hot td { background:#2a1010; }
#rbLoops td.warn { color:#f59e0b; }
.rb-num { font-variant-numeric:tabular-nums; }
.rb-pool { display:flex; flex-wrap:wrap; gap:18px; font-size:12px; color:#9ca3af; }
.rb-pool b { color:#f0e6dc; font-weight:normal; font-size:14px; font-variant-numeric:tabular-nums; }
.rb-note { font-size:11.5px; color:#6b7280; margin:4px 0 0; }
</style>
<h2>Loop Health</h2>

<div class="card">
  <p class="rb-note" style="margin-top:0">
    Every periodic loop the module runs, since the server started {{.Since}} ago.
    <b>Inline</b> is the time a firing spent on the core's shared tick lane, where the server's
    own sweeps wait behind it: it should stay in microseconds. <b>Run</b> is the background work
    the loop hands to its own goroutine. <b>Overlaps</b> are firings that arrived while the last
    run was still going and were dropped. <b>Duty</b> is the average run as a share of the loop's
    period. Rows are marked when inline time reaches {{.SlowMs}}ms, duty reaches 80%, a quarter of
    firings overlap, or a run has gone three periods without finishing.
  </p>
</div>

<div class="card">
  <div class="rb-pool">
    <span>DB connections in use<br><b>{{.Pool.InUse}} / {{.Pool.MaxOpen}}</b>{{if .Pool.Saturated}} <span style="color:#ef4444">saturated</span>{{end}}</span>
    <span>Open / idle<br><b>{{.Pool.Open}} / {{.Pool.Idle}}</b></span>
    <span>Waits for a connection<br><b>{{.Pool.WaitCount}}</b></span>
    <span>Total wait<br><b>{{.Pool.WaitTotal}}</b></span>
    <span>Average wait<br><b>{{.Pool.WaitAvg}}</b></span>
    <span>Sim workers<br><b>{{.Workers}}</b></span>
  </div>
  <p class="rb-note">The pool is shared with the whole server. Waits climbing between visits mean
    queries are queueing for a connection, from this module or the core.</p>
</div>

<div class="card rb-panel">
  <div class="rb-hdr">{{.Count}} loops{{if .Hot}} &middot; <span style="color:#f59e0b">{{.Hot}} worth a look</span>{{end}}
    <span class="term"><a href="/rolebots/loops">refresh</a></span></div>
  <div class="rb-scroll">
  <table id="rbLoops">
    <thead>
    <tr>
      <th>Loop</th><th class="n">Every</th><th class="n">Fires</th>
      <th class="n">Inline avg</th><th class="n">Inline max</th><th class="n" title="firings with inline time at or over the slow mark">Slow</th>
      <th class="n">Runs</th><th class="n">Run avg</th><th class="n">Run max</th><th class="n">Run last</th>
      <th class="n">Duty</th><th class="n">Overlaps</th><th class="n">Last run</th><th>Now</th>
    </tr>
    </thead>
    <tbody>
    {{range .Rows}}
    <tr{{if .Hot}} class="hot"{{end}}>
      <td>{{.Label}}</td>
      <td class="n rb-num" data-v="{{.EverySec}}">{{if .EverySec}}{{.EverySec}}s{{else}}—{{end}}</td>
      <td class="n rb-num" data-v="{{.Fires}}">{{.Fires}}</td>
      <td class="n rb-num" data-v="{{.InlineAvg.Nanoseconds}}">{{.InlineAvgStr}}</td>
      <td class="n rb-num{{if ge .InlineMax.Milliseconds $.SlowMs}} warn{{end}}" data-v="{{.InlineMax.Nanoseconds}}">{{.InlineMaxStr}}</td>
      <td class="n rb-num{{if .SlowInline}} warn{{end}}" data-v="{{.SlowInline}}">{{.SlowInline}}</td>
      <td class="n rb-num" data-v="{{.Runs}}">{{if .Async}}{{.Runs}}{{else}}—{{end}}</td>
      <td class="n rb-num" data-v="{{.RunAvg.Nanoseconds}}">{{.RunAvgStr}}</td>
      <td class="n rb-num" data-v="{{.RunMax.Nanoseconds}}">{{.RunMaxStr}}</td>
      <td class="n rb-num" data-v="{{.RunLast.Nanoseconds}}">{{.RunLastStr}}</td>
      <td class="n rb-num{{if ge .Duty 0.8}} warn{{end}}" data-v="{{.Duty}}">{{.DutyStr}}</td>
      <td class="n rb-num" data-v="{{.Overlaps}}" title="{{printf "%.0f" .OverlapPct}}% of firings">{{.Overlaps}}</td>
      <td class="n rb-num" data-v="{{.LastRunAgo.Nanoseconds}}">{{.LastRunStr}}</td>
      <td>{{if .Running}}running {{.RunningForStr}}{{else if .Async}}idle{{else}}inline only{{end}}</td>
    </tr>
    {{end}}
    </tbody>
  </table>
  </div>
</div>
<script>
rbSortable(document.getElementById('rbLoops'));
</script>
{{end}}`
