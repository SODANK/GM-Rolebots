package rolebots

import "context"

// Who can be jumped by another bot in a system nobody is watching.
//
// The rule is a location, not a career: a pilot with a ship in space is exposed,
// whatever its phase says it is doing. Traveling, approaching a station, loading
// a gang hauler at a belt, carrying a courier crate, surveying moons: all of it
// happens out where a pirate can land on it. The only shelter in space is a
// force field that admits the pilot (TaskDef.Sheltered), and a projected system,
// which the embodied tier owns (combat_botvbot.go piratePredationPass skips it).
//
// TaskDef.Exposed is a different, narrower question: whether NPC rats can reach
// the pilot (exposedInSpace, combat_abstract.go). Rats live on belts and sites;
// a pilot between gates meets none. The bot-versus-bot queries all read
// pvpExposedWhere instead, so a phase can never opt out of being prey by
// forgetting a flag.

var (
	dialTransitPreyWeight = &pvpDial{key: "rolebots.prey.transitWeight", def: 0.5, lo: 0, hi: 2, step: 0.05,
		label: "Prey-pick weight of a ship crossing a system (1 = as likely as one parked working)"}
	dialHiddenPreyWeight = &pvpDial{key: "rolebots.prey.hiddenWeight", def: 0.25, lo: 0, hi: 2, step: 0.05,
		label: "Prey-pick weight of a ship lying low off-grid (criminal timer, safe spot)"}
)

func exposureDials() []*pvpDial {
	return []*pvpDial{dialTransitPreyWeight, dialHiddenPreyWeight}
}

// shelteredPhases lists the phases registered Sheltered, in a stable order for
// SQL arguments. Built on demand: the registry is filled in init() and fixed after.
func shelteredPhases() []string {
	var out []string
	for kind, def := range taskRegistry {
		if def.Sheltered {
			out = append(out, string(kind))
		}
	}
	return out
}

// pvpExposedWhere is the WHERE fragment every bot-versus-bot candidate query
// uses, over rolebot_state s joined to character_ c: in space, and not in a
// sheltered phase. args are its placeholders' values, in order.
func pvpExposedWhere() (where string, args []interface{}) {
	where = "COALESCE(c.stationID, 0) = 0"
	sh := shelteredPhases()
	if len(sh) == 0 {
		return where, nil
	}
	where += " AND s.phase NOT IN (" + placeholders(len(sh)) + ")"
	for _, p := range sh {
		args = append(args, p)
	}
	return where, args
}

// pvpExposedPhase is pvpExposedWhere's phase half for a pilot already loaded:
// true unless the phase shelters it. The location half (docked or not) is the
// caller's, which holds the run.
func pvpExposedPhase(phase string) bool {
	d, ok := taskDef(phase)
	return !ok || !d.Sheltered
}

// preyVisibility is how readily a pirate lands on a pilot in this phase,
// as a weight on the abstract prey pick (pickAbstractPrey). A ship parked at a
// belt, a site or a gate sits still to be found; one crossing the system is a
// moving target between warps; one lying low off-grid has to be hunted down.
// Pure apart from the dials.
func preyVisibility(phase string) float64 {
	switch TaskKind(phase) {
	case TaskTravel, TaskTravelDock:
		return dialTransitPreyWeight.Get()
	}
	if postureFor(phase) == PostureLieLow {
		return dialHiddenPreyWeight.Get()
	}
	return 1
}

// preyAcceptable is the abstract prey pick's per-candidate test: online, not one
// of the pack, not its corporation, not under amnesty, not kin, not liked by
// anyone in the pack. Shared by the snapshot pick and the gate intercept
// (transit_intercept.go), so both spare the same people.
func (m *Mod) preyAcceptable(ctx context.Context, pirates []*pvpCombatant, charID, corpID int64) bool {
	// A logged-off ship is not in space to be caught.
	if popIsOffline(charID) || underAmnesty(charID) {
		return false
	}
	for _, p := range pirates {
		if p == nil {
			continue
		}
		if p.CharID == charID || p.CorpID == corpID {
			return false
		}
		// Kin: the same alliance or the same employer faction (kinship.go). Asked of every pirate
		// in the pack, so one Guristas pilot in the gang spares a Guristas colleague.
		if m.kinToPilot(ctx, p.Self, charID) {
			return false
		}
		// Somebody the pack thinks well of is not prey (wouldRob, piracy_prey.go); one pack member's
		// friendship is enough. A friend is spared, a stranger of an opposed flag is not (standings.go).
		if m.standingToPilot(ctx, p.Self, charID) >= StandingLiked {
			return false
		}
	}
	return true
}
