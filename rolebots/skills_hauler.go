package rolebots

// The hauler road (goalHauler): any pilot that carries goods for a living trains
// its racial Industrial to I, so its trade fit can be an industrial instead of a
// frigate.
//
// The generic fit goal ("opens Badger") never reliably got there: a young pilot's
// aspirational pool often holds no industrial (candidatePool drops a hull nobody can
// fly), so the goal touched no fit and priced at zero, and builders bought their
// bill of materials 130 m3 at a time. This road prices the step directly, like the
// mining cruiser road. One level, exempt from the step cap; the levels past I stay
// the generic deepen goal's and the lifter's (skills_lift.go).

const (
	// haulerOpenWorth is what opening the hull is worth on the pool anchor. An
	// industrial's hold is an order of magnitude over a frigate's, so a full ship.
	haulerOpenWorth = 1.0
	haulerRoadWhy   = "the road to its empire's industrial"
)

// haulWeight is how much of this pilot's work is carrying goods: the builder's bill
// home, the trader's stock, and the miner's share (miningHaulShare). Zero for a pilot
// that does none of it.
func (p *skillPlanner) haulWeight() float64 {
	return haulWeightOf(p.wIndustry, p.wTrade, p.wMine)
}

// haulWeightOf is haulWeight with its inputs read. Pure.
func haulWeightOf(wIndustry, wTrade, wMine float64) float64 {
	w := wIndustry + wTrade + miningHaulShare*wMine
	if w < 0 {
		return 0
	}
	return w
}

// haulerGoals is the next step on the road to racial Industrial I, or nothing once
// it is trained (or queued) or the pilot hauls nothing.
func (p *skillPlanner) haulerGoals() []iceGoal {
	if p.haulWeight() <= 0 {
		return nil
	}
	ind := p.skillByName(racialShip(p.raceID, "Industrial"))
	if ind == 0 || p.levels[ind] >= 1 {
		return nil
	}
	road, ok := p.chainFor(ind, 1)
	if !ok || len(road) == 0 {
		return nil
	}
	step := road[0]
	leadsTo := ind
	if step.TypeID == ind {
		leadsTo = 0
	}
	return []iceGoal{{step.TypeID, step.Level, leadsTo, haulerRoadWhy}}
}

// evaluateHauler prices a step on the road: the whole opening, shared over the
// road's steps by their training time (iceRoadValue).
func (p *skillPlanner) evaluateHauler(g *skillGoal) {
	g.valued = true
	g.value = 0
	w := p.haulWeight()
	if w <= 0 || p.poolRef <= 0 {
		return
	}
	ind := p.skillByName(racialShip(p.raceID, "Industrial"))
	if ind == 0 {
		return
	}
	road, ok := p.chainFor(ind, 1)
	if !ok {
		return
	}
	roadMins, _, _ := p.chainCost(road)
	g.value = iceRoadValue(w, p.poolRef, haulerOpenWorth, 1, g.minutes, roadMins)
}
