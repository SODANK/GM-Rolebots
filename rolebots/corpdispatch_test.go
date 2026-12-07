package rolebots

import (
	"testing"

	evedb "gurimoon/db"
)

func TestDispatchCap(t *testing.T) {
	for _, c := range []struct{ members, want int }{{0, 1}, {2, 1}, {3, 2}, {9, 4}} {
		if got := dispatchCap(c.members); got != c.want {
			t.Errorf("dispatchCap(%d) = %d, want %d", c.members, got, c.want)
		}
	}
}

// A contract made out to the corporation or a member goes before any public one, however
// much the public one pays; one made out to another corporation is nobody's here.
func TestDispatchMadeOutFirst(t *testing.T) {
	const corp, member, outsider = 1000, 90000001, 2000
	roster := map[int64]bool{member: true}
	ls := []evedb.CourierListing{
		{MissionID: 1, TotalReward: 50e6},
		{MissionID: 2, TotalReward: 1e6, AssigneeID: corp},
		{MissionID: 3, TotalReward: 9e6},
		{MissionID: 4, TotalReward: 2e6, AssigneeID: member},
	}
	dispatchOrder(ls, corp, roster)
	var got []int64
	for _, l := range ls {
		got = append(got, l.MissionID)
	}
	want := []int64{4, 2, 1, 3}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	if dispatchMadeOut(evedb.CourierListing{AssigneeID: outsider}, corp, roster) {
		t.Fatalf("a contract made out to another corporation is not ours")
	}
}

// Only the assignee (or a member of the assigned corporation) may see or take a private contract.
func TestCourierVisibleTo(t *testing.T) {
	cases := []struct {
		assignee, char, corp int64
		want                 bool
	}{
		{0, 5, 7, true},
		{5, 5, 7, true},
		{7, 5, 7, true},
		{8, 5, 7, false},
		{7, 5, 0, false},
	}
	for _, c := range cases {
		if got := evedb.CourierVisibleTo(c.assignee, c.char, c.corp); got != c.want {
			t.Errorf("CourierVisibleTo(%d, %d, %d) = %v, want %v", c.assignee, c.char, c.corp, got, c.want)
		}
	}
}

func TestDispatchNext(t *testing.T) {
	const now = 1_000_000
	assigned := corpDispatch{CarrierID: 5, Status: dispAssigned, AssignedAt: now - 60}
	accepted := corpDispatch{CarrierID: 5, Status: dispAccepted, AssignedAt: now - 60}
	stale := corpDispatch{CarrierID: 5, Status: dispAssigned, AssignedAt: now - dispatchStartSec - 1}
	cases := []struct {
		name     string
		d        corpDispatch
		found    bool
		state    int
		acceptor int64
		inCorp   bool
		onWay    bool
		want     string
	}{
		{"waiting", assigned, true, evedb.CourierStatePosted, 0, true, false, ""},
		{"accepted by carrier", assigned, true, evedb.CourierStateAccepted, 5, true, true, dispAccepted},
		{"taken by another", assigned, true, evedb.CourierStateAccepted, 6, true, true, dispLost},
		{"gone", assigned, false, 0, 0, true, false, dispLost},
		{"left corp", assigned, true, evedb.CourierStatePosted, 0, false, false, dispReleased},
		{"never set off", stale, true, evedb.CourierStatePosted, 0, true, false, dispReleased},
		{"slow but on its way", stale, true, evedb.CourierStatePosted, 0, true, true, ""},
		{"delivered", accepted, true, evedb.CourierStateDelivered, 5, true, false, dispDelivered},
		{"failed", accepted, true, evedb.CourierStateFailed, 5, true, false, dispFailed},
		{"in transit", accepted, true, evedb.CourierStateAccepted, 5, true, false, ""},
	}
	for _, c := range cases {
		got, _ := dispatchNext(c.d, c.found, c.state, c.acceptor, c.inCorp, c.onWay, now)
		if got != c.want {
			t.Errorf("%s: dispatchNext = %q, want %q", c.name, got, c.want)
		}
	}
}

// The dispatch rung sits right under courier-resume and under the starbase errands, so a tower
// leg goes first.
func TestDispatchRungOrder(t *testing.T) {
	names := planLadderNames()
	at := map[string]int{}
	for i, n := range names {
		at[n] = i
	}
	d, ok := at["dispatch"]
	if !ok {
		t.Fatalf("no dispatch rung in %v", names)
	}
	if at["courier-resume"] != d-1 || at["pos-errand"] > d {
		t.Fatalf("dispatch rung out of place: %v", names)
	}
}
