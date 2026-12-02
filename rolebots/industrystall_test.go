package rolebots

import (
	"math"
	"strings"
	"testing"
	"time"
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
	if !tzResume(b, away) {
		t.Fatal("tzResume moved stamps but reported nothing moved")
	}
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

// A pilot with no running clocks has nothing to save after its time away.
func TestTZResumeReportsNothingMoved(t *testing.T) {
	b := &botRun{State: &SimState{}}
	if tzResume(b, 3600) {
		t.Fatal("an empty state reported a moved clock")
	}
	if tzResume(&botRun{}, 3600) {
		t.Fatal("a run with no state loaded reported a moved clock")
	}
}

// The builder's ceiling follows the clearing price, floored at base and capped at the seller cap.
func TestBuilderBuyCeiling(t *testing.T) {
	const base = 10.0
	cases := []struct {
		name           string
		norm, base, th float64
		want           float64
	}{
		{"no history reads base", 0, base, 1, base},
		{"keen miner on base", 0, base, 0.6, 6},
		{"inflated norm capped at the seller cap", 3 * base, base, 1, base * mineralAskMaxOverBase},
		{"inflated norm, keen miner", 3 * base, base, 0.6, 18},
		{"norm under base floors at base", 0.5 * base, base, 1, base},
		{"norm between base and cap", 2 * base, base, 1, 2 * base},
		{"no base: norm uncapped", 40, 0, 1, 40},
		{"nothing known", 0, 0, 1, 0},
	}
	for _, c := range cases {
		if got := builderBuyCeiling(c.norm, c.base, c.th); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: got %.4f want %.4f", c.name, got, c.want)
		}
	}
	at := matQuote{Ask: 20, Base: base, Norm: 2 * base}
	if !lineCheap(at, 1) {
		t.Error("an ask at the ceiling must be cheap")
	}
	at.Ask = 20.01
	if lineCheap(at, 1) {
		t.Error("an ask a cent over the ceiling must be dear")
	}
	if lineCheap(matQuote{Ask: 0, Base: base, Norm: base}, 1) {
		t.Error("no live ask is never cheap")
	}
}

func TestDiggableCheapAndSplitDiggable(t *testing.T) {
	cheap := []matQuote{{Need: matNeed{TypeID: 34}}}
	if diggableCheap(cheap, industryMaxBuyPassesBeforeDig-1) != nil {
		t.Error("the crumb guard fired before its pass count")
	}
	if got := diggableCheap(cheap, industryMaxBuyPassesBeforeDig); len(got) != 1 {
		t.Errorf("the crumb guard did not hand the cheap line to the belt: %v", got)
	}
	dear := []matQuote{{Need: matNeed{TypeID: 35}}, {Need: matNeed{TypeID: 40}}, {Need: matNeed{TypeID: 36}}}
	dig, must := splitDiggable(dear, func(id int64) bool { return id != 40 })
	if len(dig) != 2 || dig[0].Need.TypeID != 35 || dig[1].Need.TypeID != 36 {
		t.Errorf("dig lines wrong or out of order: %v", dig)
	}
	if len(must) != 1 || must[0].Need.TypeID != 40 {
		t.Errorf("Megacyte must be bought: %v", must)
	}
}

func TestFinishPays(t *testing.T) {
	terms := batchTerms{Market: 100, Src: priceLive, Units: 10, Fees: 50, BPOShare: 50}
	if !finishPays(900, terms) {
		t.Error("break-even must pass")
	}
	if finishPays(900.5, terms) {
		t.Error("a loss must fail")
	}
	guess := terms
	guess.Src = priceGuess
	if !finishPays(1e9, guess) {
		t.Error("a product with no real price must pass, as the build book's gate does")
	}
	catalogue := terms
	catalogue.Src = priceCatalogue
	if !finishPays(1e9, catalogue) {
		t.Error("a product nobody sells (catalogue price only) must pass: that is the unmet demand")
	}
	if !finishPays(1e9, batchTerms{Market: 100, Src: priceLive}) {
		t.Error("zero units must pass rather than divide by zero")
	}
}

func TestDigRefusedMemo(t *testing.T) {
	const pilot, other = int64(-42), int64(-43)
	defer forgetDigRefused(pilot)
	now := int64(5_000_000)
	noteDigRefused(pilot, []int64{39, 40}, now)
	if !digRefusedNow(pilot, 40, now+60) {
		t.Error("a fresh refusal was forgotten")
	}
	if digRefusedNow(other, 40, now+60) {
		t.Error("one pilot's refusal leaked to another")
	}
	if digRefusedNow(pilot, 34, now+60) {
		t.Error("a mineral never refused reads as refused")
	}
	if digRefusedNow(pilot, 40, now+digRefusedTTL+1) {
		t.Error("a refusal outlived its TTL")
	}
}

func TestPartLoadKind(t *testing.T) {
	if h, m := partLoadKind(1000, 1000, 1000); h || m {
		t.Error("a full fill is no part load")
	}
	if h, m := partLoadKind(1000, 300, 300); !h || m {
		t.Error("a hold-cut ask filled in full is hold-bound")
	}
	if h, m := partLoadKind(1000, 1000, 400); h || !m {
		t.Error("a counter that ran dry is market-bound")
	}
	if h, m := partLoadKind(1000, 300, 100); h || !m {
		t.Error("a short fill of a hold-cut ask is the counter's doing")
	}
}

// A small hold prefers the factory's own counter over a nearer station holding the same stock it cannot carry home.
func TestSupplyStopHeldPrefersFactory(t *testing.T) {
	const factory, near = int64(60000001), int64(60000002)
	stops := []marketStop{
		{TypeID: 34, StationID: near, SystemID: 2, Price: 2, Volume: 1_000_000, Jumps: 1},
		{TypeID: 34, StationID: factory, SystemID: 1, Price: 2, Volume: 1_000_000, Jumps: 4},
	}
	want := map[int64]int64{34: 500_000}
	tn := defaultTuning()
	small := &holdLimit{RoomM3: 125, Vol: map[int64]float64{34: 0.01}, FreeStation: factory}
	if got := bestSupplyStopHeld(stops, want, nil, small, tn); got == nil || got.StationID != factory {
		t.Fatalf("a rookie hold should buy at the factory, got %+v", got)
	}
	big := &holdLimit{RoomM3: 1e9, Vol: map[int64]float64{34: 0.01}, FreeStation: factory}
	if got := bestSupplyStopHeld(stops, want, nil, big, tn); got == nil || got.StationID != near {
		t.Fatalf("a hold that takes the bill should pick the nearer stop, got %+v", got)
	}
	if got := heldCover(1, 0, near, small); got != 1 {
		t.Errorf("unknown volume must leave the cover alone, got %v", got)
	}
}

func TestEscrowPrintHolds(t *testing.T) {
	const a, b, id = int64(-101), int64(-102), int64(-9001)
	defer releaseEscrowsOf(a)
	defer releaseEscrowsOf(b)
	now := time.Unix(5_000_000, 0)
	if !holdEscrow(id, a, now) {
		t.Fatal("a free listing could not be held")
	}
	if holdEscrow(id, b, now.Add(time.Minute)) {
		t.Fatal("a second builder took a held listing")
	}
	if !holdEscrow(id, a, now.Add(time.Minute)) {
		t.Fatal("the holder could not refresh its own hold")
	}
	if !heldEscrowsBy(b, now.Add(2*time.Minute))[id] {
		t.Fatal("the hold is not visible to another builder")
	}
	if heldEscrowsBy(a, now.Add(2*time.Minute))[id] {
		t.Fatal("a builder is steered off its own hold")
	}
	releaseEscrow(id, b) // not b's: must do nothing
	if holdEscrow(id, b, now.Add(2*time.Minute)) {
		t.Fatal("a non-holder's release dropped the hold")
	}
	if !holdEscrow(id, b, now.Add(time.Minute+escrowHoldTTL+time.Second)) {
		t.Fatal("an expired hold still blocks")
	}
	markEscrowGone(id, now)
	releaseEscrowsOf(b)
	if !heldEscrowsBy(a, now.Add(time.Minute))[id] {
		t.Fatal("a claimed listing came back on offer")
	}
	releaseEscrowsOf(escrowGoneHolder)
}

func TestClaimFromStateEscrows(t *testing.T) {
	d := &StateData{IndState: IndState{IndEscrowID: 7}}
	d.IndExtraEscrowIDs = []int64{8, 9}
	c := claimFromState("industry", false, d)
	if len(c.EscrowIDs) != 3 || c.EscrowIDs[0] != 7 || c.EscrowIDs[2] != 9 {
		t.Fatalf("escrow claim wrong: %v", c.EscrowIDs)
	}
	d.IndExtraEscrowIDs[0] = 99
	if c.EscrowIDs[1] != 8 {
		t.Fatal("the claim aliases the project's slice")
	}
	if !c.claimsAnything() {
		t.Fatal("a pilot flying for an escrow print must be on the board")
	}
	if got := claimFromState("industry", false, &StateData{}).EscrowIDs; got != nil {
		t.Fatalf("an empty project claims listings: %v", got)
	}
}

// A mining trip that would not start blocks digging for a short while; a longer refusal already standing is kept.
func TestDigBlockedKeepsLongerRefusal(t *testing.T) {
	const pilot = int64(-44)
	defer forgetDigRefused(pilot)
	now := int64(6_000_000)
	noteDigBlocked(pilot, []int64{35}, now, digBlockedTTL)
	if !digRefusedNow(pilot, 35, now+digBlockedTTL-1) || digRefusedNow(pilot, 35, now+digBlockedTTL+1) {
		t.Fatal("a blocked dig must last digBlockedTTL")
	}
	noteDigRefused(pilot, []int64{40}, now)
	noteDigBlocked(pilot, []int64{40}, now, digBlockedTTL)
	if !digRefusedNow(pilot, 40, now+digBlockedTTL+60) {
		t.Fatal("a short block cut a longer refusal short")
	}
}

// The saved log-off stamp wins over the in-memory one a restart re-stamped; unset or future stamps are ignored.
func TestTZAwaySinceTakesEarliestStamp(t *testing.T) {
	const now = int64(2_000_000)
	cases := []struct {
		mem, saved, want int64
	}{
		{mem: now - 2400, saved: now - 20*3600, want: now - 20*3600}, // restart re-stamped memory at boot
		{mem: now - 3600, saved: 0, want: now - 3600},                // no saved stamp: memory as before
		{mem: 0, saved: now - 7200, want: now - 7200},                // boot resume: saved only
		{mem: now - 3600, saved: now + 600, want: now - 3600},        // a future stamp is not believed
		{mem: 0, saved: 0, want: now},                                // never away
	}
	for _, c := range cases {
		if got := tzAwaySince(c.mem, c.saved, now); got != c.want {
			t.Errorf("tzAwaySince(%d, %d) = %d, want %d", c.mem, c.saved, got, c.want)
		}
	}
}

// A normal bench stamps now; the boot re-bench keeps the stamp the pilot went off with.
func TestTZOffStampKeepsPreRestartStampOnlyAtBoot(t *testing.T) {
	const now = int64(2_000_000)
	if got := tzOffStamp(now-50_000, now, true); got != now-50_000 {
		t.Fatalf("boot re-bench dropped the pre-restart stamp: %d", got)
	}
	if got := tzOffStamp(0, now, true); got != now {
		t.Fatalf("boot bench of a pilot that was on: %d, want now", got)
	}
	if got := tzOffStamp(now-50_000, now, false); got != now {
		t.Fatalf("normal bench kept a stale stamp: %d, want now", got)
	}
}

// The bug this guards: off for 20h, a restart 40m before its hours re-stamped the in-memory stamp, and the
// login credited only 40m, so the stall clock abandoned the project at login.
func TestTZResumeAcrossRestartKeepsProjectAlive(t *testing.T) {
	const start = int64(1_000_000)
	offAt := start + 3600      // worked an hour, then its hours ended
	login := offAt + 20*3600   // back 20h later
	bootStamp := login - 40*60 // a restart re-benched it 40m before login
	b := &botRun{State: &SimState{Phase: string(TaskIndRefine), Data: StateData{
		StickyState: StickyState{TzOffAt: offAt},
		IndState:    IndState{IndTypeID: 621, IndStartedAt: start, IndProgressAt: offAt},
	}}}
	gone := login - tzAwaySince(bootStamp, b.State.Data.TzOffAt, login)
	tzResume(b, gone)
	if industryStalled(&b.State.Data, string(TaskIndRefine), login+60) {
		t.Fatalf("project stalled at login after a restart: %s", industryStallWhy(&b.State.Data, login+60))
	}
}

func TestParseLegacyDowntime(t *testing.T) {
	wins, err := parseLegacyDowntime(`[{"f":100,"t":200},{"f":300,"t":450}]`)
	if err != nil || len(wins) != 2 || wins[1] != (downWindow{From: 300, To: 450}) {
		t.Fatalf("parseLegacyDowntime = %v, %v", wins, err)
	}
	if _, err := parseLegacyDowntime(`[{"f":1,`); err == nil {
		t.Fatal("truncated legacy ledger parsed")
	}
}
