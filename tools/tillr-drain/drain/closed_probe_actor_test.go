package drain

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestClosedProbeActorDoesNotRescanHistoryOnIdleWakes(t *testing.T) {
	f, l := passFixture(t, "item-a")
	backend := l.cfg.Policy.Backends["fixture"]
	backend.Probe = []string{backend.Adapter}
	l.cfg.Policy.Backends["fixture"] = backend
	mode := filepath.Join(filepath.Dir(backend.Adapter), "mode")
	setMode := func(modeText string) {
		t.Helper()
		if err := os.WriteFile(mode, []byte(modeText), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setMode("fail")
	script := "#!/bin/sh\nif [ \"$(cat '" + mode + "')\" = ok ]; then exit 0; fi\necho 'connection reset by peer' >&2\nexit 1\n"
	if err := os.WriteFile(backend.Adapter, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	backendRun(t, f, "closed-run", "fixture", 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	base := l.cfg.Now().Truncate(time.Millisecond)
	var elapsed atomic.Int64
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(elapsed.Load())) }
	ticks := make(chan time.Time)
	armed := make(chan time.Duration)
	l.actors.ClosedProbe.Timer = func(delay time.Duration) (<-chan time.Time, func()) {
		select {
		case armed <- delay:
		case <-ctx.Done():
		}
		return ticks, func() {}
	}
	before := policy.BackendOutcomesReads.Load()
	stop := l.startClosedProbeActor(ctx)
	defer func() { cancel(); stop() }()
	awaitTimer := func(want time.Duration) {
		t.Helper()
		select {
		case got := <-armed:
			if got != want {
				t.Fatalf("probe timer = %v, want %v", got, want)
			}
		case <-ctx.Done():
			t.Fatal("probe timer not armed")
		}
	}
	awaitTimer(time.Minute)
	probeCount := func(success bool) int {
		t.Helper()
		var n int
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.success')=?`, policy.BackendProbeKind, success).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < 4; i++ {
		l.actors.SignalClosedProbe()
		awaitTimer(time.Minute)
	}
	if got := probeCount(false); got != 1 {
		t.Fatalf("idle wakes ran %d failed probes, want 1", got)
	}
	setMode("ok")
	elapsed.Store(int64(time.Minute))
	select {
	case ticks <- l.cfg.Now():
	case <-ctx.Done():
		t.Fatal("probe deadline not consumed")
	}
	waitUntil := func(ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal("closed probe actor did not advance")
			case <-time.After(time.Millisecond):
			}
		}
	}
	waitUntil(func() bool { return probeCount(true) == 1 })
	if err := l.readStore(ctx, func(r *store.Reader) error {
		closed, err := readInfrastructureClosedFrom(r, nil)
		if len(closed) != 0 {
			t.Errorf("successful scheduled probe did not reopen the backend: %v", closed)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	backendRun(t, f, "answered-run", "fixture", 0)
	l.actors.SignalClosedProbe()
	waitUntil(func() bool {
		var saved bool
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM backend_outcomes o JOIN events e ON e.seq=o.terminal_seq WHERE e.kind='run.finish' AND e.object_id='answered-run')`).Scan(&saved)
		}); err != nil {
			t.Fatal(err)
		}
		return saved
	})
	if got := policy.BackendOutcomesReads.Load() - before; got != 1 {
		t.Fatalf("probe actor performed %d full outcome scans, want only the initial scan", got)
	}
}
