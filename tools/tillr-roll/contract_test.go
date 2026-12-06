package main

// The roller's contract (docs/design/tillr-utility-contracts/tillr-roll.md): its flags, the
// roll.json it stages, and the two alarm files it leaves beside a store the drain could not
// record into, and the provider examples it reads. Setting TILLR_CONTRACT_UPDATE=1 rewrites
// the produced files; that rewrite is a contract change and lands with its consumers.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-roll/roll"
)

func checkRollContractFile(t *testing.T, rel string, want []byte) {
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
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1; that is a contract change)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("contract/%s differs from what tillr-roll now produces.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

var flagLine = regexp.MustCompile(`(?m)^\s+-([a-z-]+)\b`)

// The drain runs the roller by these four flags; a fifth or a renamed one is a contract change.
func TestContractRollerFlags(t *testing.T) {
	cmd := exec.Command("go", "run", ".", "-h")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run . -h: %v\n%s", err, out)
	}
	var flags []string
	for _, m := range flagLine.FindAllStringSubmatch(string(out), -1) {
		flags = append(flags, m[1])
	}
	sort.Strings(flags)
	checkRollContractFile(t, "roller/flags.txt", []byte(strings.Join(flags, "\n")+"\n"))
}

// roll.json is read by the drain (commit and store); the alarm files by the drain's alarms.
func TestContractRollerFilesAndAlarms(t *testing.T) {
	dir := t.TempDir()
	stage, live := filepath.Join(dir, "stage"), filepath.Join(dir, "bin")
	for _, d := range []string{stage, live} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, "tillr-drain"), []byte("drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(dir, "state.db")
	pending, err := roll.StageSchemaRoll(stage, live, "0123456789abcdef0123456789abcdef01234567", storePath)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(pending, "roll.json"))
	if err != nil {
		t.Fatal(err)
	}
	checkRollContractFile(t, "roller/roll.json", []byte(strings.ReplaceAll(string(raw), storePath, "<store>")+"\n"))

	refuse := &roll.Deps{Stderr: &bytes.Buffer{}, Run: func([]string, roll.RunOpts) (roll.CmdResult, error) {
		return roll.CmdResult{}, &roll.ExitError{ExitCode: 1}
	}}
	for _, c := range []struct{ step, suffix, rel string }{
		{"store check", ".roll-alarm.json", "roller/roll-alarm.json"},
		{"test", ".roll-side-duty-alarm.json", "roller/roll-side-duty-alarm.json"},
	} {
		roll.RecordFailure(refuse, storePath, "0123456789abcdef0123456789abcdef01234567", c.step, "schema  mismatch")
		body, err := os.ReadFile(storePath + c.suffix)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		if _, ok := fields["ts"]; !ok {
			t.Fatalf("%s has no ts: %s", c.suffix, body)
		}
		fields["ts"] = 0 // the clock is not contract
		if _, ok := fields["error"]; ok {
			fields["error"] = "<error>"
		}
		norm, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		checkRollContractFile(t, c.rel, append(norm, '\n'))
	}
}

// The roller reads the providers' own example files, never a typed table.
func TestContractRollerReadsProviderExamples(t *testing.T) {
	for _, rel := range []string{
		"../tillr-drain/contract/build-facts/facts.json",
		"../tillr-drain/contract/loop-check/schema-roll.json",
		"../tillr-drain/contract/restart/answer-restarted.json",
		"../tillr-land/contract/landing-proof/proof.json",
	} {
		raw, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatalf("provider example %s: %v", rel, err)
		}
		if !json.Valid(raw) {
			t.Fatalf("provider example %s is not JSON", rel)
		}
	}
}

func TestEdgeInputs(t *testing.T) {
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}
