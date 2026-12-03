package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestWatchCLISilenceItemLandStaysQuietAndReopensAfterLanding(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	rulesDir := filepath.Join(tmp, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "pkg-red.toml"), []byte(`
[[rule]]
id = "pkg-red"
scope = "core"
severity = "warning"
enabled = true

[rule.reads]
events = ["drain.lane-refused"]

[rule.when]
pattern = "count_in_window"
group_by = "detail.package"
threshold = 2
window = "1h"

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[rule.guidance]
summary = "package {{var.package}} failed"
check = ["inspect logs"]
do = ["fix it"]
`), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now().UTC()
	invoke := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append(append([]string{}, args...), "--store", storePath)
		code := run(ctx, full, &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// Establish rule baseline first.
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("init eval: code=%d err=%q", c, e)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-fix', 'fix refusal', 'in-queue', ?, 1)`, now.UnixMilli()); err != nil {
			return err
		}
		for i := 0; i < 2; i++ {
			if _, err := tx.Append(event.Event{Kind: "drain.lane-refused", At: now.Add(time.Duration(i) * time.Millisecond), Payload: []byte(`{"detail":{"package":"tools/flaky"}}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Deliver and confirm initial alert notice.
	code, waitOut, waitErr := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s")
	if code != 0 || waitErr != "" {
		t.Fatalf("initial wait: code=%d err=%q", code, waitErr)
	}
	var alertID string
	var shownSeq int64
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE state='open'`, &alertID)
	faceRead(t, s, `SELECT MAX(seq) FROM events WHERE kind='watch.alert.opened'`, &shownSeq)
	if !strings.Contains(waitOut, alertID) {
		t.Fatalf("wait output missing alert %s:\n%s", alertID, waitOut)
	}
	if c, _, e := invoke("seen", "--through", strconv.FormatInt(shownSeq, 10)); c != 0 || e != "" {
		t.Fatalf("seen: code=%d err=%q", c, e)
	}

	// Silence the alert against item-fix.
	if c, _, e := invoke("silence", alertID, "--rules", rulesDir, "--no-shipped-rules",
		"--by", "foreground", "--item", "item-fix", "--reason", "fixing", "--until", "2h",
		"--cause", "known refusal", "--evidence", "events 1-2"); c != 0 || e != "" {
		t.Fatalf("silence: code=%d err=%q", c, e)
	}

	// Land item-fix with NO new matching event (c6).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'item.landed', 'item', 'item-fix', '{"state":"landed"}')`, time.Now().UTC().UnixMilli())
		if err != nil {
			return err
		}
		seq, err := res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET state='landed', event_seq=? WHERE item_id='item-fix'`, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("eval after land: code=%d err=%q", c, e)
	}

	// Wait delivers NO notice (exits 1 on quiet timeout) and status --unsettled lists nothing.
	code, quietOut, quietErr := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "80ms", "--no-notify")
	if code != 1 || !strings.Contains(quietOut, "timed out with no pending notices") || strings.Contains(quietOut, alertID) || quietErr != "" {
		t.Fatalf("wait after landing with no new event: code=%d (want 1) out=%q err=%q", code, quietOut, quietErr)
	}
	code, stJSON, stErr := invoke("status", "--rules", rulesDir, "--no-shipped-rules", "--unsettled", "--json")
	if code != 0 || stErr != "" {
		t.Fatalf("status --unsettled: code=%d err=%q", code, stErr)
	}
	var st watch.Status
	if err := json.Unmarshal([]byte(stJSON), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 0 || st.Summary.Unsettled != 0 || st.Summary.Settled != 1 {
		t.Fatalf("status --unsettled after landing = alerts=%+v summary=%+v, want 0 unsettled and 1 settled", st.Alerts, st.Summary)
	}

	// Record a matching event AFTER landing -> alert reopens and wakes its receiver (c7).
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.lane-refused", At: time.Now().UTC(), Payload: []byte(`{"detail":{"package":"tools/flaky"}}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, reopenOut, reopenErr := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s", "--no-notify")
	if code != 0 || reopenErr != "" || !strings.Contains(reopenOut, alertID) {
		t.Fatalf("wait after post-landing event: code=%d (want 0) out=%q err=%q", code, reopenOut, reopenErr)
	}
	code, stJSON, stErr = invoke("status", "--rules", rulesDir, "--no-shipped-rules", "--unsettled", "--json")
	if code != 0 || stErr != "" {
		t.Fatalf("status --unsettled after reopen: code=%d err=%q", code, stErr)
	}
	if err := json.Unmarshal([]byte(stJSON), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || st.Alerts[0].ID != alertID || st.Summary.Unsettled != 1 {
		t.Fatalf("status --unsettled after reopen = alerts=%+v summary=%+v, want reopened alert %s", st.Alerts, st.Summary, alertID)
	}
}

func TestWatchCLIRuleChangeResolvesNonMatchingOpenAlert(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	rulesDir := filepath.Join(tmp, "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ruleFile := filepath.Join(rulesDir, "refusals.toml")
	initialRule := `
[[rule]]
id = "lane-refusals"
scope = "core"
severity = "warning"
enabled = true

[rule.reads]
events = ["drain.lane-refused"]

[rule.when]
pattern = "count_in_window"
match = 'event.reason in ["busy", "fatal"]'
group_by = "lane_id"
threshold = 2
window = "1h"

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[rule.guidance]
summary = "lane {{var.lane_id}} refused"
check = ["inspect"]
do = ["fix"]
`
	if err := os.WriteFile(ruleFile, []byte(initialRule), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	invoke := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append(append([]string{}, args...), "--store", storePath)
		code := run(ctx, full, &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// Establish rule baseline, then open two episodes ("lane-tune" and "lane-file").
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("init eval: code=%d err=%q", c, e)
	}
	now := time.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, payload := range []string{
			`{"lane_id":"lane-tune","reason":"busy"}`,
			`{"lane_id":"lane-tune","reason":"busy"}`,
			`{"lane_id":"lane-file","reason":"fatal"}`,
			`{"lane_id":"lane-file","reason":"fatal"}`,
		} {
			if _, err := tx.Append(event.Event{Kind: "drain.lane-refused", At: now, Payload: []byte(payload)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("open eval: code=%d err=%q", c, e)
	}

	// 1. Change rule via `rule tune` so "busy" events no longer match -> lane-tune resolves as rule-changed (c8).
	if c, _, e := invoke("rule", "tune", "lane-refusals", "--rules", rulesDir, "--no-shipped-rules",
		"--by", "operator", `--set=when.match='event.reason == "fatal"'`); c != 0 || e != "" {
		t.Fatalf("rule tune: code=%d err=%q", c, e)
	}
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("eval after tune: code=%d err=%q", c, e)
	}
	var tuneState, tuneReason, fileState string
	faceRead(t, s, `SELECT state, COALESCE(resolved_reason,'') FROM alert_episodes WHERE subject_key='lane-tune'`, &tuneState, &tuneReason)
	faceRead(t, s, `SELECT state FROM alert_episodes WHERE subject_key='lane-file'`, &fileState)
	if tuneState != "resolved" || tuneReason != "rule-changed" || fileState != "open" {
		t.Fatalf("after tune: lane-tune=(%q, %q) lane-file=%q, want (resolved, rule-changed) and open", tuneState, tuneReason, fileState)
	}

	// 2. Reset override and tighten rule file threshold to 5 -> lane-file also resolves as rule-changed.
	if c, _, e := invoke("rule", "reset", "lane-refusals", "--rules", rulesDir, "--no-shipped-rules", "--by", "operator"); c != 0 || e != "" {
		t.Fatalf("rule reset: code=%d err=%q", c, e)
	}
	if err := os.WriteFile(ruleFile, []byte(strings.Replace(initialRule, "threshold = 2", "threshold = 5", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("eval after file edit: code=%d err=%q", c, e)
	}
	var fileReason string
	faceRead(t, s, `SELECT state, COALESCE(resolved_reason,'') FROM alert_episodes WHERE subject_key='lane-file'`, &fileState, &fileReason)
	if fileState != "resolved" || fileReason != "rule-changed" {
		t.Fatalf("after file edit: lane-file=(%q, %q), want (resolved, rule-changed)", fileState, fileReason)
	}
}
