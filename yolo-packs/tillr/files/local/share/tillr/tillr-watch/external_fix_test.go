package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchCLISettleExternalFix(t *testing.T) {
	ctx := context.Background()
	s, rulesDir := fixture(t, true)
	invoke := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append([]string{args[0], "--store", s.Path()}, args[1:]...)
		code := run(ctx, full, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("init eval: code=%d err=%q", c, e)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 2; i++ {
			if _, err := tx.Append(event.Event{Kind: "drain.refusal", At: time.Now().Add(time.Duration(i) * time.Millisecond), Payload: []byte(`{"item_id":"item-subj"}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c, _, e := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s"); c != 0 || e != "" {
		t.Fatalf("wait: code=%d err=%q", c, e)
	}
	var alertID string
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE state='open'`, &alertID)

	// Uninvestigated: refused.
	if c, _, _ := invoke("settle", alertID, "--by", "op", "--outcome", "external-fix", "--repo", "tillr", "--commit", "abc123", "--reason", "fixed upstream"); c != 2 {
		t.Fatalf("uninvestigated external-fix: code=%d, want 2", c)
	}
	if c, _, e := invoke("investigate", alertID, "--by", "op", "--cause", "bug", "--evidence", "seq 1"); c != 0 {
		t.Fatalf("investigate: %d %s", c, e)
	}
	// Malformed shapes are refused, none writes.
	for _, bad := range [][]string{
		{"--outcome", "external-fix", "--reason", "r"},
		{"--outcome", "external-fix", "--repo", "tillr", "--reason", "r"},
		{"--outcome", "external-fix", "--commit", "abc", "--reason", "r"},
		{"--outcome", "external-fix", "--ref", "x", "--repo", "tillr", "--commit", "abc", "--reason", "r"},
		{"--outcome", "external-fix", "--ref", "x"},
		{"--outcome", "external-fix", "--ref", "x", "--reason", "unknown"},
		{"--outcome", "external-fix", "--ref", "x", "--reason", "r", "--item", "item-1"},
		{"--outcome", "fix-fault", "--item", "item-1", "--reason", "r"},
	} {
		c, _, e := invoke(append([]string{"settle", alertID, "--by", "op"}, bad...)...)
		if c == 0 || e == "" {
			t.Fatalf("expected refusal for %v, got code=%d", bad, c)
		}
	}
	if c, _, e := invoke("seen", "--through", "3"); c != 0 {
		t.Fatalf("seen: %d %s", c, e)
	}
	_, before, _ := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s", "--unsettled-remind-after", "1ms")
	if !strings.Contains(before, "UNSETTLED [alert "+alertID) {
		t.Fatalf("control: investigated alert does not remind:\n%s", before)
	}
	code, out, errOut := invoke("settle", alertID, "--by", "op", "--outcome", "external-fix", "--repo", "tillr", "--commit", "abc123", "--reason", "fixed upstream")
	if code != 0 || errOut != "" || out != fmt.Sprintf("alert %s settled (external-fix -> tillr@abc123)\n", alertID) {
		t.Fatalf("settle: code=%d out=%q err=%q", code, out, errOut)
	}
	// Idempotent repeat; mismatch refused.
	if c, _, e := invoke("settle", alertID, "--by", "op", "--outcome", "external-fix", "--repo", "tillr", "--commit", "abc123", "--reason", "fixed upstream"); c != 0 {
		t.Fatalf("repeat: %d %s", c, e)
	}
	if c, _, _ := invoke("settle", alertID, "--by", "op", "--outcome", "external-fix", "--ref", "other", "--reason", "fixed upstream"); c == 0 {
		t.Fatal("mismatched repeat accepted")
	}
	// No local link, and the alert no longer reminds.
	var n int
	faceRead(t, s, `SELECT COUNT(*) FROM alert_item_links WHERE alert_id='`+alertID+`'`, &n)
	if n != 0 {
		t.Fatalf("alert_item_links rows = %d, want 0", n)
	}
	_, waitOut, _ := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s", "--unsettled-remind-after", "1ms")
	if strings.Contains(waitOut, "UNSETTLED [alert "+alertID) {
		t.Fatalf("settled alert still reminds:\n%s", waitOut)
	}
	// Status shows the external reference, who and why.
	_, st, _ := invoke("status", "--rules", rulesDir, "--no-shipped-rules")
	for _, want := range []string{"settlement=settled", "outcome=external-fix", `settled_by="op"`, `external="tillr@abc123"`, `reason="fixed upstream"`} {
		if !strings.Contains(st, want) {
			t.Fatalf("status missing %q:\n%s", want, st)
		}
	}
	_, js, _ := invoke("status", "--rules", rulesDir, "--no-shipped-rules", "--json")
	for _, want := range []string{`"settled_repo":"tillr"`, `"settled_commit":"abc123"`, `"settled_reason":"fixed upstream"`} {
		if !strings.Contains(js, want) {
			t.Fatalf("status json missing %q:\n%s", want, js)
		}
	}
}

func TestWatchCLISettleNoChange(t *testing.T) {
	ctx := context.Background()
	s, rulesDir := fixture(t, true)
	invoke := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append([]string{args[0], "--store", s.Path()}, args[1:]...)
		code := run(ctx, full, &out, &errOut)
		return code, out.String(), errOut.String()
	}

	// --help documents --outcome no-change.
	var helpOut, helpErr bytes.Buffer
	if c := run(ctx, []string{"--help"}, &helpOut, &helpErr); c != 0 || !strings.Contains(helpOut.String(), "--outcome no-change --cause TEXT --evidence TEXT") {
		t.Fatalf("--help missing no-change usage: code=%d out=%q err=%q", c, helpOut.String(), helpErr.String())
	}

	if c, _, e := invoke("eval", "--once", "--rules", rulesDir, "--no-shipped-rules"); c != 0 || e != "" {
		t.Fatalf("init eval: code=%d err=%q", c, e)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 2; i++ {
			if _, err := tx.Append(event.Event{Kind: "drain.refusal", At: time.Now().Add(time.Duration(i) * time.Millisecond), Payload: []byte(`{"item_id":"item-subj"}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if c, _, e := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s"); c != 0 || e != "" {
		t.Fatalf("wait: code=%d err=%q", c, e)
	}
	var alertID string
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE state='open'`, &alertID)

	// Malformed shapes are refused.
	for _, bad := range [][]string{
		{"--outcome", "no-change"},
		{"--outcome", "no-change", "--cause", "transient load"},
		{"--outcome", "no-change", "--evidence", "host log"},
		{"--outcome", "no-change", "--cause", "unknown", "--evidence", "host log"},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--item", "item-1"},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--link-kind", "filed"},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--reason", "benign"},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--ref", "pr#1"},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--item", ""},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--link-kind", ""},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--repo", ""},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--commit", ""},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--reason", ""},
		{"--outcome", "no-change", "--cause", "transient load", "--evidence", "host log", "--ref", ""},
	} {
		c, _, e := invoke(append([]string{"settle", alertID, "--by", "op"}, bad...)...)
		if c == 0 || e == "" {
			t.Fatalf("expected refusal for %v, got code=%d", bad, c)
		}
	}

	// Valid no-change settlement succeeds without --item and formats cleanly without dangling arrow.
	code, out, errOut := invoke("settle", alertID, "--by", "op", "--outcome", "no-change", "--cause", "transient host load", "--evidence", "vmstat showed 95% host iowait")
	if code != 0 || errOut != "" || out != fmt.Sprintf("alert %s settled (no-change)\n", alertID) {
		t.Fatalf("settle no-change: code=%d out=%q err=%q", code, out, errOut)
	}

	// Idempotent repeat succeeds; mismatched cause/evidence fails.
	if c, _, e := invoke("settle", alertID, "--by", "op", "--outcome", "no-change", "--cause", "transient host load", "--evidence", "vmstat showed 95% host iowait"); c != 0 {
		t.Fatalf("repeat no-change: %d %s", c, e)
	}
	if c, _, _ := invoke("settle", alertID, "--by", "op", "--outcome", "no-change", "--cause", "different cause", "--evidence", "vmstat showed 95% host iowait"); c == 0 {
		t.Fatal("mismatched repeat no-change accepted")
	}

	// No alert_item_links rows and no longer reminds.
	var n int
	faceRead(t, s, `SELECT COUNT(*) FROM alert_item_links WHERE alert_id='`+alertID+`'`, &n)
	if n != 0 {
		t.Fatalf("alert_item_links rows = %d, want 0", n)
	}
	if c, _, e := invoke("seen", "--through", "3"); c != 0 {
		t.Fatalf("seen: %d %s", c, e)
	}
	_, waitOut, _ := invoke("wait", "--rules", rulesDir, "--no-shipped-rules", "--timeout", "2s", "--unsettled-remind-after", "1ms")
	if strings.Contains(waitOut, "UNSETTLED [alert "+alertID) {
		t.Fatalf("settled no-change alert still reminds:\n%s", waitOut)
	}

	// Status shows outcome=no-change settled_by="op" cleanly.
	_, st, _ := invoke("status", "--rules", rulesDir, "--no-shipped-rules")
	for _, want := range []string{"settlement=settled", "outcome=no-change", `settled_by="op"`} {
		if !strings.Contains(st, want) {
			t.Fatalf("status missing %q:\n%s", want, st)
		}
	}
	if strings.Contains(st, "external=") {
		t.Fatalf("status unexpectedly contains external= for no-change:\n%s", st)
	}
	_, js, _ := invoke("status", "--rules", rulesDir, "--no-shipped-rules", "--json")
	for _, want := range []string{`"outcome":"no-change"`, `"settled_by":"op"`} {
		if !strings.Contains(js, want) {
			t.Fatalf("status json missing %q:\n%s", want, js)
		}
	}
}
