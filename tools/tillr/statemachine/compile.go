package statemachine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// DDL is the compiled SQLite enforcement for one declaration. Every field is a
// pure function of the declaration, so two compilations are byte-identical.
type DDL struct {
	// StateColumn is the column definition for the state column.
	StateColumn string
	// GenerationColumn is the column definition for the generation counter.
	GenerationColumn string
	// Triggers are the BEFORE INSERT, BEFORE UPDATE OF state and BEFORE DELETE
	// triggers, each ending in RAISE(ABORT, ...).
	Triggers []string
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func list(values []string) string {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	quoted := make([]string, len(sorted))
	for i, v := range sorted {
		quoted[i] = quote(v)
	}
	return strings.Join(quoted, ", ")
}

// CompileSQLiteDDL validates the declaration and compiles its SQLite CHECK and
// RAISE(ABORT) trigger DDL.
func CompileSQLiteDDL(d Declaration) (DDL, error) {
	return Compile(d)
}

const machineAdjudicationDDL = `
CREATE TABLE IF NOT EXISTS machine_activations (
  machine_name    TEXT PRIMARY KEY,
  table_name      TEXT NOT NULL,
  activated_at    INTEGER NOT NULL,
  snapshot_digest TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS machine_adjudications (
  machine_name   TEXT NOT NULL,
  row_id         TEXT NOT NULL,
  mapped_state   TEXT NOT NULL,
  evidence       TEXT NOT NULL,
  adjudicated_at INTEGER NOT NULL,
  PRIMARY KEY (machine_name, row_id)
);
`

func init() {
	if err := store.RegisterDDL("statemachine", machineAdjudicationDDL); err != nil {
		panic(err)
	}
}

// RegisterMachine compiles d via CompileSQLiteDDL and registers the machine and
// its triggers with store under (owner, name).
func RegisterMachine(owner, name string, d Declaration) error {
	ddl, err := CompileSQLiteDDL(d)
	if err != nil {
		return err
	}
	return store.RegisterMachine(store.MachineSpec{
		Name:             name,
		Owner:            owner,
		Table:            d.Table,
		IDColumn:         d.IDColumn,
		StateColumn:      d.StateColumn,
		GenerationColumn: d.GenerationColumn,
		States:           d.States,
		Initial:          d.Initial,
		Terminal:         d.Terminal,
		Reclaimable:      d.Reclaimable,
		Triggers:         ddl.Triggers,
	})
}

// Compile validates the declaration and renders its SQLite enforcement.
func Compile(d Declaration) (DDL, error) {
	if err := d.Validate(); err != nil {
		return DDL{}, err
	}
	t, s := d.Table, d.StateColumn
	out := DDL{
		StateColumn:      fmt.Sprintf("%s TEXT NOT NULL CHECK (%s IN (%s))", s, s, list(d.States)),
		GenerationColumn: fmt.Sprintf("%s INTEGER NOT NULL DEFAULT 0", d.GenerationColumn),
	}
	out.Triggers = append(out.Triggers, fmt.Sprintf(
		"CREATE TRIGGER IF NOT EXISTS %[1]s_sm_insert BEFORE INSERT ON %[1]s\n"+
			"WHEN NEW.%[2]s NOT IN (%[3]s)\n"+
			"BEGIN SELECT RAISE(ABORT, %[4]s); END;",
		t, s, list(d.Initial), quote(t+": a row may be inserted only in an initial state")))

	pairs := make([]string, 0, len(d.Edges))
	for _, e := range d.Edges {
		if e.From == e.To {
			continue // This trigger checks state changes only.
		}
		pairs = append(pairs, "("+quote(e.From)+", "+quote(e.To)+")")
	}
	sort.Strings(pairs)
	allowed := "0"
	if len(pairs) > 0 {
		allowed = fmt.Sprintf("(OLD.%s, NEW.%s) IN (VALUES %s)", s, s, strings.Join(pairs, ", "))
	}
	out.Triggers = append(out.Triggers, fmt.Sprintf(
		"CREATE TRIGGER IF NOT EXISTS %[1]s_sm_update BEFORE UPDATE OF %[2]s ON %[1]s\n"+
			"WHEN NEW.%[2]s IS NOT OLD.%[2]s AND NOT (%[3]s)\n"+
			"BEGIN SELECT RAISE(ABORT, %[4]s); END;",
		t, s, allowed, quote(t+": undeclared state edge")))

	when := "1"
	if len(d.Reclaimable) > 0 {
		when = fmt.Sprintf("OLD.%s NOT IN (%s)", s, list(d.Reclaimable))
	}
	out.Triggers = append(out.Triggers, fmt.Sprintf(
		"CREATE TRIGGER IF NOT EXISTS %[1]s_sm_delete BEFORE DELETE ON %[1]s\n"+
			"WHEN %[2]s\n"+
			"BEGIN SELECT RAISE(ABORT, %[3]s); END;",
		t, when, quote(t+": a row in a non-reclaimable state cannot be deleted")))
	return out, nil
}
