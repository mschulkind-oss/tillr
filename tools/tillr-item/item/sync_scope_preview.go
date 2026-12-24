package item

import "sort"

// previewScopedRanks models the same rank allocation and placement order as the
// writer, using insertionKeys for crowded gaps. Only partial previews need the
// unread-item refusal; ordinary previews keep their existing position-only model.
func previewScopedRanks(plan syncPlan, held []orderedItem, writes []fileWrites, siblings map[string]string) error {
	if plan.allowed == nil {
		return nil
	}
	copied := map[string]string{}
	for id, from := range siblings {
		copied[id] = from
	}
	siblings = copied
	all := map[string]orderedItem{}
	created := map[string]bool{}
	last := ""
	missing := []string{}
	parking := map[string]bool{}
	for _, id := range plan.report.Parked {
		parking[id] = true
	}
	for _, v := range held {
		all[v.id] = v
		if v.rank > last {
			last = v.rank
		}
		if len(plan.roadmap.ranks) == 0 && InOrder(v.state) && v.rank == "" && !parking[v.id] && plan.allowed[v.id] {
			missing = append(missing, v.id)
		}
	}
	if len(plan.roadmap.ranks) == 0 {
		keys := appendKeys(last, len(missing))
		for i, id := range missing {
			v := all[id]
			v.rank = keys[i]
			all[id] = v
			last = keys[i]
		}
	} else {
		for id, rr := range plan.roadmap.ranks {
			if v, ok := all[id]; ok {
				v.rank = rr
				all[id] = v
			}
		}
	}
	needs := map[string]bool{}
	for _, fw := range plan.writes {
		for _, p := range fw.payloads {
			needs[p.ItemID] = p.Rank == "" && InOrder(p.State)
		}
	}
	appended := []string{}
	for _, p := range plan.placements {
		if needs[p.id] && plan.roadmap.ranks[p.id] == "" {
			appended = append(appended, p.id)
		}
	}
	keys := appendKeys(last, len(appended))
	appendRank := map[string]string{}
	for i, id := range appended {
		appendRank[id] = keys[i]
	}
	for _, fw := range writes {
		for _, p := range fw.payloads {
			rank := p.Rank
			if rr := plan.roadmap.ranks[p.ItemID]; rr != "" {
				rank = rr
			} else if rank == "" && InOrder(p.State) {
				rank = all[p.ItemID].rank
				if rank == "" {
					rank = appendRank[p.ItemID]
				}
			}
			all[p.ItemID] = orderedItem{id: p.ItemID, rank: rank, state: p.State, roadmap: p.RoadmapFile != ""}
			created[p.ItemID] = fw.created[p.ItemID]
		}
	}
	ordered := func(id, from string) []orderedItem {
		rest := []orderedItem{}
		for _, v := range all {
			if v.id == id {
				continue
			}
			if !InOrder(v.state) && (v.rank == "" || (v.id != from && siblings[v.id] != from)) {
				continue
			}
			rest = append(rest, v)
		}
		sort.Slice(rest, func(i, j int) bool {
			a, b := rest[i], rest[j]
			if (a.rank == "") != (b.rank == "") {
				return a.rank != ""
			}
			if a.rank != b.rank {
				return a.rank < b.rank
			}
			return a.id < b.id
		})
		return rest
	}
	insert := func(id, from string, rest []orderedItem, pos int) error {
		key, keys := scopedInsertionKeys(all[id], rest, pos, plan.allowed, false, "")
		if len(keys) == 0 && keys != nil {
			return Rejectionf("placement-gap-exhausted", id, "cannot place item %q without changing a roadmap rank", id)
		}
		if err := scopedPlacementRefusal(id, from, rest, pos, keys, plan.allowed); err != nil {
			return err
		}
		if keys == nil {
			v := all[id]
			v.rank = key
			all[id] = v
			return nil
		}
		final := append(append(append([]orderedItem{}, rest[:pos]...), all[id]), rest[pos:]...)
		for i, v := range final {
			v.rank = keys[i]
			all[v.id] = v
		}
		return nil
	}
	for _, p := range plan.placements {
		if !created[p.id] || !InOrder(all[p.id].state) || p.from == "" || p.from == p.id || all[p.from].rank == "" {
			continue
		}
		rest := ordered(p.id, p.from)
		pos := -1
		for i, v := range rest {
			if v.id == p.from {
				pos = i + 1
				break
			}
		}
		if pos < 0 {
			continue
		}
		for i := pos; i < len(rest); i++ {
			if rest[i].rank != "" && siblings[rest[i].id] == p.from {
				pos = i + 1
			}
		}
		if err := insert(p.id, p.from, rest, pos); err != nil {
			return err
		}
		siblings[p.id] = p.from
	}
	return nil
}
