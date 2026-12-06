package drain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The loop reads the roll command's relayed output for the record `loop --check --json`
// prints, and the contract's own examples decide it.
func TestSchemaRollRecordReadsTheCheckRecordNotASentence(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("..", "contract", "loop-check", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	if !schemaRollRecord(read("schema-roll.json")) {
		t.Fatal("the schema-roll example was not read as a schema roll")
	}
	for _, line := range []string{read("no-schema-roll.json"), SchemaRollCheckLine, "", "{", `{"schema_migration_required":"yes"}`} {
		if schemaRollRecord(line) {
			t.Errorf("%q was read as a schema roll", line)
		}
	}
}
