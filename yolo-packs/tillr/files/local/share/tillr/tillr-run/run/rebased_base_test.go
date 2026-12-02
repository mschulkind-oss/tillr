package run

import (
	"path/filepath"
	"testing"
)

func TestRebasedBaseReadWriteAndResolve(t *testing.T) {
	dir := t.TempDir()

	if _, ok, err := ReadRebasedBase(dir); err != nil || ok {
		t.Fatalf("expected absent rebased-base.json, got ok=%v err=%v", ok, err)
	}
	if got := ResolveEffectiveBase(dir, "staged-sha"); got != "staged-sha" {
		t.Fatalf("ResolveEffectiveBase fallback = %q, want staged-sha", got)
	}

	want := RebasedBase{
		StagedBaseSHA:    "aaa111",
		PreviousBaseSHA:  "aaa111",
		EffectiveBaseSHA: "bbb222",
		RebasedFromHead:  "ccc333",
		RebasedToHead:    "ddd444",
		TrunkGreenSeq:    3,
	}
	if err := WriteRebasedBaseAtomic(dir, want); err != nil {
		t.Fatalf("WriteRebasedBaseAtomic: %v", err)
	}

	got, ok, err := ReadRebasedBase(dir)
	if err != nil || !ok {
		t.Fatalf("ReadRebasedBase: ok=%v err=%v", ok, err)
	}
	if got != want {
		t.Fatalf("ReadRebasedBase = %+v, want %+v", got, want)
	}
	if resolved := ResolveEffectiveBase(dir, "staged-sha"); resolved != "bbb222" {
		t.Fatalf("ResolveEffectiveBase = %q, want bbb222", resolved)
	}

	// Ensure atomic temp file was cleaned up.
	matches, _ := filepath.Glob(filepath.Join(dir, ".*rebased-base.json*.tmp"))
	if len(matches) != 0 {
		t.Fatalf("unexpected temp files left behind: %v", matches)
	}
}
