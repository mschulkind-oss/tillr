package store

import (
	"sort"
	"strconv"
	"strings"
)

func parseLsofHolders(out []byte, selfPID int) []int {
	seen := map[int]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "p") || len(line) <= 1 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil || pid <= 0 || pid == selfPID {
			continue
		}
		seen[pid] = true
	}
	pids := make([]int, 0, len(seen))
	for pid := range seen {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids
}
