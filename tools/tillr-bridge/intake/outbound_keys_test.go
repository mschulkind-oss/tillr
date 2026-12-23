package intake

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// wantOutboundKey recomputes tillr:<action>:<digest32> independently of outboundKey.
func wantOutboundKey(action string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(action))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return "tillr:" + action + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

func TestOutboundKeyMatchesDigestShape(t *testing.T) {
	got := outboundKey("triage", "gh", "42", "lnk-gh-42")
	if got != wantOutboundKey("triage", "gh", "42", "lnk-gh-42") {
		t.Fatalf("outboundKey = %q", got)
	}
	if strings.Contains(got, "item-") || strings.Contains(got, "fixer-main-") {
		t.Fatalf("key %q leaks an internal id", got)
	}
}

func TestRejectInternalIDsFailsClosed(t *testing.T) {
	for _, bad := range []string{"see item-read-api", "fixer-main-0e2800fd8912 failed", "rewrite-item-x now", "ITEM-Upper"} {
		if err := RejectInternalIDs(bad); err == nil || !strings.Contains(err.Error(), "internal-id-forbidden") {
			t.Fatalf("RejectInternalIDs(%q) = %v, want internal-id-forbidden", bad, err)
		}
	}
	if err := RejectInternalIDs("Triaged into tillr (bug)."); err != nil {
		t.Fatalf("clean text rejected: %v", err)
	}
}

func TestProjectTransitionRejectsInternalIDComment(t *testing.T) {
	_, err := ProjectTransition(LifecycleFact{Route: TriageRouteNeedsInfo, Question: "blocked by item-read-api", ItemState: "blocked"})
	if err == nil || !strings.Contains(err.Error(), "internal-id-forbidden") {
		t.Fatalf("ProjectTransition = %v, want internal-id-forbidden", err)
	}
}
