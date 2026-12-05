package policy

import (
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// AdapterModel identifies a resolved (adapter, model) pair for competition judge
// disjointness checks.
type AdapterModel struct {
	Adapter string
	Model   string
}

// ResolvedAdapterModels returns the (adapter, model) pairs configured for backendName.
func (p Policy) ResolvedAdapterModels(backendName string) []AdapterModel {
	b, ok := p.Backends[backendName]
	if !ok {
		return nil
	}
	adapter := filepath.Clean(b.Adapter)
	if p.Root != "" {
		if resolved, err := ResolveAdapterPath(p.Root, b.Adapter); err == nil {
			adapter = resolved
		}
	}
	if len(b.Models) > 0 {
		out := make([]AdapterModel, 0, len(b.Models))
		for _, m := range b.Models {
			out = append(out, AdapterModel{Adapter: adapter, Model: m})
		}
		return out
	}
	return []AdapterModel{{Adapter: adapter, Model: b.Model}}
}

// CheckAdapterModelDisjoint returns competition-judge-overlap if judge matches any
// entrant's resolved (adapter, model).
func CheckAdapterModelDisjoint(judge AdapterModel, entrants []AdapterModel) error {
	if judge.Adapter == "" {
		return nil
	}
	for _, e := range entrants {
		if judge.Adapter == e.Adapter && judge.Model == e.Model {
			return drainmodel.Usagef("competition-judge-overlap: judge (%s, %s) matches entrant (%s, %s)", judge.Adapter, judge.Model, e.Adapter, e.Model)
		}
	}
	return nil
}

// CheckCompetitionJudgeOverlap enforces competition-judge-overlap whenever judgeBackend's
// resolved (adapter, model) matches any entrantBackend's resolved (adapter, model).
func (p Policy) CheckCompetitionJudgeOverlap(judgeBackend string, entrantBackends []string) error {
	judgeModels := p.ResolvedAdapterModels(judgeBackend)
	for _, eb := range entrantBackends {
		entrantModels := p.ResolvedAdapterModels(eb)
		for _, jm := range judgeModels {
			if err := CheckAdapterModelDisjoint(jm, entrantModels); err != nil {
				return drainmodel.Usagef("competition-judge-overlap: judge backend %q (%s, %s) overlaps entrant backend %q", judgeBackend, jm.Adapter, jm.Model, eb)
			}
		}
	}
	return nil
}

// CheckCompetitionSeatOverlap enforces competition-judge-overlap across all backends
// configured for judgeSeat and entrantSeats.
func (p Policy) CheckCompetitionSeatOverlap(itemID, judgeSeat string, entrantSeats []string) error {
	judgeBackends := p.SeatList(judgeSeat)
	if len(judgeBackends) == 0 {
		if b := p.FirstBackend(itemID, judgeSeat); b != "" {
			judgeBackends = []string{b}
		}
	}
	var entrantBackends []string
	seen := map[string]bool{}
	for _, seat := range entrantSeats {
		list := p.SeatList(seat)
		if len(list) == 0 {
			if b := p.FirstBackend(itemID, seat); b != "" {
				list = []string{b}
			}
		}
		for _, b := range list {
			if !seen[b] {
				seen[b] = true
				entrantBackends = append(entrantBackends, b)
			}
		}
	}
	for _, jb := range judgeBackends {
		if err := p.CheckCompetitionJudgeOverlap(jb, entrantBackends); err != nil {
			return err
		}
	}
	return nil
}

// DrawSeatBackendWithoutReplacement draws an open backend from Policy.SeatLists[seat]
// without replacement (picking the least-used open backend in seat order) before
// repeating any backend.
func (p Policy) DrawSeatBackendWithoutReplacement(itemID, seat string, usedCounts map[string]int, shut map[string]bool) string {
	list := p.SeatList(seat)
	if len(list) <= 1 {
		return p.FirstBackend(itemID, seat)
	}
	var open []string
	for _, name := range list {
		if !shut[name] {
			open = append(open, name)
		}
	}
	if len(open) == 0 {
		return p.FirstBackend(itemID, seat)
	}
	best := open[0]
	bestCount := usedCounts[best]
	for _, name := range open[1:] {
		if usedCounts[name] < bestCount {
			best = name
			bestCount = usedCounts[name]
		}
	}
	return best
}
