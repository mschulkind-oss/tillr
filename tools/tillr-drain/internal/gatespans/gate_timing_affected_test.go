package gatespans

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadGateTimingChecksKeepsGoAffectedCounts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	verdict := `{"payload":{"checks":[{"check_id":"go-affected","execution":"ran","wall_ms":9,` +
		`"go_affected":{"packages":[{"import_path":"p/a","cached":false,"shards":3,"cached_shards":1}]}}]}}`
	if err := os.WriteFile(filepath.Join(dir, GateFastVerdictFile), []byte(verdict), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ReadGateTimingChecks(dir)["go-affected"]
	want := `{"packages":[{"import_path":"p/a","cached":false,"shards":3,"cached_shards":1}]}`
	if got.Execution != "ran" || string(got.GoAffected) != want {
		t.Fatalf("go_affected counts lost: %+v", got)
	}
}
