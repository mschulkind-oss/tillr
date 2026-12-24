package main_test

// The land utility's contract entries (docs/design/tillr-utility-contracts/tillr-land.md):
// each entry of contract/provides is rebuilt here from the real face and compared with the
// committed example. Setting TILLR_CONTRACT_UPDATE=1 rewrites the example; that rewrite is a
// contract change and lands with its consumers (tools/tillr-roll reads it).

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func checkContractFile(t *testing.T, rel string, want []byte) {
	t.Helper()
	path := filepath.Join("contract", filepath.FromSlash(rel))
	if os.Getenv("TILLR_CONTRACT_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("contract/%s differs from what tillr-land now produces:\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func nameSetBytes(names []string) []byte {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	return []byte(strings.Join(sorted, "\n") + "\n")
}

func readNameSet(t *testing.T, rel string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("contract", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	trimmed := strings.TrimSuffix(string(raw), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// landing-proof prints the gated and landed trees of the landed row a trunk commit names, and
// exits nonzero for a commit no landed row names. It opens the store read-only.
func TestContractLandingProofFace(t *testing.T) {
	t.Parallel()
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

func TestContractPassFace(t *testing.T) {
	t.Parallel()
	flags := []string{
		"--store", "--repo", "--item", "--run", "--base", "--head",
		"--message-from", "--run-dir", "--observed-trunk", "--base-ref",
		"--verdict", "--regenerated-verdict", "--kind", "--now", "--lock", "--lock-timeout",
		"--scope-owns", "--shared-path",
	}
	exe := landBin.Path(t)
	helpOut, err := exec.Command(exe, "pass", "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("pass --help: %v\n%s", err, helpOut)
	}
	help := string(helpOut)
	for _, flag := range flags {
		if !strings.Contains(help, "-"+strings.TrimPrefix(flag, "--")) {
			t.Errorf("pass face does not accept %s", flag)
		}
	}
	doc := struct {
		Face      string         `json:"face"`
		Flags     []string       `json:"flags"`
		ExitCodes map[string]int `json:"exit_codes"`
	}{
		Face:  "pass",
		Flags: flags,
		ExitCodes: map[string]int{
			"ok":           record.ExitOK,
			"negative":     record.ExitNegative,
			"usage":        record.ExitUsage,
			"incompatible": record.ExitIncompatible,
			"external":     record.ExitExternal,
			"internal":     record.ExitInternal,
		},
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, '\n')
	rel := filepath.Join("contract", "faces", "pass.json")
	if os.Getenv("TILLR_CONTRACT_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			t.Fatal(err)
		}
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
}

func TestContractNameSets(t *testing.T) {
	t.Parallel()
	checkContractFile(t, "names/results.txt", nameSetBytes([]string{
		land.ResultLanded,
		land.ResultSquashConflict,
		land.ResultRefused,
	}))

	checkContractFile(t, "names/refusal-reasons.txt", nameSetBytes(land.Reasons()))

	obsKinds := []string{"acquired", "receipt", "released", "squash", "trunk-move"}
	landingSrc, err := os.ReadFile(filepath.Join("land", "landing.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range obsKinds {
		if !strings.Contains(string(landingSrc), `"`+k+`"`) {
			t.Errorf("lock observation kind %q not found in land/landing.go", k)
		}
	}
	checkContractFile(t, "names/lock-observation-kinds.txt", nameSetBytes(obsKinds))
}

func TestContractRefPrefixes(t *testing.T) {
	t.Parallel()
	prefixes := []string{
		land.LandedRefPrefix,
		land.RecoveryPrefix,
		land.PublishedRefPrefix,
		"refs/tillr/runs/",
		"refs/tillr/trunk-history/",
	}
	var landSrc strings.Builder
	entries, err := os.ReadDir("land")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join("land", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		landSrc.Write(b)
	}
	for _, p := range prefixes {
		if !strings.Contains(landSrc.String(), p) {
			t.Errorf("ref prefix %q not found in land/*.go", p)
		}
	}
	checkContractFile(t, "places/ref-prefixes.txt", nameSetBytes(prefixes))
	for _, p := range readNameSet(t, "places/ref-prefixes.txt") {
		if !strings.HasPrefix(p, "refs/tillr/") {
			t.Errorf("ref prefix %q does not start with refs/tillr/", p)
		}
	}
}

func TestContractReaderSymbols(t *testing.T) {
	t.Parallel()
	// Compile-time pin that *land.Lock exposes TryAcquire() (bool, error).
	var _ func() (bool, error) = (*land.Lock)(nil).TryAcquire

	for _, pkg := range []string{"land", "testseed"} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, pkg, func(fi os.FileInfo) bool {
			return !strings.HasSuffix(fi.Name(), "_test.go")
		}, 0)
		if err != nil {
			t.Fatalf("reading package %s: %v", pkg, err)
		}
		names := map[string]bool{}
		for _, p := range pkgs {
			for _, f := range p.Files {
				for _, decl := range f.Decls {
					switch d := decl.(type) {
					case *ast.FuncDecl:
						if d.Recv == nil && d.Name.IsExported() {
							names[d.Name.Name] = true
						}
					case *ast.GenDecl:
						for _, spec := range d.Specs {
							switch s := spec.(type) {
							case *ast.TypeSpec:
								if s.Name.IsExported() {
									names[s.Name.Name] = true
								}
							case *ast.ValueSpec:
								for _, n := range s.Names {
									if n.IsExported() {
										names[n.Name] = true
									}
								}
							}
						}
					}
				}
			}
		}
		var list []string
		for name := range names {
			list = append(list, name)
		}
		checkContractFile(t, "readers/"+pkg+".txt", nameSetBytes(list))
		for _, sym := range readNameSet(t, "readers/"+pkg+".txt") {
			if !names[sym] {
				t.Errorf("contract/readers/%s.txt lists %s, which package %s no longer exports", pkg, sym, pkg)
			}
		}
	}
}

func TestContractLandingRecord(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	wantLanding := land.Landing{
		LandingID:         "landing-example-0001",
		ItemID:            "item-example",
		RunID:             "run-example",
		VerdictID:         "verdict-example",
		Result:            land.ResultLanded,
		Reason:            "",
		Kind:              land.KindFinal,
		BaseRef:           "refs/heads/main",
		BaseSHA:           "0123456789abcdef0123456789abcdef01234567",
		HeadSHA:           "1111111111111111111111111111111111111111",
		TrunkBefore:       "0123456789abcdef0123456789abcdef01234567",
		TrunkAfter:        "2222222222222222222222222222222222222222",
		GatedTree:         "3333333333333333333333333333333333333333",
		LandedTree:        "3333333333333333333333333333333333333333",
		ConflictPaths:     []string{},
		GateSkippedReason: "",
	}
	env := land.LandingRecord(wantLanding, record.Envelope{CreatedAt: at})
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	checkContractFile(t, "records/land.landing.json", raw)

	committed, err := os.ReadFile(filepath.Join("contract", "records", "land.landing.json"))
	if err != nil {
		t.Fatal(err)
	}
	var gotEnv record.Envelope
	if err := json.Unmarshal(committed, &gotEnv); err != nil {
		t.Fatal(err)
	}
	var gotLanding land.Landing
	if err := json.Unmarshal(gotEnv.Payload, &gotLanding); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotLanding, wantLanding) {
		t.Fatalf("round-tripped landing = %+v, want %+v", gotLanding, wantLanding)
	}
}

func TestContractProvidedTablesAndEvents(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("contract", "provides"))
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	err = filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "contract" || strings.HasPrefix(d.Name(), ".")) && path != "." {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, k := range event.Kinds() {
		kinds[k.Name] = true
	}
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch fields[0] {
		case "table":
			seen++
			if !regexp.MustCompile(`(?i)CREATE TABLE (IF NOT EXISTS )?` + regexp.QuoteMeta(fields[1]) + `\b`).MatchString(source.String()) {
				t.Errorf("provides table %s: no CREATE TABLE in tillr-land's source", fields[1])
			}
		case "event":
			seen++
			if !kinds[fields[1]] {
				t.Errorf("provides event %s: tillr-land registers no such kind", fields[1])
			}
		}
	}
	if seen == 0 {
		t.Fatal("contract/provides lists no table or event entry")
	}
}
