package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

// A freshly leased, unspawned worker is staging, not dead; a visible process is alive; a
// worker with neither is dead.
func TestWorkerStatusLabelsStagingApartFromDead(t *testing.T) {
	cases := []struct {
		name string
		w    drain.Worker
		want string
	}{
		{"alive process", drain.Worker{Alive: true, PID: 42}, "alive"},
		{"unspawned stage", drain.Worker{Staging: true}, "staging"},
		{"no process no stage", drain.Worker{}, "dead"},
	}
	for _, c := range cases {
		if got := workerStatus(c.w); got != c.want {
			t.Errorf("%s: workerStatus = %q, want %q", c.name, got, c.want)
		}
	}
}
