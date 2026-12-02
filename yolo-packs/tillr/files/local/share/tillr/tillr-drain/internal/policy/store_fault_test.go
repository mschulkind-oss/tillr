package policy

import "testing"

// A run that tillr-run ended because the store was busy says nothing about the backend it
// used: the store is busy, the backend is healthy. The loop reads that ending from
// tillr-run's own stderr, so the words arrive as a diagnostic, not in the run record.
func TestReclassifyStoreFault(t *testing.T) {
	t.Parallel()
	incident := "tillr-run: reading pause request: locking protocol (15)"
	cases := []struct {
		name       string
		class      AttemptClass
		diagnostic string
		want       AttemptClass
	}{
		{"the incident's pause read", AttemptInfrastructure, incident, AttemptInterrupted},
		{"a locked database on the claim", AttemptInfrastructure, "tillr-run: store: beginning the write transaction: database is locked (5) (SQLITE_BUSY)", AttemptInterrupted},
		{"the same exit with a backend error is still the backend's", AttemptInfrastructure, "tillr-run: connection reset by peer", AttemptInfrastructure},
		{"store words the worker, not tillr-run, wrote are not tillr-run's", AttemptInfrastructure, "worker said: database is locked", AttemptInfrastructure},
		{"an answered run stays answered", AttemptAnswered, incident, AttemptAnswered},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReclassifyStoreFault(c.class, c.diagnostic); got != c.want {
				t.Fatalf("ReclassifyStoreFault(%q, %q) = %q, want %q", c.class, c.diagnostic, got, c.want)
			}
		})
	}
}
