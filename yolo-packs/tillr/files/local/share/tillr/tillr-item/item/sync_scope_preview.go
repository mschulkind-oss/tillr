package item

import "sort"

// previewScopedRanks checks source placement against the unread-item guard.
// For a selected roadmap it also reports placements from the derived ranks,
// including newly mirrored designs and their companion tasks.
func previewScopedRanks(plan syncPlan, held []orderedItem, writes []fileWrites, siblings map[string]string) ([]SyncPlacement, error) {
	if plan.allowed == nil {
		return nil, nil
	}
	roadmapScoped := plan.roadmap.staleRanks != nil
	placed := map[string]string{}
	copied := map[string]string{}
	for id, from := range siblings {
		copied[id] = from
	}
	siblings = copied
	all := map[string]orderedItem{}
	created := map[string]bool{}
	applied := map[string]bool{}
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
		if !roadmapScoped && InOrder(v.state) && v.rank == "" && !parking[v.id] && plan.allowed[v.id] {
			missing = append(missing, v.id)
		}
	}
	if !roadmapScoped {
		keys := appendKeys(last, len(missing))
		for i, id := range missing {
			v := all[id]
			v.rank = keys[i]
			all[id] = v
			last = keys[i]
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
			} else if parking[p.ItemID] {
				rank = ""
			} else if !roadmapScoped && rank == "" && InOrder(p.State) {
				rank = all[p.ItemID].rank
				if rank == "" {
					rank = appendRank[p.ItemID]
				}
			}
			all[p.ItemID] = orderedItem{id: p.ItemID, rank: rank, state: p.State, roadmap: p.RoadmapFile != "" || plan.roadmap.governingFile[p.ItemID] != ""}
			created[p.ItemID] = fw.created[p.ItemID]
			applied[p.ItemID] = true
		}
	}
	if roadmapScoped {
		apply := func(tr designMirrorTransition) {
			p := tr.payload
			v := orderedItem{id: tr.id, state: tr.toState, rank: p.Rank, roadmap: p.RoadmapFile != ""}
			if parking[tr.id] || p.State == "blocked" || tr.isPark {
				v.rank = ""
			} else if rr := plan.roadmap.ranks[tr.id]; rr != "" {
				v.rank = rr
			}
			all[tr.id] = v
			created[tr.id] = tr.isCreate
			applied[tr.id] = true
			needs[tr.id] = p.Rank == "" && InOrder(p.State) && p.State != "blocked"
		}
		for _, tr := range plan.designMirror.creates {
			apply(tr)
		}
		for _, tr := range plan.designMirror.updates {
			apply(tr)
		}
		for _, transitions := range [][]designMirrorTransition{plan.designMirror.resolves, plan.designMirror.closes} {
			for _, tr := range transitions {
				v := all[tr.id]
				v.state = tr.toState
				all[tr.id] = v
			}
		}
		for id := range plan.roadmap.governingFile {
			if v, ok := all[id]; ok {
				v.roadmap = true
				if !applied[id] {
					if rr := plan.roadmap.ranks[id]; rr != "" {
						v.rank = rr
					} else if parking[id] {
						v.rank = ""
					}
				}
				all[id] = v
			}
		}
		for _, id := range plan.roadmap.orderedIDs {
			if created[id] || needs[id] {
				placed[id] = ""
			}
		}
		for _, p := range plan.placements {
			if applied[p.id] && needs[p.id] && plan.roadmap.ranks[p.id] == "" {
				placed[p.id] = ""
			}
		}
	}
	ordered := func(id, from string) []orderedItem {
		rest := []orderedItem{}
		for _, v := range all {
			if v.id == id {
				continue
			}
			if from != "" && !InOrder(v.state) && (v.rank == "" || (v.id != from && siblings[v.id] != from)) {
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
		pos = afterStaleRoadmapTie(all[p.id], p.from, rest, pos, plan.allowed, plan.roadmap)
		if err := insert(p.id, p.from, rest, pos); err != nil {
			return nil, err
		}
		siblings[p.id] = p.from
		placed[p.id] = p.from
	}
	if !roadmapScoped {
		return nil, nil
	}
	places := map[string]int{}
	for _, v := range ordered("", "") {
		if InOrder(v.state) {
			places[v.id] = len(places) + 1
		}
	}
	return placementReport(places, placed), nil
}
