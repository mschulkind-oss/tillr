package run_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkerProgressAndChildRecords(t *testing.T) {
	dir := scratch(t)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	script := `set -eu
: "${TILLR_PROGRESS_FILE:?}" "${TILLR_CHILD_SESSIONS_ROOT:?}" "${TILLR_CHILD_SESSIONS_MARKER:?}"
printf 'c1\nc2\n' > "$TILLR_PROGRESS_FILE"
mkdir -p "$TILLR_CHILD_SESSIONS_ROOT/async-subagent-runs/a"
printf '{"steps":[{"agent":"reviewer","sessionFile":"/recorded/child.jsonl","startedAt":1000,"endedAt":2000,"turnCount":6}]}' > "$TILLR_CHILD_SESSIONS_ROOT/async-subagent-runs/a/status.json"
printf 'pi-subagents-v1\n' > "$TILLR_CHILD_SESSIONS_MARKER"
sleep 0.3
`
	req := run.Request{RunID: "worker-records", ItemID: "item-a", Backend: "command", WorkingDir: run.WorktreeDir, Command: []string{"sh", "-c", script}}
	if _, err := run.Exec(context.Background(), st, req, run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.progress' AND json_extract(payload,'$.item_id')='item-a' AND json_extract(payload,'$.criterion_id') IN ('c1','c2')`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Errorf("progress events = %d, want 2", count)
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.child-session' AND json_extract(payload,'$.role')='reviewer' AND json_extract(payload,'$.started_at_ms')=1000 AND json_extract(payload,'$.ended_at_ms')=2000 AND json_extract(payload,'$.turn_count')=6 AND json_extract(payload,'$.transcript')='/recorded/child.jsonl'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("child records = %d, want 1", count)
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='run.children-recorded'`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("capability records = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Ensure the producer's path is run-local rather than a reusable lane file.
	if _, err := os.Stat(filepath.Join(dir, "lanes", "lane_worker-records", "scratch", "worker-records", "progress")); err != nil {
		t.Fatal(err)
	}
}

func TestOfferCheckIngestionAndResumeOffset(t *testing.T) {
	dir := scratch(t)
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lanes := filepath.Join(dir, "lanes")

	// Run 1: write two offer-checks.jsonl lines while the worker runs.
	script1 := `set -eu
: "${YOLO_DURABLE_DIR:?}"
cat <<'EOF' > "$YOLO_DURABLE_DIR/offer-checks.jsonl"
{"seq":1,"at":"2026-12-05T00:00:01Z","call_id":"call-1","base_sha":"b0","head_sha":"c1","tree_sha":"t1","result":"fail","wall_ms":120,"failed_checks":["lint"]}
{"seq":2,"at":"2026-12-05T00:00:02Z","call_id":"call-2","base_sha":"b0","head_sha":"c2","tree_sha":"t2","result":"unknown","wall_ms":80,"failed_checks":[]}
EOF
sleep 0.2
`
	req1 := run.Request{RunID: "offer-ingest-run", ItemID: "item-och", Backend: "command", WorkingDir: run.WorktreeDir, Command: []string{"sh", "-c", script1}}
	if _, err := run.Exec(context.Background(), st, req1, run.ExecOptions{LaneRoot: lanes, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// Resume (crash recovery): append seq 3 and ensure seq 1 and 2 are not duplicated.
	if err := os.WriteFile(filepath.Join(lanes, "lane_offer-ingest-run", "session-id"), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script2 := `set -eu
: "${YOLO_DURABLE_DIR:?}"
cat <<'EOF' >> "$YOLO_DURABLE_DIR/offer-checks.jsonl"
{"seq":3,"at":"2026-12-05T00:00:03Z","call_id":"call-3","base_sha":"b0","head_sha":"c3","tree_sha":"t3","result":"fail","wall_ms":95,"failed_checks":["format"]}
EOF
sleep 0.2
`
	req2 := run.Request{RunID: "offer-ingest-run", ItemID: "item-och", Backend: "command", WorkingDir: run.WorktreeDir, Command: []string{"sh", "-c", script2}, Resume: true}
	if _, err := run.Exec(context.Background(), st, req2, run.ExecOptions{LaneRoot: lanes, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE object_type='run' AND object_id='offer-ingest-run' AND kind='run.offer-check'`).Scan(&count); err != nil {
			return err
		}
		if count != 3 {
			t.Errorf("run.offer-check count = %d, want 3 (no duplicate ingestion on resume)", count)
		}
		var failCount int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE object_type='run' AND object_id='offer-ingest-run' AND kind='run.offer-check' AND json_extract(payload,'$.result')='fail' AND json_extract(payload,'$.item_id')='item-och'`).Scan(&failCount); err != nil {
			return err
		}
		if failCount != 2 {
			t.Errorf("run.offer-check fail count = %d, want 2", failCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
