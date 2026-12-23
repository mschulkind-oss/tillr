package item

import (
	"regexp"
	"strings"
	"testing"
)

func TestOutboundKeyIsHashedAndNoInternalID(t *testing.T) {
	// Pinned against an independent sha256 over NUL-delimited (action, parts...).
	got := outboundKey("resolved", "eoc-bridge", "EXT-42", "link-item-read-api", "1234567890abcdef1234567890abcdef12345678")
	if want := "tillr:resolved:12a5ce78d71c2339ee8de2b2ff67694a"; got != want {
		t.Fatalf("outboundKey = %q, want %q", got, want)
	}
	if internalIDPattern.MatchString(got) {
		t.Fatalf("key %q carries an internal id", got)
	}
}

func TestRedactInternalIDsStripsItemIDs(t *testing.T) {
	in := "Closed in tillr without landing: superseded by item-read-api and fixer-main-0e2800fd8912"
	out := redactInternalIDs(in)
	if strings.Contains(out, "item-") || strings.Contains(out, "fixer-main-") {
		t.Fatalf("internal id survived redaction: %q", out)
	}
	if !regexp.MustCompile(`<internal-id>`).MatchString(out) {
		t.Fatalf("redaction marker missing: %q", out)
	}
}
