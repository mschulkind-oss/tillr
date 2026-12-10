package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/store"
)

// TestIdleZeroClientsSkipsBackgroundSnapshotAndWSPolling verifies that with zero
// connected WebSocket clients (and no notification relay running), tillr-view serve
// runs zero background snapshot builds and zero WebSocket store polls, then serves
// fresh data on demand when /api/v1/snapshot is requested or a WS client connects,
// and returns to zero polling once the WS client disconnects.
func TestIdleZeroClientsSkipsBackgroundSnapshotAndWSPolling(t *testing.T) {
	h := newServeHarness(t)
	h.srv.disconnectedPoll = 25 * time.Millisecond

	// Append events while zero clients are attached and no relay is running.
	seq1 := h.appendEventRaw("item.record", "item", "item-seed-02")
	time.Sleep(80 * time.Millisecond)

	if got := h.srv.activeSockets(); got != 0 {
		t.Fatalf("activeSockets = %d, want 0", got)
	}
	if got := h.srv.wsPolls.Load(); got != 0 {
		t.Fatalf("wsPolls = %d with zero WS clients, want 0", got)
	}
	if got := h.srv.snapshotShare.builds.Load(); got != 0 {
		t.Fatalf("snapshotShare.builds = %d with zero clients, want 0", got)
	}

	// On-demand HTTP /api/v1/snapshot builds once and reflects the latest event_head_seq.
	resp, err := http.Get(h.http.URL + "/api/v1/snapshot")
	if err != nil {
		t.Fatalf("GET /api/v1/snapshot: %v", err)
	}
	var env struct {
		Snapshot serverSnapshot `json:"snapshot"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		resp.Body.Close()
		t.Fatalf("decoding /api/v1/snapshot: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot status = %d, want 200", resp.StatusCode)
	}
	if env.Snapshot.EventHeadSeq < seq1 {
		t.Fatalf("snapshot event_head_seq = %d, want >= %d", env.Snapshot.EventHeadSeq, seq1)
	}
	if got := h.srv.snapshotShare.builds.Load(); got != 1 {
		t.Fatalf("snapshotShare.builds after first HTTP snapshot = %d, want 1", got)
	}

	// Connect one WS client, confirm it receives an invalidation, then disconnect it.
	conn := h.dial(t)
	waitForCondition(t, "ws client tracked and polled", func() bool {
		return h.srv.activeSockets() == 1 && h.srv.wsPolls.Load() >= 1
	})
	seq2 := h.appendEventRaw("item.record", "item", "item-seed-03")
	frame := readInvalidation(t, conn, hangGuard)
	if frame.EventHeadSeq != seq2 {
		t.Fatalf("invalidation event_head_seq = %d, want %d", frame.EventHeadSeq, seq2)
	}

	_ = conn.Close()
	waitForCondition(t, "ws client untracked after close", func() bool {
		return h.srv.activeSockets() == 0
	})
	// Allow the streamInvalidations goroutine to finish unwinding.
	time.Sleep(50 * time.Millisecond)
	pollsAfterClose := h.srv.wsPolls.Load()
	buildsAfterClose := h.srv.snapshotShare.builds.Load()

	// Append another event with zero clients attached: neither WS polling nor snapshot builds should run.
	h.appendEventRaw("item.record", "item", "item-seed-04")
	time.Sleep(100 * time.Millisecond)

	if got := h.srv.wsPolls.Load(); got != pollsAfterClose {
		t.Fatalf("wsPolls advanced from %d to %d after all WS clients disconnected", pollsAfterClose, got)
	}
	if got := h.srv.snapshotShare.builds.Load(); got != buildsAfterClose {
		t.Fatalf("snapshotShare.builds advanced from %d to %d with zero clients", buildsAfterClose, got)
	}
}

// TestIdleRestartWatchReusesStoreAndSkipsRedundantScans verifies that the server's
// restart watch probe uses an O(1) covering index query on the existing read-only store
// handle and skips restart.ReadState when no new drain.restart-requested event has landed.
func TestIdleRestartWatchReusesStoreAndSkipsRedundantScans(t *testing.T) {
	h := newServeHarness(t)
	ctx := context.Background()

	// Verify query plan uses covering index idx_events_kind_seq.
	var plan []string
	if err := h.srv.store.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`EXPLAIN QUERY PLAN SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ?`, restart.RequestKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	joinedPlan := strings.Join(plan, " | ")
	if !strings.Contains(joinedPlan, "idx_events_kind_seq") {
		t.Fatalf("restart watch probe plan = %q, want USING COVERING INDEX idx_events_kind_seq", joinedPlan)
	}

	lastReqSeq := int64(-1)
	pending, err := h.srv.hasPendingRestart(ctx, nil, &lastReqSeq)
	if err != nil {
		t.Fatalf("initial hasPendingRestart: %v", err)
	}
	if pending {
		t.Fatal("initial hasPendingRestart = true, want false")
	}
	if got := h.srv.restartWatchScans.Load(); got != 1 {
		t.Fatalf("restartWatchScans after initial check = %d, want 1", got)
	}

	// Unrelated store activity must not trigger additional restart.ReadState scans.
	h.appendEventRaw("item.record", "item", "item-seed-02")
	h.appendEventRaw("run.record", "run", "run-99")
	for i := 0; i < 5; i++ {
		pending, err = h.srv.hasPendingRestart(ctx, nil, &lastReqSeq)
		if err != nil {
			t.Fatalf("idle hasPendingRestart[%d]: %v", i, err)
		}
		if pending {
			t.Fatalf("idle hasPendingRestart[%d] = true, want false", i)
		}
	}
	if got := h.srv.restartWatchScans.Load(); got != 1 {
		t.Fatalf("restartWatchScans after unrelated events = %d, want 1 (should skip ReadState)", got)
	}

	// Filing a real restart request for RoleView advances MAX(seq) and triggers detection.
	if _, err := restart.File(ctx, h.store, restart.RoleView, time.Now()); err != nil {
		t.Fatalf("filing restart request: %v", err)
	}
	pending, err = h.srv.hasPendingRestart(ctx, nil, &lastReqSeq)
	if err != nil {
		t.Fatalf("hasPendingRestart after filing request: %v", err)
	}
	if !pending {
		t.Fatal("hasPendingRestart after filing RoleView request = false, want true")
	}
	if got := h.srv.restartWatchScans.Load(); got != 2 {
		t.Fatalf("restartWatchScans after filing request = %d, want 2", got)
	}
}

// TestWSPrimeSkipsFullEventsScanAndBoundsLargeBurst verifies that changeDetector.probe
// does not scan the entire events table during initial prime(), and bounds large bursts
// while still invalidating the snapshot resource.
func TestWSPrimeSkipsFullEventsScanAndBoundsLargeBurst(t *testing.T) {
	h := newServeHarness(t)
	ctx := context.Background()

	h.appendEventRaw("item.record", "item", "item-seed-02")
	h.appendEventRaw("item.record", "item", "item-seed-03")

	d := newChangeDetector(h.srv)
	p, err := d.probe(ctx)
	if err != nil {
		t.Fatalf("unprimed probe: %v", err)
	}
	if p.eventHead <= 0 {
		t.Fatalf("unprimed probe eventHead = %d, want > 0", p.eventHead)
	}
	if len(p.resources) != 0 {
		t.Fatalf("unprimed probe returned resources %v, want empty (must not scan events from seq 0)", p.resources)
	}

	// Prime normally, then append one event -> incremental resources are returned.
	if err := d.prime(ctx); err != nil {
		t.Fatalf("prime: %v", err)
	}
	seq := h.appendEventRaw("item.record", "item", "item-seed-04")
	frame, changed, err := d.poll(ctx)
	if err != nil {
		t.Fatalf("incremental poll: %v", err)
	}
	if !changed || frame.EventHeadSeq != seq {
		t.Fatalf("incremental poll = (%+v, %v), want changed at seq %d", frame, changed, seq)
	}
	if strings.Join(frame.Changed, ",") != "items:item-seed-04,snapshot" {
		t.Fatalf("incremental poll changed = %v, want [items:item-seed-04 snapshot]", frame.Changed)
	}

	// Simulate a delta exceeding wsMaxIncrementalEvents: probe skips scanning the burst,
	// and poll still invalidates snapshot.
	d.eventHead = seq - wsMaxIncrementalEvents - 10
	pBurst, err := d.probe(ctx)
	if err != nil {
		t.Fatalf("burst probe: %v", err)
	}
	if len(pBurst.resources) != 0 {
		t.Fatalf("burst probe returned resources %v, want empty when delta > wsMaxIncrementalEvents", pBurst.resources)
	}
	burstFrame, burstChanged, err := d.poll(ctx)
	if err != nil {
		t.Fatalf("burst poll: %v", err)
	}
	if !burstChanged || strings.Join(burstFrame.Changed, ",") != "snapshot" {
		t.Fatalf("burst poll = (%+v, %v), want changed=[snapshot]", burstFrame, burstChanged)
	}
}
