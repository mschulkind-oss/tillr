// Command tillr-store creates, seeds, verifies and interrogates a tillr store. It is
// the utility every other utility's fixture starts from, so its report is a contract
// rather than a convenience.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	// Each utility owns its schema registration, in a leaf schema package. Link all four
	// here so init creates the whole store without asking any read face to migrate it, and
	// without linking the drain loop or the landing transaction: an edit to either must not
	// select this module's tests.
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	_ "github.com/mschulkind-oss/tillr-land/schema"
	_ "github.com/mschulkind-oss/tillr-run/schema"

	// The watch and loops tables are linked through the drain loop; link
	// them directly so init output matches the loop.
	_ "github.com/mschulkind-oss/tillr/loops"
	_ "github.com/mschulkind-oss/tillr/watch"

	// item and run also register the record→row mappings `seed` materializes through
	// (tools/tillr/store/fixture.go), which cannot live in a schema-only package because
	// they call item.Apply and run.Apply.
	_ "github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-run/run"

	"github.com/mschulkind-oss/tillr-store/trials"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// utility is the producer name every record this binary emits carries.
const utility = "store"

// version is this binary's producer version. The version set is released together
// (design §11), so this moves with the set rather than on its own.
const version = "0.1.0"

// main flushes the SQLite trace on every route out of the process: before os.Exit,
// which skips defers, and through the deferred call when a panic unwinds this
// goroutine. Tracing off, each flush is one atomic load.
// init registers the one index drain's read faces rely on over run's table. It lives here
// rather than in the run leaf because a store whose runs table predates a column must stay
// migratable, and here rather than only in the drain loop so init output keeps the index.
func init() {
	if err := store.RegisterPostColumnDDL("run-indexes", `
CREATE INDEX IF NOT EXISTS runs_item_started ON runs (item_id, started_at);
CREATE INDEX IF NOT EXISTS runs_live ON runs (state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping');
`); err != nil {
		panic(err)
	}
}

func main() {
	defer store.FlushSQLiteTraceAtExit()
	code, ran := trials.MaybeRole() // a trial writer, worker or reader runs its role
	if !ran {
		code = run(os.Args[1:])
	}
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

// run dispatches one face and prints the record it produced. A face returns its
// record and its exit code together, so the exit is fixed where the outcome is
// known rather than reconstructed here.
func run(args []string) int {
	if handled, code := tillrStoreDiscovery(args, os.Stdout, os.Stderr); handled {
		return code
	}
	if len(args) == 0 {
		return usagef("a face is required: %s", faceList)
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Print(mainHelp)
		return record.ExitOK
	}
	if args[0] == "--version" {
		fmt.Println(buildstamp.Read().String())
		return record.ExitOK
	}
	face, rest := args[0], args[1:]

	var (
		env  record.Envelope
		code int
	)
	switch face {
	case "inventory":
		env, code = inventoryFace(rest)
	case "init":
		env, code = initFace(rest)
	case "charter":
		env, code = charterFace(rest)
	case "definition":
		env, code = charterFace(rest)
	case "seed":
		env, code = seedFace(rest)
	case "check":
		env, code = checkFace(rest)
	case "recover":
		env, code = recoverFace(rest)
	case "events":
		env, code = eventsFace(rest)
	case "trials":
		env, code = trialsFace(rest)
	case "checkpoint":
		env, code = checkpointFace(rest)
	case "compact":
		env, code = compactFace(rest)
	case "adjudicate":
		env, code = adjudicateFace(rest)
	default:
		return usagef("unknown face %q: want %s", face, faceList)
	}
	if code == helpExit {
		// The face answered `--help`: its flags went to stdout and nothing ran.
		return record.ExitOK
	}

	// A face that produced a record prints it whatever its exit code: exit 3's report
	// is the answer to "what schema is this", not a dropped artifact. A face that could
	// not describe the store at all returns no record, and prints only its diagnostic.
	if env.Kind != "" {
		raw, err := record.Encode(env)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tillr-store: %v\n", err)
			return record.ExitInternal
		}
		fmt.Println(string(raw))
	}
	return code
}

// report is the payload of store.report. Except for charter and inventory, each
// face emits the same shape describing the store as it stands after the face ran,
// and action says which face produced it: a consumer that reads schema_version does
// not have to know which face wrote the record.
type report struct {
	Action                  string         `json:"action"`
	Charter                 string         `json:"charter,omitempty"`
	SchemaVersion           int            `json:"schema_version"`
	SupportedRecordVersions []int          `json:"supported_record_versions"`
	EventHeadSeq            int64          `json:"event_head_seq"`
	TableCounts             map[string]int `json:"table_counts"`
	Fixture                 bool           `json:"fixture"`
	Integrity               string         `json:"integrity"`
	Since                   *int64         `json:"since,omitempty"`
	EventCount              *int           `json:"event_count,omitempty"`
	// NextSince is the cursor the events face's caller advances to: the last seq in the
	// file it wrote, or the unchanged since when the file is empty. It is never
	// event_head_seq -- the head is the store's, and a caller that advanced to it would
	// skip every event appended after this read.
	NextSince    *int64 `json:"next_since,omitempty"`
	JournalFound string `json:"journal_found,omitempty"`
	// Log is the write-ahead log as its file shows it, on check and checkpoint: no
	// program's own work copies the log into the database file, so its size is read here.
	Log *logReport `json:"log,omitempty"`
	// Checkpoint is what the checkpoint face's one cycle did.
	Checkpoint *checkpointReport `json:"checkpoint,omitempty"`
}

// logReport is store.LogState as the report spells it: the log file's bytes, the frames
// written since the log last restarted, and whether the log could be read at all.
type logReport struct {
	Bytes  int64 `json:"bytes"`
	Frames int   `json:"frames"`
	Known  bool  `json:"known"`
}

func logOf(path string) *logReport {
	l := store.ReadLog(path)
	return &logReport{Bytes: l.Bytes, Frames: l.Frames, Known: l.Known}
}

// checkpointReport is store.Checkpointed as the report spells it.
type checkpointReport struct {
	LogFrames    int  `json:"log_frames"`
	CopiedFrames int  `json:"copied_frames"`
	Restarted    bool `json:"restarted"`
	// Busy is SQLite's answer that a reader or writer kept the checkpoint from copying
	// everything; WriterBusy that one of the cycle's two writes waited out the busy
	// timeout behind another writer.
	Busy       bool `json:"busy"`
	WriterBusy bool `json:"writer_busy"`
	// Truncated is whether --truncate shrank the log file; it is reported only with the flag.
	Truncated *bool `json:"truncated,omitempty"`
}

// initFace creates the store, migrating it, and marks it as a fixture when asked.
func initFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("init")
	path := fs.String("store", "", "the store to create")
	fixture := fs.Bool("fixture", false, "mark the store as a fixture, which is what makes it seedable")
	charter := fs.String("charter", "", "charter name or bundle path to record in the store")
	definitionPath := fs.String("definition", "", "compatibility alias for a charter file to record in the store")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("init needs --store <path>")
	}
	if *definitionPath != "" && *charter != "" {
		return record.Envelope{}, usagef("init accepts either --definition or --charter, not both")
	}

	// Validate before any directory or store is created.
	var content []byte
	var setDefinition bool
	if *charter != "" {
		var err error
		content, err = readCharterDefinition(*path, *charter)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
		setDefinition = true
	} else if *definitionPath != "" {
		var err error
		content, err = readDefinitionFile(*definitionPath)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
		setDefinition = true
	} else {
		var err error
		content, setDefinition, err = resolveInitCharterFromSettings(*path)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
	}
	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "init"); code != record.ExitOK {
		return env, code
	}
	var s *store.Store
	var err error
	if *fixture {
		s, err = store.InitFixture(ctx, *path)
	} else {
		s, err = store.Open(ctx, *path, true)
	}
	if err != nil {
		if errors.Is(err, store.ErrLiveStore) {
			return record.Envelope{}, usagef("%v", err)
		}
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	var setDef definition.Definition
	if setDefinition {
		rec, err := definition.Set(ctx, s, content)
		if err != nil {
			return record.Envelope{}, definitionFailure(err)
		}
		setDef = rec.Parsed
	}
	env, code := describe(s, "init")
	if code == record.ExitOK {
		// stderr, not the JSON record: the record is the store's contract and stays as it was.
		if setDefinition && setDef.Completes == "hook" {
			fmt.Fprintf(os.Stderr, initHookNextSteps, *path, setDef.Name)
		} else {
			fmt.Fprintf(os.Stderr, initNextSteps, *path)
		}
	}
	return env, code
}

// initNextSteps is the hint a created store prints on stderr. It names the two faces a
// new store is used through first, with the store path filled in.
const initNextSteps = "next: tillr-item sync --store %[1]s --root <repo> imports the repository's item blocks; " +
	"tillr-item idea --store %[1]s --root <repo> --to last saves an idea\n"

const initHookNextSteps = "next: tillr item request --store %[1]s --root <repo> --title \"<title>\" --body \"<details>\" files an item; " +
	"tillr drain loop --store %[1]s --root <repo> --charter %[2]s runs it\n"

// seedFace imports a record bundle into a fixture store. Seeding a live store is the
// one mistake that cannot be undone, so the refusal is exit 2 and nothing is written.
func seedFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("seed")
	path := fs.String("store", "", "the store to seed")
	input := fs.String("input", "", "the seed bundle to import")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" || *input == "" {
		return record.Envelope{}, usagef("seed needs --store <path> and --input <bundle>")
	}

	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "seed"); code != record.ExitOK {
		return env, code
	}
	bundle, err := os.ReadFile(*input)
	if err != nil {
		return record.Envelope{}, usagef("reading %s: %v", *input, err)
	}
	s, err := store.Open(ctx, *path, false)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	if err := s.Seed(ctx, bundle); err != nil {
		return record.Envelope{}, usagef("%v", err)
	}
	return describe(s, "seed")
}

// recoverFace is the physical recovery path: no read-only schema gate may precede
// SQLite's recovery, and no migrations or logical writes are performed here.
func recoverFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("recover")
	path := fs.String("store", "", "the existing store whose rollback journal SQLite should recover")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("recover needs --store <path>")
	}
	s, journal, err := store.Recover(context.Background(), *path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	snap, err := s.Describe(context.Background())
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	r := reportOf(s, snap, "recover")
	r.JournalFound = journal
	if snap.SchemaVersion != store.SchemaVersion {
		return envelope(r), record.ExitIncompatible
	}
	if snap.Integrity != "ok" {
		return envelope(r), record.ExitNegative
	}
	return envelope(r), record.ExitOK
}

// checkFace reports the store's schema, head, counts and integrity, and decides
// whether this binary can work with it. It opens read-only: a check that migrated
// the store it was asked to describe would answer a different question.
func checkFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("check")
	path := fs.String("store", "", "the store to check")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("check needs --store <path>")
	}

	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "check"); code != record.ExitOK {
		return env, code
	}
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()

	snap, err := s.Describe(ctx)
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	r := reportOf(s, snap, "check")
	r.Log = logOf(*path)
	// An intact store is the positive decision; a damaged one is a negative decision
	// rather than an error, because the utility ran and the answer is no.
	if r.Integrity != "ok" {
		return envelope(r), record.ExitNegative
	}
	return envelope(r), record.ExitOK
}

// checkpointFace is the maintenance checkpoint: one checkpoint cycle as a brief owner, so
// that the database file alone holds everything written before it, which is what a tool
// that copies only that file needs. It flushes where only it waits: its checkpoint holds no
// SQLite writer, and of its two small writes only the restart's header flush is one that
// another writer arriving at that moment can wait behind.
//
// It refuses while a drain loop owns the store's checkpoints, for three reasons. The loop
// already checkpoints every minute and when it stops. Two cycles at once defeat each other's
// restart, because each one's pin holds a reader slot the other's restart write needs. And
// a backup, the usual reason to want the database file current, is better made with
// SQLite's `.backup` or `VACUUM INTO`, which copy a consistent snapshot whatever is writing
// (README, "Backing up or copying the store"). It refuses for the second reason while
// another program's close is running its cycle.
//
// With --truncate it shrinks the log file as well (store.TruncateLog): it copies the whole
// log and leaves the file holding one frame, which no restart does. It refuses while any
// other process has the store open, and never waits for one.
//
// A refusal, or a cycle that could not copy everything, is a negative answer: exit 1, with
// the report on stdout and the reason on stderr.
func checkpointFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("checkpoint")
	path := fs.String("store", "", "the store whose write-ahead log is copied into its database file")
	truncate := fs.Bool("truncate", false, "also shrink the log file to one frame; refused while any other process has the store open")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("checkpoint needs --store <path>")
	}
	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "checkpoint"); code != record.ExitOK {
		return env, code
	}
	if _, err := os.Stat(*path); err != nil {
		return record.Envelope{}, openFailure(err)
	}
	var checkpointed store.Checkpointed
	var cycleErr error
	if *truncate {
		checkpointed, cycleErr = store.TruncateLog(ctx, *path)
	} else {
		checkpointed, cycleErr = store.Checkpoint(ctx, *path)
	}
	refused := errors.Is(cycleErr, store.ErrOwnerRunning) || errors.Is(cycleErr, store.ErrStoreInUse)
	if cycleErr != nil && !refused {
		return record.Envelope{}, storeFailure(cycleErr)
	}
	// The report is read after the cycle, through a read-only handle whose close cannot
	// checkpoint, so it describes the store the cycle left.
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	snap, err := s.Describe(ctx)
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	r := reportOf(s, snap, "checkpoint")
	r.Log = logOf(*path)
	switch {
	case errors.Is(cycleErr, store.ErrOwnerRunning):
		fmt.Fprintf(os.Stderr, "tillr-store: checkpoint: a drain loop owns this store's checkpoints and checkpoints it every minute and when it stops, or another program is running a checkpoint cycle now; nothing was checkpointed\n")
		return envelope(r), record.ExitNegative
	case cycleErr != nil:
		fmt.Fprintf(os.Stderr, "tillr-store: checkpoint: %v; nothing was truncated or checkpointed. A truncated log makes the next writer of a program that has the store open flush the new log's header while it holds SQLite's writer, so --truncate runs only when no other process has the store open\n", cycleErr)
		return envelope(r), record.ExitNegative
	}
	r.Checkpoint = &checkpointReport{
		LogFrames: checkpointed.LogFrames, CopiedFrames: checkpointed.CopiedFrames,
		Restarted: checkpointed.Restarted, Busy: checkpointed.Busy, WriterBusy: checkpointed.WriterBusy,
	}
	if *truncate {
		r.Checkpoint.Truncated = &checkpointed.Truncated
		if !checkpointed.Truncated {
			fmt.Fprintf(os.Stderr, "tillr-store: checkpoint: the truncate did not finish: a program opened the store just after the check (busy %t); the log file keeps its size\n", checkpointed.Busy)
			return envelope(r), record.ExitNegative
		}
		return envelope(r), record.ExitOK
	}
	if !checkpointed.Complete() {
		fmt.Fprintf(os.Stderr, "tillr-store: checkpoint: copied %d of %d log frames (busy %t, writer busy %t, pin busy %t); the rest stay in the write-ahead log, so the database file alone is not current\n",
			checkpointed.CopiedFrames, checkpointed.LogFrames, checkpointed.Busy, checkpointed.WriterBusy, checkpointed.PinBusy)
		return envelope(r), record.ExitNegative
	}
	return envelope(r), record.ExitOK
}

// eventsFace writes the events after --since to --output and reports the store they
// came from. --output is required: the record on stdout is the store's report, and a
// second JSON document on the same stream would make the output unparseable.
func eventsFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("events")
	path := fs.String("store", "", "the store to read")
	since := fs.Int64("since", 0, "read events with a seq greater than this")
	output := fs.String("output", "", "the file the events are written to")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" || *output == "" {
		return record.Envelope{}, usagef("events needs --store <path> and --output <file>")
	}
	// --output naming the store would truncate the store it was asked to read.
	if sameFile(*output, *path) {
		return record.Envelope{}, usagef("--output %s is the store it was asked to read", *output)
	}

	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "events"); code != record.ExitOK {
		return env, code
	}
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()

	// The events and the report come from one read transaction, so the report
	// describes the same moment as the file it is written beside.
	snap, err := s.ReadSnapshot(ctx, *since)
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	raw, err := json.Marshal(eventRecords(snap.Events))
	if err != nil {
		return record.Envelope{}, internalf("encoding the events: %v", err)
	}
	if err := writeAtomically(*output, raw); err != nil {
		return record.Envelope{}, internalf("writing %s: %v", *output, err)
	}
	r := reportOf(s, snap, "events")
	count := len(snap.Events)
	r.Since = since
	r.EventCount = &count
	next := *since
	if count > 0 {
		next = snap.Events[count-1].Seq
	}
	r.NextSince = &next
	return envelope(r), record.ExitOK
}

// eventRecord is one event as the events file spells it. The substrate's event.Event
// carries no JSON tags, so marshalling it directly would write Go field names into an
// artifact a caller reads; the file's spelling is this binary's business.
type eventRecord struct {
	Seq        int64           `json:"seq"`
	Kind       string          `json:"kind"`
	ObjectType string          `json:"object_type,omitempty"`
	ObjectID   *string         `json:"object_id,omitempty"`
	Revision   *int64          `json:"revision,omitempty"`
	Payload    json.RawMessage `json:"payload"`
	At         time.Time       `json:"at"`
}

func eventRecords(events []event.Event) []eventRecord {
	out := make([]eventRecord, 0, len(events))
	for _, e := range events {
		out = append(out, eventRecord{
			Seq:        e.Seq,
			Kind:       e.Kind,
			ObjectType: e.ObjectType,
			ObjectID:   e.ObjectID,
			Revision:   e.Revision,
			// The payload is carried verbatim: re-encoding a decoded value would route
			// its numbers through float64 and change them.
			Payload: e.Payload,
			At:      e.At.UTC(),
		})
	}
	return out
}

// charterOf reads the active declaration through the store API used by all
// definition-aware consumers. A missing or unreadable declaration is omitted rather
// than changing the report face's answer.
func charterOf(s *store.Store) string {
	rec, err := definition.ForStore(context.Background(), s)
	if err != nil {
		return ""
	}
	return rec.Name
}

// reportOf builds a store report from snap. The charter is read separately through
// definition.ForStore rather than from snap, so it reflects the active declaration.
func reportOf(s *store.Store, snap store.Snapshot, action string) report {
	charter := charterOf(s)
	return report{
		Action:                  action,
		Charter:                 charter,
		SchemaVersion:           snap.SchemaVersion,
		SupportedRecordVersions: []int{record.SupportedVersion},
		EventHeadSeq:            snap.EventHeadSeq,
		TableCounts:             snap.TableCounts,
		Fixture:                 snap.Fixture,
		Integrity:               snap.Integrity,
	}
}

// describe is the report plus the envelope, for the faces whose record is the report
// and nothing else.
func describe(s *store.Store, action string) (record.Envelope, int) {
	snap, err := s.Describe(context.Background())
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	return envelope(reportOf(s, snap, action)), record.ExitOK
}

// schemaGate is the one place a face decides whether this binary can work with the
// store at path, and every logical face calls it before it does anything. Recovery
// instead acquires SQLite's write lock first, without changing the schema. §5.1 defines exit 3
// as the schema-incompatible answer generally, so a face that skipped the gate would
// answer a question about a store it cannot read: `events` would write a file from it
// and `seed` would write into it.
//
// The report is the answer, so it goes to stdout with the refusal, and the one-line
// reason goes to stderr: a caller that learns neither the store's version nor the
// supported one cannot act on the refusal. A store that does not exist yet is
// compatible by definition -- the face that creates it is the one that gives it a
// schema.
func schemaGate(ctx context.Context, path, action string) (record.Envelope, int) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return record.Envelope{}, record.ExitOK
		}
		return record.Envelope{}, openFailure(err)
	}
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()

	version, err := s.SchemaVersion()
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	if version == store.SchemaVersion {
		return record.Envelope{}, record.ExitOK
	}
	r := report{
		Action:                  action,
		Charter:                 charterOf(s),
		SchemaVersion:           version,
		SupportedRecordVersions: []int{record.SupportedVersion},
		TableCounts:             map[string]int{},
	}
	// A store at version 0 has no tables to describe, so the rest of the report is
	// what the store could answer rather than a second failure.
	if snap, err := s.Describe(ctx); err == nil {
		r.EventHeadSeq = snap.EventHeadSeq
		r.TableCounts = snap.TableCounts
		r.Fixture = snap.Fixture
		r.Integrity = snap.Integrity
	}
	fmt.Fprintf(os.Stderr, "tillr-store: %s: store schema version %d is not the %d this binary supports\n",
		action, version, store.SchemaVersion)
	return envelope(r), record.ExitIncompatible
}

// sameFile reports whether two paths name the same file. It compares the resolved
// paths rather than the strings, because --output ./board.sqlite3 and --store
// board.sqlite3 are the same file and the truncation is the same truncation.
func sameFile(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	if absA == absB {
		return true
	}
	infoA, errA := os.Stat(absA)
	infoB, errB := os.Stat(absB)
	if errA != nil || errB != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
}

// writeAtomically writes the events file through a temp file in the same directory and
// renames it into place, so a caller never reads a half-written log and a failed write
// leaves the previous file intact.
func writeAtomically(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tillr-events-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// envelope wraps a report in the common record envelope.
func envelope(r report) record.Envelope {
	raw, err := json.Marshal(r)
	if err != nil {
		// The payload is a struct this file defines, so an encoding failure is a bug.
		panic(err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "store.report",
		ID:            newID(),
		Producer:      record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt:     time.Now().UTC(),
		Payload:       raw,
	}
}

// newID is this record's opaque identifier. It is random rather than derived from
// the store, because two reports of one store are two records.
func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// faceList is this binary's faces, in the order the usage lines print them. One home,
// so the refusal and the unknown-face line cannot disagree.
const faceList = "init, charter (definition alias), seed, check, recover, checkpoint, compact, adjudicate, inventory, events or trials"

const mainHelp = `tillr-store — create, verify, and inspect a tillr SQLite store

Usage:
  tillr-store <face> [flags]
  tillr-store --version

Daily commands (in task order):
  init        create a store and initialize its schema
  charter     read or replace the store's charter (definition is an alias)
  seed        import a record bundle into a fixture store
  check       verify store invariants and report counts and WAL size
  inventory   summarize store files, tables, and refs read-only
  checkpoint  flush the SQLite WAL into the database file
  events      export raw event envelopes from a cursor

All faces:
  init, charter, definition, seed, check, recover, checkpoint, compact, adjudicate,
  inventory, events, trials

Examples:
  tillr-store init --store .tillr/state.db
  tillr-store check --store .tillr/state.db
  tillr-store events --store .tillr/state.db --since 0 --output events.json

More help:
  Run ` + "`tillr-store <face> --help`" + ` for one face's flags.
  See tools/tillr-store/README.md for state invariants and detailed behavior.
`

// helpExit is what parseFlags answers for a `--help`. A face's flags are the layer-1
// surface (docs/reference/tillr-distribution.md, "Documentation split"), so a help request is an answer
// and not a usage error: run turns this into exit 0, and no face ever sees it.
const helpExit = -1

func newFlagSet(face string) *flag.FlagSet {
	fs := flag.NewFlagSet("tillr-store "+face, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags turns a flag error into the usage exit, with the diagnostic on stderr.
func parseFlags(fs *flag.FlagSet, args []string) int {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return helpExit
		}
		return usagef("%v", err)
	}
	if fs.NArg() > 0 {
		return usagef("unexpected argument %q", fs.Arg(0))
	}
	return record.ExitOK
}

// printHelp writes one face's flags to stdout, under the face's own name: a reader
// learns a flag from the binary and never from a document.
func printHelp(fs *flag.FlagSet) {
	fs.SetOutput(os.Stdout)
	fs.Usage()
}

// usagef is the exit-2 constructor: a usage error or malformed input, with nothing
// written and no record on stdout.
func usagef(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "tillr-store: "+format+"\n", args...)
	return record.ExitUsage
}

// internalf is the exit-5 constructor: a bug, not an outcome.
func internalf(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "tillr-store: "+format+"\n", args...)
	return record.ExitInternal
}

// storeFailure is the exit-3 constructor: the store could not be read or migrated, so
// this binary cannot answer a question about it.
func storeFailure(err error) int {
	fmt.Fprintf(os.Stderr, "tillr-store: %v\n", err)
	return record.ExitIncompatible
}

// openFailure is the exit for a store this process could not open at all. A missing
// store or one it may not read is the caller's mistake about the path, not a schema
// mismatch: exit 3 means "incompatible", and answering it for a typo sends the caller
// looking for a migration that is not the problem.
func openFailure(err error) int {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return usagef("%v", err)
	}
	return storeFailure(err)
}
