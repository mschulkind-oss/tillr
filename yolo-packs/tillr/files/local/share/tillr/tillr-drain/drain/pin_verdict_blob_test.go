package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// blobPin points the item pin at a blob, which exists but does not resolve to a commit.
func blobPin(t *testing.T, root, ref string) {
	t.Helper()
	blob := strings.TrimSpace(runGit(t, root, "hash-object", "-w", "--stdin", "--no-filters"))
	runGit(t, root, "update-ref", ref, blob)
}

// TestNoVerdictBlobPinRefused: an in-scope spec with no verdict reads its pin before any
// change, so an unreadable pin is returned as an error (D-ISD4 test group 4).
func TestNoVerdictBlobPinRefused(t *testing.T) {
	ctx := context.Background()
	s, root := pinVerdictRepo(t)
	id := "item-blob-refused"
	blobPin(t, root, itemPinRef(id))
	_, err := s.effectivePinVerdict(ctx, StageSpec{ItemID: id})
	if err == nil {
		t.Fatal("an in-scope spec with no verdict and a blob pin must be refused")
	}
	if !strings.Contains(err.Error(), "does not resolve to a commit") && !strings.Contains(err.Error(), "item pin") {
		t.Fatalf("error should name the unreadable pin, got: %v", err)
	}
}

// TestExemptColdLaneBlobPinUnchanged: an exempt spec runs no staleness probe, so a blob pin
// is not refused there; the existing itemPinRef resolution fails only where it always did.
func TestExemptColdLaneBlobPinUnchanged(t *testing.T) {
	ctx := context.Background()
	s, root := pinVerdictRepo(t)
	id := "item-blob-exempt"
	blobPin(t, root, itemPinRef(id))
	spec := StageSpec{ItemID: id, LeftUndone: []item.LeftUndoneEntry{{}}}
	v, err := s.effectivePinVerdict(ctx, spec)
	if err != nil || v.Kind != PinVerdictExempt {
		t.Fatalf("exempt spec with blob pin: kind=%v err=%v, want exempt with no error", v.Kind, err)
	}
	if _, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, PinVerdict: v}); err == nil {
		t.Fatal("exempt cold-lane restore of a blob pin must keep the existing missing-pin error")
	}
}
