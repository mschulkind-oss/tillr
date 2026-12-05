package main_test

// The land utility's contract entries (docs/design/tillr-utility-contracts/tillr-land.md):
// each entry of contract/provides is rebuilt here from the real face and compared with the
// committed example. Setting TILLR_CONTRACT_UPDATE=1 rewrites the example; that rewrite is a
// contract change and lands with its consumers (tools/tillr-roll reads it).

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// landing-proof prints the gated and landed trees of the landed row a trunk commit names, and
// exits nonzero for a commit no landed row names. It opens the store read-only.
func TestContractLandingProofFace(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(scratch(t, "landing-proof"), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	const (
		tip  = "0123456789abcdef0123456789abcdef01234567"
		tree = "89abcdef0123456789abcdef0123456789abcdef"
	)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree)
			VALUES ('landing_a', 'item_a', 'run_a', 'verdict_a', 'landed', 'b', 'h', 'b', ?, ?, ?)`, tip, tree, tree)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	exe := landBin.Path(t)
	out, err := exec.Command(exe, "landing-proof", "--store", path, "--trunk-after", tip).Output()
	if err != nil {
		t.Fatalf("landing-proof: %v", err)
	}
	rel := filepath.Join("contract", "landing-proof", "proof.json")
	if os.Getenv("TILLR_CONTRACT_UPDATE") == "1" {
		if err := os.WriteFile(rel, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, want) {
		t.Errorf("%s differs from what tillr-land now produces:\n--- committed\n%s\n--- produced\n%s", rel, want, out)
	}

	cmd := exec.Command(exe, "landing-proof", "--store", path, "--trunk-after", "ffffffffffffffffffffffffffffffffffffffff")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("landing-proof of an unlanded commit exited 0:\n%s", out)
	}
	cmd = exec.Command(exe, "landing-proof", "--store", filepath.Join(filepath.Dir(path), "missing.db"), "--trunk-after", tip)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("landing-proof of a missing store exited 0:\n%s", out)
	}
}
