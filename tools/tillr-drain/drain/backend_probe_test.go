package drain_test

import (
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProbeBackendFaceRecordsSuccessAndFailure(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("item_042", "in-queue"), runRecord("broken", "item_042", "lane-9", "first", run.StateExited, exitCode(2), ""))
	tickPath := tick(t, "2026-11-18T00:00:00Z", []string{"lane-1"}, 1, policyDoc(t, map[string]any{"default_backend": "first", "preference": []string{"first"}, "backends": map[string]any{"first": map[string]any{"adapter": "/bin/true", "model": "route"}}}))
	if got := plan(t, path, tickPath)[0].Payload; got.Reason != drain.ReasonBackendClosed {
		t.Fatalf("before probe: %+v", got)
	}
	if code, out := invoke(t, "probe-backend", "--store", path, "--backend", "first", "--", "/bin/false"); code == 0 {
		t.Fatalf("failed probe passed: %s", out)
	}
	if got := plan(t, path, tickPath)[0].Payload; got.Action != drain.ActionHold {
		t.Fatalf("failed probe reopened: %+v", got)
	}
	if code, out := invoke(t, "probe-backend", "--store", path, "--backend", "first", "--", "/bin/true"); code != 0 {
		t.Fatalf("successful probe refused: %d %s", code, out)
	}
	if got := plan(t, path, tickPath)[0].Payload; got.Action != drain.ActionDispatch {
		t.Fatalf("successful probe did not reopen: %+v", got)
	}
	if code, out := invoke(t, "probe-backend", "--help"); code != 0 {
		t.Fatalf("probe help: %d %s", code, out)
	}
}

func TestProbeBackendRecordsProvenanceAndEvidence(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("item_042", "in-queue"), runRecord("broken", "item_042", "lane-9", "first", run.StateExited, exitCode(2), ""))
	root := t.TempDir()
	script := filepath.Join(root, "probe.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'Authorization: Bearer supersecret12345' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := drain.ProbeBackend(ctx, path, root, "first", []string{script}); err == nil {
		t.Fatal("failed probe passed")
	}
	if err := drain.ProbeBackend(ctx, path, root, "first", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var payloads []map[string]any
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind='drain.backend-probe' ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(raw), &m)
			payloads = append(payloads, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 2 {
		t.Fatalf("payloads %v", payloads)
	}
	f, ok := payloads[0], payloads[1]
	if f["success"] != false || ok["success"] != true || f["actor"] != "operator" || f["trigger"] != "manual" || f["exit_code"] != float64(3) {
		t.Fatalf("provenance: %v %v", f, ok)
	}
	if f["closing_run_id"] != "broken" || f["closing_outcome_seq"] == nil {
		t.Fatalf("closing outcome missing: %v", f)
	}
	if strings.Contains(f["summary"].(string), "supersecret") || f["evidence_path"] == nil {
		t.Fatalf("summary/evidence: %v", f)
	}
	if _, has := ok["evidence_path"]; has {
		t.Fatalf("passing probe wrote evidence: %v", ok)
	}
	fi, err := os.Stat(f["evidence_path"].(string))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("evidence %v %v", fi, err)
	}
}
