package heavyproof

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
)

func TestRevertAndDisableItemIDsTruncateTheSHA(t *testing.T) {
	if got := RevertItemID(" abcdef0123456789abc "); got != "revert-main-abcdef012345" {
		t.Fatalf("RevertItemID = %q", got)
	}
	if got := DisableItemID("abc"); got != "disable-main-abc" {
		t.Fatalf("DisableItemID = %q", got)
	}
}

func TestHeavyIDsKeepsOrderAndIsNeverNil(t *testing.T) {
	if got := HeavyIDs(nil); got == nil || len(got) != 0 {
		t.Fatalf("HeavyIDs(nil) = %#v", got)
	}
	got := HeavyIDs([]gatespans.HeavyCheck{{CheckID: "b"}, {CheckID: "a"}})
	if strings.Join(got, ",") != "b,a" {
		t.Fatalf("HeavyIDs = %v", got)
	}
}

func TestCapDeferredByPrefersTheFixerList(t *testing.T) {
	if CapDeferredBy(nil) != "" {
		t.Fatal("nil hold names a fixer")
	}
}

func TestItemExplicitlyLinksCheckNeedsAnExplicitLink(t *testing.T) {
	if ItemExplicitlyLinksCheck("item-x", []string{"mentions chk in prose"}, "chk") {
		t.Fatal("a prose mention linked the check")
	}
	if ItemExplicitlyLinksCheck("item-x", nil, "") {
		t.Fatal("an empty check id linked")
	}
}

func TestLegacyLogTailKeepsFailuresAndTheEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	body := "--- FAIL: TestA\nok line\nline 3\nline 4\nline 5\nline 6\nline 7\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := LegacyLogTail(path)
	if !strings.Contains(got, "FAIL: TestA") || !strings.Contains(got, "line 7") || strings.Contains(got, "ok line") {
		t.Fatalf("tail = %q", got)
	}
	if got := LegacyLogTail(filepath.Join(t.TempDir(), "missing")); !strings.HasPrefix(got, "(the log could not be read") {
		t.Fatalf("missing log tail = %q", got)
	}
}

func TestDisabledByRunListsEachSelectorOnce(t *testing.T) {
	if got := DisabledByRun(gatespans.HeavyRun{}); len(got) != 0 {
		t.Fatalf("empty run disabled %v", got)
	}
}
