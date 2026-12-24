package main_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
)

// TestPassLandsARegeneratedTreeOnlyWithItsOwnVerdict drives the two-step handoff a caller of
// `pass` composes: the first answer names the commit to gate, and only a verdict for that
// commit publishes it.
func TestPassLandsARegeneratedTreeOnlyWithItsOwnVerdict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	write(t, filepath.Join(f.dir, ".tillr.toml"), `[[land.regenerators]]
id = "copy"
command = ["cp", "source.txt", "derived.txt"]
derived_paths = ["derived.txt"]
timeout = "30s"
`)
	write(t, filepath.Join(f.dir, "source.txt"), "one\n")
	write(t, filepath.Join(f.dir, "derived.txt"), "one\n")
	git(t, f.dir, "add", ".")
	git(t, f.dir, "commit", "-m", "declare a regenerator")
	f.baseSHA = git(t, f.dir, "rev-parse", "HEAD")
	f = f.candidateFrom(t, "regenerates", "source.txt", "two\n")
	db := filepath.Join(scratch(t, "store"), "state.db")

	code, out, stderr := passBoth(t, f.passArgs(t, db, "item_042", "run-1"))
	var first struct {
		Payload land.Landing `json:"payload"`
	}
	if err := json.Unmarshal(out, &first); err != nil {
		t.Fatalf("%v: %s %s", err, out, stderr)
	}
	regen := first.Payload.Regeneration
	if code != 1 || first.Payload.Reason != land.ReasonRegeneratedTreeUngated || regen == nil {
		t.Fatalf("pass exited %d with %s", code, out)
	}
	if tip := f.trunk(t); tip != f.baseSHA {
		t.Fatalf("the refusal moved the trunk to %s", tip)
	}

	second := f.verdict("pass")
	second["verdict_id"], second["base_sha"], second["tree_sha"] = "verdict_002", regen.BaseSHA, regen.Tree
	code, out, stderr = passBoth(t, f.passArgs(t, db, "item_042", "run-1",
		"--regenerated-verdict", input(t, envelope(t, "gate.verdict", "verdict_002", second))))
	if code != 0 {
		t.Fatalf("pass exited %d: %s %s", code, out, stderr)
	}
	got := decodeLanding(t, out).Payload
	if got.GatedTree != regen.Tree || got.LandedTree != regen.Tree || got.VerdictID != "verdict_002" {
		t.Fatalf("landing = %+v, want gated == landed == %s", got, regen.Tree)
	}
}
