package store

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
)

// Per-owner registration is how a utility contributes to the store without editing a
// central list: it registers its DDL and its record→row mapping from its own package,
// in an init(), and the store composes what it was given. The event-kind registry
// (event/kind.go) is the model; the DDL list is not a list any more.
//
// Registration is global and happens at package init, so it is complete before any
// store is opened. A registration made after a store has migrated is not applied to
// that store, which is why the pattern is init() and not a call a face remembers.

// ownerDDL is one owner's contribution to the schema.
type ownerDDL struct {
	owner string
	ddl   string
}

// Materializer is one utility's record→row mapping: it validates the record, writes
// the rows the record describes, appends the transition's event in the same
// transaction, and answers the record as stored.
//
// It is the *one* mapping a utility owns, shared by its write face and the seed
// materializer (lanes §1, OQ-L2). A second mapping drifts, and a fixture that can
// construct a state the write face would reject — or cannot construct one it allows —
// makes every test built on it suspect. The mapping lives in the utility's own
// package; the substrate holds only the registration.
type Materializer func(ctx context.Context, tx *Tx, env record.Envelope) (record.Envelope, error)

var (
	registryMu                sync.RWMutex
	registeredDDL             []ownerDDL
	registeredPostColumnDDL   []ownerDDL
	registeredColumns         []ownerColumn
	registeredColumnBackfills []ownerColumnBackfill
	registeredTableBackfills  []ownerTableBackfill
	registeredMachines        []MachineSpec
	registeredVersionSteps    []ownerVersionStep
	materializers             = map[string]materializerEntry{}
	registeredAppendHooks     []AppendHook
)

// AppendHook updates a projection owned outside the store substrate after an event
// has been appended. The callback runs before the caller's transaction commits, so a
// rollback cannot leave an event and its projection at different heads.
type AppendHook func(tx *Tx, event event.Event, seq int64) error

// RegisterAppendHook installs an in-transaction event projection hook. Owners register
// at package initialization, keeping projection updates in the source write boundary.
func RegisterAppendHook(hook AppendHook) error {
	if hook == nil {
		return fmt.Errorf("store: an append hook cannot be nil")
	}
	registryMu.Lock()
	registeredAppendHooks = append(registeredAppendHooks, hook)
	registryMu.Unlock()
	return nil
}

func appendHooks() []AppendHook {
	registryMu.RLock()
	hooks := append([]AppendHook(nil), registeredAppendHooks...)
	registryMu.RUnlock()
	return hooks
}

// RegisterDDL adds one owner's DDL to the schema the store migrates to. The defect
// the registry exists to catch is two writers of one table set, so an owner already
// registered is refused rather than overwritten. The same owner registering the same
// DDL again is a no-op: a package linked twice, or a test run with -count=2, is not a
// defect and must not become an import-time panic.
func RegisterDDL(owner, ddl string) error {
	if owner == "" || ddl == "" {
		return fmt.Errorf("store: a DDL registration needs an owner and a statement")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredDDL {
		if existing.owner != owner {
			continue
		}
		if existing.ddl == ddl {
			return nil
		}
		return fmt.Errorf("store: owner %q is already registered with a different DDL", owner)
	}
	registeredDDL = append(registeredDDL, ownerDDL{owner: owner, ddl: ddl})
	return nil
}

// RegisterPostColumnDDL adds one owner's DDL (typically indexes referencing columns
// added via RegisterColumn) to run after addMissingColumns() in migrate(). Two owners
// registering different DDL under the same owner name is refused; registering the
// identical DDL again under the same owner is a no-op.
func RegisterPostColumnDDL(owner, ddl string) error {
	if owner == "" || ddl == "" {
		return fmt.Errorf("store: a post-column DDL registration needs an owner and a statement")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredPostColumnDDL {
		if existing.owner != owner {
			continue
		}
		if existing.ddl == ddl {
			return nil
		}
		return fmt.Errorf("store: post-column owner %q is already registered with a different DDL", owner)
	}
	registeredPostColumnDDL = append(registeredPostColumnDDL, ownerDDL{owner: owner, ddl: ddl})
	return nil
}

func postColumnMigrations() []string {
	registryMu.RLock()
	owners := make([]ownerDDL, len(registeredPostColumnDDL))
	copy(owners, registeredPostColumnDDL)
	registryMu.RUnlock()
	sort.Slice(owners, func(i, j int) bool { return owners[i].owner < owners[j].owner })
	list := make([]string, 0, len(owners))
	for _, owner := range owners {
		list = append(list, owner.ddl)
	}
	return list
}

// ownerColumn is one column an owner added to a table that already existed when the
// column was added. The declaration is the DDL fragment the column is added with, so
// a store that gains the column through the migration has the shape a fresh store's
// CREATE TABLE declares.
type ownerColumn struct {
	owner  string
	table  string
	column string
	decl   string
}

// RegisterColumn records one column an owner added to a table that already existed
// when the column was added. It is the hook CREATE TABLE IF NOT EXISTS cannot be: that
// statement is a no-op against a store that already has the table, so a column added
// to an existing table reaches every *new* store and none of the old ones, and the
// first write naming the column fails on them. migrate() adds the registered columns a
// store lacks (addMissingColumns).
//
// The column's table is the owner's, so the same (table, column) registered again by
// the same owner is a no-op — a package linked twice, or -count=2, is not a defect —
// and any other registration naming it is refused: two writers of one column would
// make the store's shape depend on import order.
func RegisterColumn(owner, table, column, decl string) error {
	if owner == "" || table == "" || column == "" || decl == "" {
		return fmt.Errorf("store: a column registration needs an owner, a table, a column and a declaration")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredColumns {
		if existing.table != table || existing.column != column {
			continue
		}
		if existing.owner == owner && existing.decl == decl {
			return nil
		}
		return fmt.Errorf("store: column %s.%s is already registered by owner %q", table, column, existing.owner)
	}
	registeredColumns = append(registeredColumns, ownerColumn{owner: owner, table: table, column: column, decl: decl})
	return nil
}

// ownerColumnBackfill is a one-time SQL statement executed immediately after
// addMissingColumns adds the named column to an existing table.
type ownerColumnBackfill struct {
	owner  string
	table  string
	column string
	stmt   string
}

// RegisterColumnBackfill registers a one-time SQL statement to run in the same
// migration transaction immediately after ALTER TABLE adds (table, column).
// If the column already exists on the table, the backfill does not run.
func RegisterColumnBackfill(owner, table, column, stmt string) error {
	if owner == "" || table == "" || column == "" || stmt == "" {
		return fmt.Errorf("store: a column backfill registration needs an owner, a table, a column and a statement")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredColumnBackfills {
		if existing.table != table || existing.column != column {
			continue
		}
		if existing.owner == owner && existing.stmt == stmt {
			return nil
		}
		return fmt.Errorf("store: column backfill for %s.%s is already registered by owner %q", table, column, existing.owner)
	}
	registeredColumnBackfills = append(registeredColumnBackfills, ownerColumnBackfill{
		owner:  owner,
		table:  table,
		column: column,
		stmt:   stmt,
	})
	return nil
}

func columnBackfillFor(table, column string) (string, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, entry := range registeredColumnBackfills {
		if entry.table == table && entry.column == column {
			return entry.stmt, true
		}
	}
	return "", false
}

// TableBackfillFunc populates a newly created table within the migration transaction.
type TableBackfillFunc func(ctx context.Context, tx MigrationExec) error

type ownerTableBackfill struct {
	owner string
	table string
	fn    TableBackfillFunc
}

// RegisterTableBackfill registers a one-time backfill callback to run in the same
// migration transaction when table did not exist before migrations() ran.
// Two owners registering a backfill for the same table is refused; the same owner
// registering the same table again is a no-op.
func RegisterTableBackfill(owner, table string, fn TableBackfillFunc) error {
	if owner == "" || table == "" || fn == nil {
		return fmt.Errorf("store: a table backfill registration needs an owner, a table and a function")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredTableBackfills {
		if existing.table != table {
			continue
		}
		if existing.owner == owner {
			return nil
		}
		return fmt.Errorf("store: table backfill for %s is already registered by owner %q", table, existing.owner)
	}
	registeredTableBackfills = append(registeredTableBackfills, ownerTableBackfill{
		owner: owner,
		table: table,
		fn:    fn,
	})
	return nil
}

func tableBackfills() []ownerTableBackfill {
	registryMu.RLock()
	registered := make([]ownerTableBackfill, len(registeredTableBackfills))
	copy(registered, registeredTableBackfills)
	registryMu.RUnlock()
	sort.Slice(registered, func(i, j int) bool {
		if registered[i].owner != registered[j].owner {
			return registered[i].owner < registered[j].owner
		}
		return registered[i].table < registered[j].table
	})
	return registered
}

// RegisterMaterializer registers one utility's record→row mapping for a record kind.
// Two owners for one kind is the two-writers defect, so it is refused; the same owner
// registering again is a no-op, for the reason RegisterDDL gives.
func RegisterMaterializer(kind, owner string, fn Materializer) error {
	if kind == "" || owner == "" || fn == nil {
		return fmt.Errorf("store: a materializer registration needs a kind, an owner and a function")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if existing, ok := materializers[kind]; ok {
		if existing.owner == owner {
			return nil
		}
		return fmt.Errorf("store: record kind %q already has a materializer owned by %q", kind, existing.owner)
	}
	materializers[kind] = materializerEntry{owner: owner, fn: fn}
	return nil
}

// materializerEntry is one registered mapping and the utility that owns it.
type materializerEntry struct {
	owner string
	fn    Materializer
}

// materializerFor answers the mapping registered for a record kind, and false for a
// kind that materializes no rows. A kind with no mapping is not an error: an event
// that describes no rows has nothing to materialize.
func materializerFor(kind string) (Materializer, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	entry, ok := materializers[kind]
	return entry.fn, ok
}

// migrations is the DDL list in application order: the store's own administration
// first, then the events table, then every registered owner in owner order so the
// order does not depend on import order.
func migrations() []string {
	registryMu.RLock()
	owners := make([]ownerDDL, len(registeredDDL))
	copy(owners, registeredDDL)
	registryMu.RUnlock()
	sort.Slice(owners, func(i, j int) bool { return owners[i].owner < owners[j].owner })
	list := make([]string, 0, len(owners)+2)
	list = append(list, MetaDDL, event.EventsDDL)
	for _, owner := range owners {
		list = append(list, owner.ddl)
	}
	return list
}

// columns is the column registrations in application order: owner order, then table,
// then column, for the reason migrations() sorts.
func columns() []ownerColumn {
	registryMu.RLock()
	registered := make([]ownerColumn, len(registeredColumns))
	copy(registered, registeredColumns)
	registryMu.RUnlock()
	sort.Slice(registered, func(i, j int) bool {
		if registered[i].owner != registered[j].owner {
			return registered[i].owner < registered[j].owner
		}
		if registered[i].table != registered[j].table {
			return registered[i].table < registered[j].table
		}
		return registered[i].column < registered[j].column
	})
	return registered
}

// MachineSpec describes one registered state machine and its compiled SQLite triggers.
type MachineSpec struct {
	Name             string
	Owner            string
	Table            string
	IDColumn         string
	StateColumn      string
	GenerationColumn string
	States           []string
	Initial          []string
	Terminal         []string
	Reclaimable      []string
	Triggers         []string
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// RegisterMachine registers one utility's compiled state machine. Two owners
// registering the same machine name is refused; the same owner registering the
// identical spec again is a no-op.
func RegisterMachine(spec MachineSpec) error {
	if spec.Name == "" || spec.Owner == "" || spec.Table == "" {
		return fmt.Errorf("store: a machine registration needs a name, an owner and a table")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredMachines {
		if existing.Name != spec.Name {
			continue
		}
		if existing.Owner == spec.Owner &&
			existing.Table == spec.Table &&
			existing.IDColumn == spec.IDColumn &&
			existing.StateColumn == spec.StateColumn &&
			existing.GenerationColumn == spec.GenerationColumn &&
			equalStringSlices(existing.States, spec.States) &&
			equalStringSlices(existing.Initial, spec.Initial) &&
			equalStringSlices(existing.Terminal, spec.Terminal) &&
			equalStringSlices(existing.Reclaimable, spec.Reclaimable) &&
			equalStringSlices(existing.Triggers, spec.Triggers) {
			return nil
		}
		return fmt.Errorf("store: machine %q is already registered by owner %q", spec.Name, existing.Owner)
	}
	registeredMachines = append(registeredMachines, MachineSpec{
		Name:             spec.Name,
		Owner:            spec.Owner,
		Table:            spec.Table,
		IDColumn:         spec.IDColumn,
		StateColumn:      spec.StateColumn,
		GenerationColumn: spec.GenerationColumn,
		States:           cloneStrings(spec.States),
		Initial:          cloneStrings(spec.Initial),
		Terminal:         cloneStrings(spec.Terminal),
		Reclaimable:      cloneStrings(spec.Reclaimable),
		Triggers:         cloneStrings(spec.Triggers),
	})
	return nil
}

// RegisteredMachines returns all registered state machines in deterministic name order.
func RegisteredMachines() []MachineSpec {
	registryMu.RLock()
	out := make([]MachineSpec, 0, len(registeredMachines))
	for _, m := range registeredMachines {
		out = append(out, MachineSpec{
			Name:             m.Name,
			Owner:            m.Owner,
			Table:            m.Table,
			IDColumn:         m.IDColumn,
			StateColumn:      m.StateColumn,
			GenerationColumn: m.GenerationColumn,
			States:           cloneStrings(m.States),
			Initial:          cloneStrings(m.Initial),
			Terminal:         cloneStrings(m.Terminal),
			Reclaimable:      cloneStrings(m.Reclaimable),
			Triggers:         cloneStrings(m.Triggers),
		})
	}
	registryMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// archivedJudgeGrants is the event kind the item owner's schema-6 step appends when it
// archives the retired grant table; the library keeps the registration.
const archivedJudgeGrants = "store.judge-grants-archived"

func init() {
	if err := event.Register(archivedJudgeGrants, "store"); err != nil {
		panic(err)
	}
}

// VersionMigrationFunc is one owner's step of a versioned schema migration. It runs
// inside the migration transaction, after the DDL, columns and backfills have been
// applied, so every table an owner registered exists when its step runs.
type VersionMigrationFunc func(ctx context.Context, tx MigrationExec) error

type ownerVersionStep struct {
	owner         string
	targetVersion int
	fn            VersionMigrationFunc
}

// requiredVersionSteps names the owners whose step a legacy store needs before it can
// be marked at the target version when the store holds that owner's table. The tables a
// step reads belong to those owners, so a writer that did not link them cannot run the
// step, and refuses the open.
var requiredVersionSteps = map[int][]struct {
	owner string
	table string
}{
	6: {
		{owner: "drain", table: "workflow_selections"},
		{owner: "item", table: "item_grants"},
	},
}

// RegisterVersionMigration registers the owner's step that brings a legacy store to
// targetVersion. Steps run in (targetVersion, owner) order in the same transaction as
// the schema marker. The same (owner, targetVersion) registered again is a no-op, for
// the reason RegisterDDL gives.
func RegisterVersionMigration(owner string, targetVersion int, fn VersionMigrationFunc) error {
	if owner == "" || targetVersion < 1 || fn == nil {
		return fmt.Errorf("store: a version migration registration needs an owner, a target version and a function")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, existing := range registeredVersionSteps {
		if existing.owner == owner && existing.targetVersion == targetVersion {
			return nil
		}
	}
	registeredVersionSteps = append(registeredVersionSteps, ownerVersionStep{owner: owner, targetVersion: targetVersion, fn: fn})
	return nil
}

// versionSteps answers the registered steps for a store at version, in application order.
func versionSteps(version int) []ownerVersionStep {
	registryMu.RLock()
	var steps []ownerVersionStep
	for _, s := range registeredVersionSteps {
		if version < s.targetVersion && s.targetVersion <= SchemaVersion {
			steps = append(steps, s)
		}
	}
	registryMu.RUnlock()
	sort.Slice(steps, func(i, j int) bool {
		if steps[i].targetVersion != steps[j].targetVersion {
			return steps[i].targetVersion < steps[j].targetVersion
		}
		return steps[i].owner < steps[j].owner
	})
	return steps
}

// missingVersionOwners names the owners whose required step is unregistered for a
// legacy store at version that holds the owner's table.
func missingVersionOwners(ctx context.Context, tx migrationsExec, version int) ([]string, error) {
	registryMu.RLock()
	var missing []string
	var checkTables []struct {
		owner  string
		target int
		table  string
	}
	for target, reqs := range requiredVersionSteps {
		if version >= target {
			continue
		}
		for _, req := range reqs {
			found := false
			for _, s := range registeredVersionSteps {
				if s.owner == req.owner && s.targetVersion == target {
					found = true
					break
				}
			}
			if !found {
				checkTables = append(checkTables, struct {
					owner  string
					target int
					table  string
				}{owner: req.owner, target: target, table: req.table})
			}
		}
	}
	registryMu.RUnlock()
	for _, req := range checkTables {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, req.table).Scan(&n); err != nil {
			return nil, err
		}
		if n != 0 {
			missing = append(missing, fmt.Sprintf("%q (schema %d)", req.owner, req.target))
		}
	}
	sort.Strings(missing)
	return missing, nil
}
