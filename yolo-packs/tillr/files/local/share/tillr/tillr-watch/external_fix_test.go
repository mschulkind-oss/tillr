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
	time.Sleep(5 * time.Millisecond)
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
