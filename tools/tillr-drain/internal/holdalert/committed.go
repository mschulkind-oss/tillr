package holdalert

import "github.com/mschulkind-oss/tillr/event"

// The drain no longer emits these two kinds: the run-committed clock and its
// drain-run-committed-not-ended alert are retired. They stay registered so the recorded
// history in existing stores still reads under the tillr-drain event contract.
const (
	// RunCommittedKind was appended when a live run's lane had its own commit and a clean worktree.
	RunCommittedKind = "drain.run-committed"
	// RunCommittedClearedKind was appended when that stopped holding.
	RunCommittedClearedKind = "drain.run-committed-cleared"
)

func init() {
	for _, kind := range []string{RunCommittedKind, RunCommittedClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}
