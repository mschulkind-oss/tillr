package planner

// ExpandDispatchRoadmapSet returns the roadmaps admitted by --roadmap focus: the roots plus every
// roadmap reachable from them through child links. It returns nil when there are no roots, and it
// terminates on cyclic or self links because each roadmap is visited once.
func ExpandDispatchRoadmapSet(roots []string, links map[string][]string) map[string]bool {
	if len(roots) == 0 {
		return nil
	}
	set := make(map[string]bool, len(roots))
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		roadmap := queue[0]
		queue = queue[1:]
		if set[roadmap] {
			continue
		}
		set[roadmap] = true
		queue = append(queue, links[roadmap]...)
	}
	return set
}
