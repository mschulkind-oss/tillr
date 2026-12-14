package statemachine_test

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// Run the generated triggers here so the standalone statemap module needs no driver.
func TestStatemapSQLRetryAndEscalation(t *testing.T) {
	// Include the sibling Statemap generator in the Go test cache key.
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
	const src = `machine jobs
  storage
    table jobs
    id_column id
    state_column phase
    generation_column rev
    retry_column attempts
    error_column reason
error trunk_rewritten non_retryable escalate=held
error stale non_retryable escalate=failed
error temporary retryable
state active initial
state held terminal
state failed terminal
event retry
event hold
event fail
from active on retry -> active
  bounded attempts max=3 escalate=held
from active on hold -> held
from active on fail -> failed
`
	path := filepath.Join(t.TempDir(), "jobs.sm")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", "-C", "../../statemap", "./cmd/statemap", "gen", "--sql", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("statemap gen: %v\n%s", err, out)
	}
	columns := []string{"id INTEGER PRIMARY KEY", "reason TEXT"}
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.HasPrefix(line, "-- ") && strings.Contains(line, " NOT NULL") {
			columns = append(columns, strings.TrimPrefix(line, "-- "))
		}
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE jobs (" + strings.Join(columns, ", ") + ");\n" + string(out)); err != nil {
		t.Fatal(err)
	}
	const bound = "jobs: retry count attempts exceeded max 3 without escalating to held"
	const fatal = "jobs: non-retryable error must transition to its declared escalate state"
	for _, tc := range []struct{ statement, wantErr string }{
		{"INSERT INTO jobs (phase, attempts) VALUES ('active', -1)", "CHECK constraint failed"},
		{"INSERT INTO jobs (phase, attempts) VALUES ('active', 4)", "CHECK constraint failed"},
		{"INSERT INTO jobs (phase, attempts) VALUES ('active', 3)", ""},
		{"UPDATE jobs SET attempts=0", ""},
		{"UPDATE jobs SET attempts=2", ""},
		{"UPDATE jobs SET attempts=3", bound},
		{"UPDATE jobs SET attempts=4, phase='held'", bound},
		{"UPDATE jobs SET attempts=3, phase='held'", ""},
		{"UPDATE jobs SET reason='temporary'", ""},
		{"UPDATE jobs SET reason='trunk_rewritten'", ""},
		{"UPDATE jobs SET reason='trunk-rewritten'", fatal},
		{"UPDATE jobs SET reason='trunk-rewritten', phase='failed'", fatal},
		{"UPDATE jobs SET reason='trunk-rewritten', phase='held'", ""},
		{"UPDATE jobs SET reason='stale', phase='held'", fatal},
		{"UPDATE jobs SET reason='stale', phase='failed'", ""},
	} {
		if _, err := db.Exec("SAVEPOINT example; INSERT INTO jobs (phase) VALUES ('active')"); err != nil {
			t.Fatal(err)
		}
		_, err := db.Exec(tc.statement)
		if (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: got %v, want error %q", tc.statement, err, tc.wantErr)
		}
		if _, err := db.Exec("ROLLBACK TO example; RELEASE example"); err != nil {
			t.Fatal(err)
		}
	}
}
