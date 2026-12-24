package waveshaper

import (
	"testing"

	"github.com/mschulkind-oss/tillr/event"
)

func TestWaveShaperKind(t *testing.T) {
	if EventKind != "drain.wave-shaped" {
		t.Fatalf("EventKind = %q, want drain.wave-shaped", EventKind)
	}
	k, err := event.Lookup(EventKind)
	if err != nil {
		t.Fatalf("the package did not register its kind: %v", err)
	}
	if k.Owner != "drain" {
		t.Fatalf("kind %s is owned by %q, want drain", EventKind, k.Owner)
	}
}
