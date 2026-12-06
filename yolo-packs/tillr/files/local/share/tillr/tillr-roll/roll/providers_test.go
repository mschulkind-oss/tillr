package roll

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The roller opens no store: it runs faces of tillr-drain and tillr-land. These tests put
// stand-in programs of those two names first on PATH. The stand-ins print the providers'
// own example files (tools/tillr-drain/contract and tools/tillr-land/contract), so the
// roller is tested against the records the providers pin, never against typed tables.

const (
	drainContractDir = "../../tillr-drain/contract"
	landContractDir  = "../../tillr-land/contract"
)

const standInDrain = `#!/bin/sh
d="$ROLL_TEST_PROVIDERS"
case "$1" in
build-facts) cat "$d/facts.json" ;;
roll-failed)
	[ -e "$d/refuse-record" ] && { echo "store unusable" >&2; exit 1; }
	printf '%s\t' "$@" >> "$d/roll-failed.log"; echo >> "$d/roll-failed.log" ;;
*) echo "unknown face" >&2; exit 2 ;;
esac
`

const standInLand = `#!/bin/sh
d="$ROLL_TEST_PROVIDERS"
case "$1" in
landing-proof)
	[ -e "$d/proof.json" ] && grep -q "\"$5\"" "$d/proof.json" && { cat "$d/proof.json"; exit 0; }
	echo "no landing is recorded" >&2; exit 1 ;;
*) echo "unknown face" >&2; exit 2 ;;
esac
`

type providers struct{ dir string }

// installProviders puts the stand-ins first on PATH for the test.
func installProviders(t *testing.T) *providers {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{DrainProgram: standInDrain, LandProgram: standInLand} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ROLL_TEST_PROVIDERS", dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &providers{dir: dir}
}

// providersOf answers the stand-ins a fixture installed for this test.
func providersOf(t *testing.T) *providers {
	t.Helper()
	dir := os.Getenv("ROLL_TEST_PROVIDERS")
	if dir == "" {
		t.Fatal("no providers installed")
	}
	return &providers{dir: dir}
}

// setBuilds starts from the drain's example build-facts and sets each named role's revision.
func (p *providers) setBuilds(t *testing.T, revisions map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(drainContractDir, "build-facts", "facts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []BuildFact
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	kept := rows[:0]
	for _, row := range rows {
		if rev, ok := revisions[row.Role]; ok {
			row.Revision = rev
			kept = append(kept, row)
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "facts.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// setProof starts from the land example proof and names the commit and trees.
func (p *providers) setProof(t *testing.T, commit, gated, landed string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(landContractDir, "landing-proof", "proof.json"))
	if err != nil {
		t.Fatal(err)
	}
	var proof map[string]string
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	proof["trunk_after"], proof["gated_tree"], proof["landed_tree"] = commit, gated, landed
	out, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "proof.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
}

// refuseRecords makes roll-failed exit nonzero, as a store the drain cannot open does.
func (p *providers) refuseRecords(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, "refuse-record"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// recorded answers the roll-failed invocations as flag->value maps.
func (p *providers) recorded(t *testing.T) []map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(p.dir, "roll-failed.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		fields := strings.Split(strings.TrimSuffix(line, "\t"), "\t")
		m := map[string]string{}
		for i := 1; i+1 < len(fields); i += 2 {
			m[strings.TrimPrefix(fields[i], "--")] = fields[i+1]
		}
		out = append(out, m)
	}
	return out
}
