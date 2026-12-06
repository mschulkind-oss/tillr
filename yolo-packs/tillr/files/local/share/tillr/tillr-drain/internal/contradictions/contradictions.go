package contradictions

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

// Suffix is the outbox record's file-name suffix; tillr-gate's testverdicts package writes it.
const Suffix = ".contradiction.json"

// Test is one contradicted test.
type Test struct {
	Selector  string `json:"selector"`
	FirstLine string `json:"first_line,omitempty"`
	Output    string `json:"output,omitempty"`
}

// Record is one outbox file.
type Record struct {
	Path  string `json:"-"`
	Key   string `json:"key"`
	Time  string `json:"time"`
	Tests []Test `json:"tests"`
}

// Dir returns the outbox directory for the repository at root:
// <git-common-dir>/tillr-gate/test-verdicts.
func Dir(ctx context.Context, root string) (string, error) {
	if _, commonDir, ok := heavy.GitLayoutFast(root); ok {
		return filepath.Join(commonDir, "tillr-gate", "test-verdicts"), nil
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return filepath.Join(strings.TrimSpace(string(out)), "tillr-gate", "test-verdicts"), nil
}

// Pending reads every outbox record in dir. A missing directory has none; an unreadable
// record is skipped so it cannot stall the rest.
func Pending(dir string) []Record {
	names, err := filepath.Glob(filepath.Join(dir, "*"+Suffix))
	if err != nil {
		return nil
	}
	var out []Record
	for _, name := range names {
		raw, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		var rec Record
		if json.Unmarshal(raw, &rec) != nil || len(rec.Tests) == 0 {
			continue
		}
		rec.Path = name
		out = append(out, rec)
	}
	return out
}

// Clear removes one consumed record.
func Clear(rec Record) { _ = os.Remove(rec.Path) }
