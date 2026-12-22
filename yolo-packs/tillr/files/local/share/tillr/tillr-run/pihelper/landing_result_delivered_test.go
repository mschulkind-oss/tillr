package pihelper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDeliveredTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLandingResultDeliveredOnActiveBranch(t *testing.T) {
	header := `{"type":"session","id":"sess-1"}`
	call := `{"type":"message","id":"m1","parentId":null,"message":{"role":"assistant","content":[{"type":"toolCall","id":"call-1","name":"obstacle"}]}}`
	result := `{"type":"message","id":"m2","parentId":"m1","message":{"role":"toolResult","toolCallId":"call-1","toolName":"obstacle"}}`
	after := `{"type":"message","id":"m3","parentId":"m2","message":{"role":"assistant","content":[{"type":"text","text":"fixing now"}]}}`

	t.Run("delivered result on the active branch counts", func(t *testing.T) {
		path := writeDeliveredTranscript(t, header, call, result, after)
		if !LandingResultDelivered(path, "call-1", "sess-1") {
			t.Fatal("delivered result on active branch not recognized")
		}
	})
	t.Run("delivery followed by compaction counts", func(t *testing.T) {
		compaction := `{"type":"compaction","id":"c1","parentId":"m3","firstKeptEntryId":"m3","summary":"earlier work"}`
		kept := `{"type":"message","id":"m5","parentId":"c1","message":{"role":"user","content":[{"type":"text","text":"continue"}]}}`
		path := writeDeliveredTranscript(t, header, call, result, after, compaction, kept)
		if !LandingResultDelivered(path, "call-1", "sess-1") {
			t.Fatal("delivery before a compaction on the active branch not recognized")
		}
	})
	t.Run("result on an abandoned branch does not count", func(t *testing.T) {
		abandoned := `{"type":"message","id":"m4","parentId":"m1","message":{"role":"assistant","content":[{"type":"text","text":"other branch"}]}}`
		// The leaf m4 hangs off m1, not off the result m2, so m2 is abandoned.
		path := writeDeliveredTranscript(t, header, call, result, abandoned)
		if LandingResultDelivered(path, "call-1", "sess-1") {
			t.Fatal("result on an abandoned branch counted as delivery")
		}
	})
	t.Run("another session's transcript does not count", func(t *testing.T) {
		path := writeDeliveredTranscript(t, `{"type":"session","id":"sess-2"}`, call, result, after)
		if LandingResultDelivered(path, "call-1", "sess-1") {
			t.Fatal("transcript of another session counted as delivery")
		}
	})
	t.Run("unanswered call does not count", func(t *testing.T) {
		path := writeDeliveredTranscript(t, header, call)
		if LandingResultDelivered(path, "call-1", "sess-1") {
			t.Fatal("unanswered call counted as delivery")
		}
	})
	t.Run("empty session id does not count", func(t *testing.T) {
		path := writeDeliveredTranscript(t, header, call, result, after)
		if LandingResultDelivered(path, "call-1", "") {
			t.Fatal("delivery without a selected session counted")
		}
	})
}
