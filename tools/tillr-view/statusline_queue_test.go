package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	runddl "github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	tokenBreakerReason = "retry-circuit-breaker: 1 failed attempts, 16996037 tokens in generation (ceiling: 4 attempts / 15000000 tokens)"
	statuslineCutoffM  = `INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES
		('release_cutoff', '{"target":"m","kind":"item","rank":"m","item_id":"item-cutoff"}', 'operator', '', 'owner')`
)

var statuslineQueueNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// queuedItemSQL files one in-queue item at a rank.
func queuedItemSQL(id, rank string) string {
	return fmt.Sprintf(`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES ('%s','%s','in-queue',1,'%s')`, id, id, rank)
}

// holdSQL records the planner's newest decision for an item as a hold.
func holdSQL(id, reason string) string {
	return fmt.Sprintf(`INSERT INTO dispatches (decision_id, item_id, action, reason, dispatched_at) VALUES ('d-%s','%s','hold','%s',1)`, id, id, reason)
}

func seedStatuslineDisposition(t *testing.T, storePath string, complete bool, reasons map[string]string) {
	t.Helper()
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		seq, err := tx.Reader().EventHeadSeq()
		if err != nil {
			return err
		}
		p := readiness.QueueDisposition{Complete: complete, InputSeq: seq, ReadAtMS: statuslineQueueNow.Add(-time.Minute).UnixMilli(), Items: map[string]readiness.QueueDispositionItem{}}
		for id, reason := range reasons {
			action := "hold"
			if reason == "" {
				action = "dispatch"
			}
			p.Items[id], _ = readiness.PlannerQueueDisposition(action, reason)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO queue_disposition VALUES (1,?)`, string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func execStatuslineStore(t *testing.T, storePath string, statements ...string) {
	t.Helper()
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		for _, q := range statements {
			if _, err := tx.Exec(q); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// statuslineBoth runs the face as text and as JSON and requires the two to carry the same line
// and the queue partition to add up.
func statuslineBoth(t *testing.T, storePath string) statuslinePayload {
	t.Helper()
	loopDir := t.TempDir()
	args := []string{"--store", storePath, "--loop-dir", loopDir, "--now", statuslineQueueNow.Format(time.RFC3339)}
	var text, raw bytes.Buffer
	if code := statuslineFace(args, &text); code != record.ExitOK {
		t.Fatalf("statusline exit %d: %s", code, text.String())
	}
	if code := statuslineFace(append(args, "--json"), &raw); code != record.ExitOK {
		t.Fatalf("statusline --json exit %d: %s", code, raw.String())
	}
	var p statuslinePayload
	if err := json.Unmarshal(raw.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if text.String() != p.Text+"\n" {
		t.Fatalf("text output %q differs from JSON text %q", text.String(), p.Text)
	}
	sum := 0
	for _, h := range p.QueueHolds {
		sum += h.Count
	}
	if p.QueueInputSeq != nil && (p.RunnableQueued+p.HeldQueued != p.Queued || sum != p.HeldQueued) {
		t.Fatalf("queue partition does not add up: queued=%d runnable=%d held=%d holds=%+v", p.Queued, p.RunnableQueued, p.HeldQueued, p.QueueHolds)
	}
	return p
}

// queueSegment is the text segment that reports queue inventory.
func queueSegment(text string) string {
	for _, seg := range strings.Split(text, " · ") {
		if strings.Contains(seg, "ready") || strings.Contains(seg, "waiting") || strings.Contains(seg, "deferred") || strings.Contains(seg, "needs-owner") || strings.Contains(seg, "faulted") {
			return seg
		}
	}
	return ""
}

func dumpStatuslineTables(t *testing.T, storePath string) string {
	t.Helper()
	s, err := store.OpenRead(t.Context(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var b strings.Builder
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, table := range []string{"items", "item_criteria", "dispatches", "runs", "drain_runtime_config", "queue_disposition"} {
			rows, err := r.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
			if isMissingTable(err) {
				continue
			}
			if err != nil {
				return err
			}
			cols, err := rows.Columns()
			if err != nil {
				rows.Close()
				return err
			}
			for rows.Next() {
				vals := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := rows.Scan(ptrs...); err != nil {
					rows.Close()
					return err
				}
				fmt.Fprintf(&b, "%s %v\n", table, vals)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TILLR-489 c2: two items above the generation token ceiling rendered as a bare "2 ready", so a
// fully held queue with 0 workers looked like runnable supply the drain was failing to dispatch.
func TestStatuslineTILLR489TokenHeldQueueIsNotRunnableSupply(t *testing.T) {
	for _, active := range []bool{true, false} {
		t.Run(fmt.Sprintf("loop active %v", active), func(t *testing.T) {
			storePath := newEmptyStatuslineStore(t)
			execStatuslineStore(t, storePath,
				queuedItemSQL("hotpath-build", "a"), holdSQL("hotpath-build", tokenBreakerReason),
				queuedItemSQL("hotpath-companion", "b"), holdSQL("hotpath-companion", tokenBreakerReason))
			rev := shortStatuslineRevision(statuslineRevisionProvider())
			prefix := "⚠ LOOP STOPPED · " + statuslineTillrLabel(rev, "stopped")
			if active {
				execStatuslineStore(t, storePath, fmt.Sprintf(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-1', %d, %d, %d)`,
					statuslineQueueNow.Add(-time.Hour).UnixMilli(), statuslineQueueNow.UnixMilli(), statuslineQueueNow.Add(time.Minute).UnixMilli()))
				prefix = statuslineTillrLabel(rev, "0/")
			}
			seedStatuslineDisposition(t, storePath, true, map[string]string{"hotpath-build": tokenBreakerReason, "hotpath-companion": tokenBreakerReason})
			before := dumpStatuslineTables(t, storePath)

			p := statuslineBoth(t, storePath)
			if p.Queued != 2 || p.RunnableQueued != 0 || p.HeldQueued != 2 || p.AdmittedQueued != nil {
				t.Errorf("queue counts = %+v", p)
			}
			want := []statuslineQueueHold{{Reason: "retry-circuit-breaker", Kind: "token-budget", Label: "token-budget", Class: "needs you", Scope: "queue", Count: 2}}
			if !reflect.DeepEqual(p.QueueHolds, want) {
				t.Errorf("queue_holds = %+v, want %+v", p.QueueHolds, want)
			}
			if got := queueSegment(p.Text); got != "2 faulted" {
				t.Errorf("queue segment = %q", got)
			}
			if !strings.HasPrefix(p.Text, prefix) {
				t.Errorf("text = %q, want prefix %q", p.Text, prefix)
			}
			if p.Starvation != nil || strings.Contains(p.Text, "starved:") {
				t.Errorf("a valid budget hold raised a starvation alert: %q", p.Text)
			}
			if after := dumpStatuslineTables(t, storePath); after != before {
				t.Errorf("statusline changed the store:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

func TestStatuslineQueueHoldReasons(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reasons     map[string]string
		ready, held int
		labels      []string
		segment     string
	}{
		{"mixed ready breaker backend and cutoff", map[string]string{"a": "", "b": tokenBreakerReason, "c": "backend-window", "d": "held behind milestone cutoff"}, 1, 3, []string{"backend-window", "milestone-cutoff", "token-budget"}, "1 ready, 1 waiting, 1 deferred, 1 faulted"},
		{"all held", map[string]string{"a": "run-link-missing", "b": "repeating-call"}, 0, 2, []string{"repeating-call", "run-link-missing"}, "2 faulted"},
		{"all ready including capacity waits", map[string]string{"a": "", "b": "agent-limit", "c": "no-lane"}, 3, 0, nil, "3 ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := newEmptyStatuslineStore(t)
			for id := range tc.reasons {
				execStatuslineStore(t, path, queuedItemSQL(id, id))
			}
			seedStatuslineDisposition(t, path, true, tc.reasons)
			p := statuslineBoth(t, path)
			var labels []string
			for _, h := range p.QueueHolds {
				labels = append(labels, h.Label)
			}
			if p.QueueInputSeq == nil || p.RunnableQueued != tc.ready || p.HeldQueued != tc.held || !reflect.DeepEqual(labels, tc.labels) || queueSegment(p.Text) != tc.segment {
				t.Fatalf("unexpected disposition: %+v", p)
			}
		})
	}
}

func TestStatuslineQueueDispositionAfterBuildStarted(t *testing.T) {
	path := newEmptyStatuslineStore(t)
	execStatuslineStore(t, path, runddl.RunDDL, queuedItemSQL("dispatched", "a"), queuedItemSQL("ready", "b"), queuedItemSQL("held", "c"))
	seedStatuslineDisposition(t, path, true, map[string]string{"dispatched": "", "ready": "", "held": tokenBreakerReason})
	before := statuslineBoth(t, path)
	if before.Queued != 3 || queueSegment(before.Text) != "2 ready, 1 faulted" {
		t.Fatalf("unexpected queue before dispatch: %+v", before)
	}

	execStatuslineStore(t, path,
		fmt.Sprintf(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at)
			VALUES ('run-build','dispatched','lane-1','pi','running',%d,0)`, statuslineQueueNow.UnixMilli()),
		fmt.Sprintf(`INSERT INTO events (ts,kind,object_type,object_id,payload)
			VALUES (%d,'drain.build-started','build','drain-1','{"role":"drain","pid":1}')`, statuslineQueueNow.UnixMilli()))
	after := statuslineBoth(t, path)
	if after.Queued != 2 || after.RunnableQueued != 1 || after.HeldQueued != 1 || queueSegment(after.Text) != "1 ready, 1 faulted" ||
		after.QueueInputSeq == nil || before.QueueInputSeq == nil || *after.QueueInputSeq != *before.QueueInputSeq {
		t.Fatalf("unexpected queue after drain.build-started: %+v", after)
	}
}

func TestStatuslineQueueDispositionUnavailable(t *testing.T) {
	path := newEmptyStatuslineStore(t)
	execStatuslineStore(t, path, queuedItemSQL("a", "a"), queuedItemSQL("b", "b"), holdSQL("a", tokenBreakerReason))
	check := func() {
		t.Helper()
		p := statuslineBoth(t, path)
		if p.QueueInputSeq != nil || p.QueueLastPlanned != nil || p.Queued != 2 || queueSegment(p.Text) != "" || !strings.Contains(p.Text, "2 queued (readiness unavailable)") {
			t.Fatalf("unexpected queue: %+v", p)
		}
	}
	check() // An old per-item hold is not a complete pass.
	seedStatuslineDisposition(t, path, false, map[string]string{"a": "", "b": ""})
	check()
	seedStatuslineDisposition(t, path, true, map[string]string{"a": ""})
	check()
	seedStatuslineDisposition(t, path, true, map[string]string{"a": "", "b": ""})
	s, err := store.Open(t.Context(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := "a"
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "item.update", ObjectType: "item", ObjectID: &id, At: statuslineQueueNow, Payload: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A complete recent plan is visible only as historical after a material change.
	p := statuslineBoth(t, path)
	last := p.QueueLastPlanned
	if last == nil || last.Covered != 2 || last.Runnable != 2 || last.Held != 0 || last.AgeMS != 60000 ||
		p.QueueInputSeq != nil || p.RunnableQueued != 0 || p.HeldQueued != 0 ||
		!strings.Contains(p.Text, "2 queued (cached 1m ago: 2 ready)") {
		t.Fatalf("recent historical queue was not labeled separately: %+v", p)
	}
	execStatuslineStore(t, path, `UPDATE queue_disposition SET payload=json_remove(payload,'$.items.b')`)
	p = statuslineBoth(t, path)
	last = p.QueueLastPlanned
	if last == nil || last.Covered != 1 || last.Runnable != 1 || last.Held != 0 || last.AgeMS != 60000 ||
		p.Queued != 2 || p.QueueInputSeq != nil || p.RunnableQueued != 0 || p.HeldQueued != 0 ||
		!strings.Contains(p.Text, "2 queued (cached 1m ago, 1 classified: 1 ready)") {
		t.Fatalf("partial historical coverage was not labeled: %+v", p)
	}
	execStatuslineStore(t, path, `UPDATE queue_disposition SET payload=json_remove(payload,'$.items.a')`)
	check() // A recent historical snapshot must cover at least one candidate.
	execStatuslineStore(t, path, `UPDATE queue_disposition SET payload=json_set(payload,'$.complete',json('false'),'$.items.a',json('{"runnable":true}'))`)
	check() // An incomplete historical snapshot is unavailable even with matches.
	execStatuslineStore(t, path, `UPDATE queue_disposition SET payload=json_set(payload,'$.complete',json('true'),'$.read_at_ms',1)`)
	check() // Even a complete snapshot is unavailable once it is old.
}
