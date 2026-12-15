package dst

import (
	"fmt"
	"slices"
)

// ScheduleGeneratorVersion names the byte-to-enabled-action mapping. Keep a
// resolved Case for replay: changing this mapping must not change saved cases.
const ScheduleGeneratorVersion = "schedule-v1"

// ScheduleGenerator consumes deterministic fuzz input one turn at a time.
// Enabled actions remain in the adapter's declared order; the generator never
// invents a turn or retries a refused move.
type ScheduleGenerator struct {
	input              []byte
	maxChoices         int
	maxFaults          int
	choices            int
	faults             int
	position           int
	stoppedForFaultCap bool
}

func NewScheduleGenerator(input []byte, maxChoices, maxFaults int) (*ScheduleGenerator, error) {
	if maxChoices < 1 || maxFaults < 0 || maxFaults > maxChoices {
		return nil, fmt.Errorf("invalid schedule bounds: choices=%d faults=%d", maxChoices, maxFaults)
	}
	return &ScheduleGenerator{
		input:      slices.Clone(input),
		maxChoices: maxChoices,
		maxFaults:  maxFaults,
	}, nil
}

// Next maps the next input byte to the enabled action at that stable modulo
// index. nil input means no generated turn. Once a selected action would exceed
// the fault budget, generation stops so the caller can run its baseline
// recovery suffix instead. It is not replaced with a different enabled action.
func (g *ScheduleGenerator) Next(enabled []Action, isFault func(Action) bool) (Action, bool, error) {
	if g == nil {
		return Action{}, false, fmt.Errorf("nil schedule generator")
	}
	if g.choices >= g.maxChoices || g.position >= len(g.input) || g.stoppedForFaultCap {
		return Action{}, false, nil
	}
	if len(enabled) == 0 {
		return Action{}, false, fmt.Errorf("no enabled action at generated choice %d", g.choices+1)
	}
	for i, action := range enabled {
		if action.Actor == "" || action.Op == "" {
			return Action{}, false, fmt.Errorf("incomplete enabled action at index %d", i)
		}
		if slices.Contains(enabled[:i], action) {
			return Action{}, false, fmt.Errorf("duplicate enabled action at index %d", i)
		}
	}
	selected := enabled[int(g.input[g.position])%len(enabled)]
	g.position++
	if isFault != nil && isFault(selected) {
		if g.faults >= g.maxFaults {
			g.stoppedForFaultCap = true
			return Action{}, false, nil
		}
		g.faults++
	}
	g.choices++
	return selected, true, nil
}

// Choices and Faults report generated turns accepted by the driver and fault
// turns admitted within the bound. A rejected over-budget fault is a consumed
// input byte but is not counted as either kind of turn.
func (g *ScheduleGenerator) Choices() int  { return g.choices }
func (g *ScheduleGenerator) Faults() int   { return g.faults }
func (g *ScheduleGenerator) Position() int { return g.position }
