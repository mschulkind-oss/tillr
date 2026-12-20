package capacity

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func sumIdle(m map[string]int) int {
	total := 0
	for _, k := range ClosedIdleReasons {
		total += m[k]
	}
	return total
}

func TestComputeAllSevenIdleReasonsAndSumInvariant(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   PassInput
		want map[string]int
	}{
		{
			name: "empty-queue-no-eligible-work",
			in:   PassInput{LaneCap: 4, ActiveOrdinary: 1, ActiveExpress: 1},
			want: map[string]int{ReasonNoEligibleWork: 3},
		},
		{
			name: "all-seven-reasons-across-idle-slots",
			in: PassInput{
				LaneCap:        8,
				ActiveOrdinary: 1,
				ActiveExpress:  2,
				HeldReasons: []string{
					"trunk-broken",
					"shared-path-held",
					"waits-on-pieces",
					"owner-only-owed",
					"backend-closed",
					"not-due",
				},
			},
			want: map[string]int{
				ReasonTrunkRepairLock: 1,
				ReasonPathFence:       1,
				ReasonDependencyWait:  1,
				ReasonOwnerWait:       1,
				ReasonBackendAlarm:    1,
				ReasonOther:           1,
				ReasonNoEligibleWork:  1,
			},
		},
		{
			name: "more-held-items-than-idle-slots-caps-sum",
			in: PassInput{
				LaneCap:        3,
				ActiveOrdinary: 1,
				HeldReasons: []string{
					"trunk-unproved",
					"fence-overlap",
					"blocked",
					"question-open",
				},
			},
			want: map[string]int{
				ReasonTrunkRepairLock: 1,
				ReasonPathFence:       1,
			},
		},
		{
			name: "full-utilization-zero-idle",
			in: PassInput{
				LaneCap:        3,
				ActiveOrdinary: 3,
				ActiveExpress:  1,
				HeldReasons:    []string{"blocked", "owner-only-owed"},
			},
			want: map[string]int{},
		},
		{
			name: "over-cap-clamped-to-zero-idle",
			in: PassInput{
				LaneCap:        2,
				ActiveOrdinary: 4,
				HeldReasons:    []string{"blocked"},
			},
			want: map[string]int{},
		},
		{
			name: "prefixed-reasons-classify-correctly",
			in: PassInput{
				LaneCap:        5,
				ActiveOrdinary: 0,
				HeldReasons: []string{
					"trunk-rewritten: abc123",
					"held behind milestone cutoff 2026-12-01",
					"icebox: parked",
					"backend-missing: codex",
					"gate-stalled",
				},
			},
			want: map[string]int{
				ReasonTrunkRepairLock: 1,
				ReasonPathFence:       1,
				ReasonOwnerWait:       1,
				ReasonBackendAlarm:    1,
				ReasonOther:           1,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Compute(tc.in)
			if len(got.IdleReasons) != len(ClosedIdleReasons) {
				t.Fatalf("IdleReasons has %d keys, want %d closed keys", len(got.IdleReasons), len(ClosedIdleReasons))
			}
			wantIdle := max(0, tc.in.LaneCap-tc.in.ActiveOrdinary)
			if gotSum := sumIdle(got.IdleReasons); gotSum != wantIdle {
				t.Fatalf("sum(idle_reasons) = %d, want %d (lane_cap=%d, active_ordinary=%d)", gotSum, wantIdle, got.LaneCap, got.ActiveOrdinary)
			}
			for _, k := range ClosedIdleReasons {
				if got.IdleReasons[k] != tc.want[k] {
					t.Errorf("idle_reasons[%q] = %d, want %d", k, got.IdleReasons[k], tc.want[k])
				}
			}
		})
	}
}

func TestRecordIfChangedSuppression(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")

	// Initialize store schema.
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	s.Close()

	// countEvents counts drain.capacity rows in state.db, which must stay zero.
	stateEvents := func() int {
		rs, err := store.OpenRead(ctx, storePath)
		if err != nil {
			t.Fatalf("store.OpenRead: %v", err)
		}
		defer rs.Close()
		var n int
		if err := rs.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, EventKind).Scan(&n)
		}); err != nil {
			t.Fatalf("count events: %v", err)
		}
		return n
	}
	countEvents := func() int {
		r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
		if err != nil {
			t.Fatalf("telemetrydb.OpenRead: %v", err)
		}
		defer r.Close()
		n, err := r.Count(ctx, EventKind)
		if err != nil {
			t.Fatalf("count samples: %v", err)
		}
		return int(n)
	}

	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s1 := Compute(PassInput{LaneCap: 2, ActiveOrdinary: 0})

	// 1. First summary is recorded.
	recorded, err := RecordIfChanged(ctx, storePath, s1, at)
	if err != nil || !recorded {
		t.Fatalf("first RecordIfChanged = (%v, %v), want (true, nil)", recorded, err)
	}
	if n := countEvents(); n != 1 {
		t.Fatalf("event count = %d, want 1", n)
	}

	// 2. Identical summary is suppressed (idle-loop spam prevention).
	recorded, err = RecordIfChanged(ctx, storePath, s1, at.Add(time.Minute))
	if err != nil || recorded {
		t.Fatalf("repeat RecordIfChanged = (%v, %v), want (false, nil)", recorded, err)
	}
	if n := countEvents(); n != 1 {
		t.Fatalf("event count after repeat = %d, want 1", n)
	}

	// 3. Full utilization (0 idle) differs and is recorded.
	s2 := Compute(PassInput{LaneCap: 2, ActiveOrdinary: 2, ActiveExpress: 1})
	recorded, err = RecordIfChanged(ctx, storePath, s2, at.Add(2*time.Minute))
	if err != nil || !recorded {
		t.Fatalf("changed RecordIfChanged = (%v, %v), want (true, nil)", recorded, err)
	}
	if n := countEvents(); n != 2 {
		t.Fatalf("event count after change = %d, want 2", n)
	}

	// 4. Repeating full utilization is suppressed.
	recorded, err = RecordIfChanged(ctx, storePath, s2, at.Add(3*time.Minute))
	if err != nil || recorded {
		t.Fatalf("repeat full-util RecordIfChanged = (%v, %v), want (false, nil)", recorded, err)
	}
	if n := countEvents(); n != 2 {
		t.Fatalf("event count after repeat full-util = %d, want 2", n)
	}

	// 5. Reverting back to s1 differs from the last recorded event and is recorded.
	recorded, err = RecordIfChanged(ctx, storePath, s1, at.Add(4*time.Minute))
	if err != nil || !recorded {
		t.Fatalf("reverted RecordIfChanged = (%v, %v), want (true, nil)", recorded, err)
	}
	if n := countEvents(); n != 3 {
		t.Fatalf("event count after revert = %d, want 3", n)
	}
	if n := stateEvents(); n != 0 {
		t.Fatalf("state.db drain.capacity rows = %d, want 0 (telemetry only)", n)
	}
}
