package planner

// CapRoom tracks how many more claims the enforced backend and seat caps admit while one
// parallel group is being started. It starts from the occupancy snapshot, so the runs already
// active count, and each Claim takes one slot from the backend and the seat it names.
type CapRoom struct {
	backendCaps map[string]int
	seatCaps    map[string]int
	byBackend   map[string]int
	bySeat      map[string]int
}

// NewCapRoom starts the count from snap for the given enforced caps (zero included).
func NewCapRoom(snap OccupancySnapshot, backendCaps, seatCaps map[string]int) *CapRoom {
	room := &CapRoom{
		backendCaps: backendCaps,
		seatCaps:    seatCaps,
		byBackend:   map[string]int{},
		bySeat:      map[string]int{},
	}
	for b, n := range snap.ByBackend {
		room.byBackend[b] = n
	}
	for s, n := range snap.BySeat {
		room.bySeat[s] = n
	}
	return room
}

// Fits reports whether one more run on backend under seat stays within every cap that names
// the backend or the seat. A key with no cap never refuses. An empty name is uncapped.
func (c *CapRoom) Fits(backend, seat string) bool {
	if cap, ok := c.backendCaps[backend]; backend != "" && ok && c.byBackend[backend]+1 > cap {
		return false
	}
	if cap, ok := c.seatCaps[seat]; seat != "" && ok && c.bySeat[seat]+1 > cap {
		return false
	}
	return true
}

// Claim counts one run on backend under seat against the caps.
func (c *CapRoom) Claim(backend, seat string) {
	if backend != "" {
		c.byBackend[backend]++
	}
	if seat != "" {
		c.bySeat[seat]++
	}
}
