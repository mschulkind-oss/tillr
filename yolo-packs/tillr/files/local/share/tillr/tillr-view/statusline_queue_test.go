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

func ownerCriterionSQL(id, state string) string {
	return fmt.Sprintf(`INSERT INTO item_criteria (item_id, criterion_id, text, state, claim_class) VALUES ('%s','c1','owner decides','%s','owner-only')`, id, state)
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
	if p.RunnableQueued+p.HeldQueued != p.Queued || sum != p.HeldQueued {
		t.Fatalf("queue partition does not add up: queued=%d runnable=%d held=%d holds=%+v", p.Queued, p.RunnableQueued, p.HeldQueued, p.QueueHolds)
	}
	return p
}

// queueSegment is the text segment that reports queue inventory.
func queueSegment(text string) string {
	for _, seg := range strings.Split(text, " · ") {
		if strings.Contains(seg, " queued") {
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
		for _, table := range []string{"items", "item_criteria", "dispatches", "runs", "drain_runtime_config"} {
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

// TILLR-489 c2: two items above the generation token ceiling rendered as a bare "2 queued", so a
// fully held queue with 0 workers looked like runnable supply the drain was failing to dispatch.
func TestStatuslineTILLR489TokenHeldQueueIsNotRunnableSupply(t *testing.T) {
	for _, active := range []bool{true, false} {
		t.Run(fmt.Sprintf("loop active %v", active), func(t *testing.T) {
			storePath := newEmptyStatuslineStore(t)
			execStatuslineStore(t, storePath,
				queuedItemSQL("hotpath-build", "a"), holdSQL("hotpath-build", tokenBreakerReason),
				queuedItemSQL("hotpath-companion", "b"), holdSQL("hotpath-companion", tokenBreakerReason))
			prefix := "tillr stopped"
			if active {
				execStatuslineStore(t, storePath, fmt.Sprintf(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-1', %d, %d, %d)`,
					statuslineQueueNow.Add(-time.Hour).UnixMilli(), statuslineQueueNow.UnixMilli(), statuslineQueueNow.Add(time.Minute).UnixMilli()))
				prefix = "tillr 0/"
			}
			before := dumpStatuslineTables(t, storePath)

			p := statuslineBoth(t, storePath)
			if p.Queued != 2 || p.RunnableQueued != 0 || p.HeldQueued != 2 || p.AdmittedQueued != nil {
				t.Errorf("queue counts = %+v", p)
			}
			want := []statuslineQueueHold{{Reason: "retry-circuit-breaker", Kind: "token-budget", Label: "token-budget", Class: "needs you", Count: 2}}
			if !reflect.DeepEqual(p.QueueHolds, want) {
				t.Errorf("queue_holds = %+v, want %+v", p.QueueHolds, want)
			}
			if got := queueSegment(p.Text); got != "2 queued (0 runnable, 2 held: 2 token-budget)" {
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
		name           string
		sql            []string
		runnable, held int
		labels         []string
		segment        string
	}{
		{
			name:    "unanswered owner criterion before any planner decision",
			sql:     []string{queuedItemSQL("a", "a"), ownerCriterionSQL("a", "")},
			held:    1,
			labels:  []string{"owner-only-owed"},
			segment: "1 queued (0 runnable, 1 held: 1 owner-only-owed)",
		},
		{
			name:     "answered owner criterion lifts a stale hold",
			sql:      []string{queuedItemSQL("a", "a"), ownerCriterionSQL("a", "done"), holdSQL("a", "owner-only-owed")},
			runnable: 1,
			segment:  "1 queued",
		},
		{
			name: "mixed held and runnable",
			sql: []string{queuedItemSQL("a", "a"), queuedItemSQL("b", "b"), holdSQL("b", tokenBreakerReason),
				queuedItemSQL("c", "c"), holdSQL("c", tokenBreakerReason)},
			runnable: 1, held: 2,
			labels:  []string{"token-budget"},
			segment: "3 queued (1 runnable, 2 held: 2 token-budget)",
		},
		{
			name:     "healthy cutoff stays compact",
			sql:      []string{statuslineCutoffM, queuedItemSQL("a", "a"), queuedItemSQL("b", "b"), queuedItemSQL("z", "z")},
			runnable: 2, held: 1,
			labels:  []string{"milestone-cutoff"},
			segment: "2/3 queued",
		},
		{
			name: "cutoff with a held admitted item",
			sql: []string{statuslineCutoffM, queuedItemSQL("a", "a"), queuedItemSQL("b", "b"), holdSQL("b", tokenBreakerReason),
				queuedItemSQL("z", "z")},
			runnable: 1, held: 2,
			labels:  []string{"milestone-cutoff", "token-budget"},
			segment: "2/3 queued (1 runnable, 2 held: 1 milestone-cutoff, 1 token-budget)",
		},
		{
			name:     "capacity waits are runnable supply",
			sql:      []string{queuedItemSQL("a", "a"), holdSQL("a", "agent-limit"), queuedItemSQL("b", "b"), holdSQL("b", "no-lane")},
			runnable: 2,
			segment:  "2 queued",
		},
		{
			name: "parked and not-due holds",
			sql: []string{queuedItemSQL("a", "a"), holdSQL("a", "intake-source-paused: generated"),
				queuedItemSQL("b", "b"), holdSQL("b", "not-due")},
			held:    2,
			labels:  []string{"intake-source-paused", "not-due"},
			segment: "2 queued (0 runnable, 2 held: 1 intake-source-paused, 1 not-due)",
		},
		{
			name: "reasons past the third are summed",
			sql: []string{queuedItemSQL("a", "a"), holdSQL("a", tokenBreakerReason), queuedItemSQL("b", "b"), holdSQL("b", tokenBreakerReason),
				queuedItemSQL("c", "c"), holdSQL("c", "intake-source-paused: generated"), queuedItemSQL("d", "d"), holdSQL("d", "not-due"),
				queuedItemSQL("e", "e"), holdSQL("e", "question-open"), queuedItemSQL("f", "f"), holdSQL("f", "trunk-broken")},
			held:    6,
			labels:  []string{"token-budget", "intake-source-paused", "not-due", "question-open", "trunk-broken"},
			segment: "6 queued (0 runnable, 6 held: 2 token-budget, 1 intake-source-paused, 1 not-due, +2 other)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storePath := newEmptyStatuslineStore(t)
			// A live loop session, so a wrongly raised starvation alert would show.
			execStatuslineStore(t, storePath, append(tc.sql, fmt.Sprintf(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at) VALUES ('sess-1', %d, %d, %d)`,
				statuslineQueueNow.Add(-time.Hour).UnixMilli(), statuslineQueueNow.UnixMilli(), statuslineQueueNow.Add(time.Minute).UnixMilli()))...)
			p := statuslineBoth(t, storePath)
			if p.RunnableQueued != tc.runnable || p.HeldQueued != tc.held {
				t.Errorf("runnable=%d held=%d, want %d and %d", p.RunnableQueued, p.HeldQueued, tc.runnable, tc.held)
			}
			var labels []string
			for _, h := range p.QueueHolds {
				labels = append(labels, h.Label)
			}
			if !reflect.DeepEqual(labels, tc.labels) {
				t.Errorf("hold labels = %v, want %v", labels, tc.labels)
			}
			if got := queueSegment(p.Text); got != tc.segment {
				t.Errorf("queue segment = %q, want %q", got, tc.segment)
			}
			if p.Starvation != nil {
				t.Errorf("starvation = %+v, want none", p.Starvation)
			}
		})
	}
}
