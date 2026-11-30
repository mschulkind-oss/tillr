package heavyrun

import "time"

// OwnerGoneGrace is how long an owner must read as not running before the proof
// treats the loop as stopped. An in-place restart is an exec from a thread other
// than the group leader: the kernel turns the old leader into a zombie until the
// executing thread takes over its identity, so HeavySupervisorRunning briefly
// answers false for a process that carries on.
const OwnerGoneGrace = time.Second

// OwnerWatch reports an owner as gone only after it has read as not running for
// the whole grace period, so a restart in place is not mistaken for a stop.
type OwnerWatch struct {
	pid      int
	start    string
	grace    time.Duration
	goneFrom time.Time
}

func NewOwnerWatch(pid int, startTicks string, grace time.Duration) *OwnerWatch {
	return &OwnerWatch{pid: pid, start: startTicks, grace: grace}
}

// Gone samples the owner and reports whether it has stayed not running for the grace.
func (w *OwnerWatch) Gone() bool {
	running, err := HeavySupervisorRunning(w.pid, w.start)
	if err != nil || running {
		w.goneFrom = time.Time{}
		return false
	}
	now := time.Now()
	if w.goneFrom.IsZero() {
		w.goneFrom = now
	}
	return now.Sub(w.goneFrom) >= w.grace
}
