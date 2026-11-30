package statemachine

import (
	"fmt"
	"sort"
	"strings"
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
