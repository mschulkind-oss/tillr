// Command tillr-item creates and reads work items in a named tillr store, and the
// decision, mail-delivery and verdict records that attach to them. It is
// the item utility of the tillr suite: apply writes one item.record, show answers one,
// state moves one item's own state (not its criteria's), the decision and mail nouns
// record and read the two ledgers design §5.1 gives this utility, the verdict
// noun records the one writer a criterion's state moves on, rank changes only an existing item's priority,
// and sync materializes the item blocks of the repository's tracked documents.
// main keeps the flags, the exit codes and the process lifecycle, and the item package
// keeps the schema, the kinds and the record→row mapping.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/handaction"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
	"github.com/mschulkind-oss/tillr/vantage"
)

// parseItemArgs parses a single-item face's arguments, which may carry one <id> before or
// after its flags, and returns the id the face acts on. flagIDs point at the face's id flags
// (--item, or --id and its alias), read after parsing: an empty one is absent, and any set
// one must agree with the positional id. A second positional id, an empty positional id, or
// a positional id that conflicts with a flag id is a usage error.
func parseItemArgs(fs *flag.FlagSet, args []string, flagIDs ...*string) (string, error) {
	var positional []string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional = append(positional, args[0])
		args = args[1:]
	}
	if err := parseFlagsAllowPositional(fs, args); err != nil {
		return "", err
	}
	for i := 0; i < fs.NArg(); i++ {
		positional = append(positional, fs.Arg(i))
	}
	if len(positional) > 1 {
		return "", item.Usagef("takes one positional <id>, before or after the flags, not %d", len(positional))
	}
	resolved := ""
	if len(positional) == 1 {
		resolved = strings.TrimSpace(positional[0])
		if resolved == "" {
			return "", item.Usagef("the positional <id> is empty")
		}
	}
	for _, flagIDFlag := range flagIDs {
		flagID := strings.TrimSpace(*flagIDFlag)
		switch {
		case flagID == "":
		case resolved == "":
			resolved = flagID
		case flagID != resolved:
			return "", item.Usagef("takes one item id: %q and %q disagree", resolved, flagID)
		}
	}
	return resolved, nil
}

// mergeReasonAlias folds a --reason/--why alias into its canonical flag value. Both set with
// different text is a usage error; identical text, or one set, is accepted.
func mergeReasonAlias(face string, canonical, alias *string) error {
	if *canonical != "" && *alias != "" && *canonical != *alias {
		return item.Usagef("%s takes --reason or --why, not both with different text", face)
	}
	if *alias != "" {
		*canonical = *alias
	}
	return nil
}

// Run dispatches one face and prints the record it produced. A face returns its record
// and its exit code together, so the exit is fixed where the outcome is known rather
// than reconstructed here.
func Run(args []string) int {
	if handled, code := tillrItemDiscovery(args, os.Stdout, os.Stderr); handled {
		return code
	}
	if len(args) == 0 {
		return fail(item.Usagef("a face is required: %s", faceList))
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Print(topHelpText)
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
	case "apply":
		env, code = applyFace(rest)
	case "seed":
		return fail(item.Usagef("seed has been retired; use tillr item sync to read items from tracked documents"))
	case "rank":
		env, code = rankFace(rest)
	case "dep":
		env, code = depFace(rest)
	case "schedule":
		env, code = scheduleFace(rest)
	case "wait-question":
		env, code = waitQuestionFace(rest)
	case "wait-condition":
		env, code = waitConditionFace(rest)
	case "answer-condition":
		env, code = answerConditionFace(rest)
	case "triage-condition":
		env, code = triageConditionFace(rest)
	case "sync":
		return syncFace(rest)
	case "stamp-audit":
		return stampAuditFace(rest)
	case "reconcile":
		return reconcileFace(rest)
	case "comments":
		return commentsFace(rest)
	case "comment":
		return commentFace(rest)
	case "judge":
		return judgeFace(rest)
	case "list":
		env, code = listFace(rest)
	case "show":
		env, code = showFace(rest)
	case "state":
		env, code = stateFace(rest)
	case "place":
		env, code = placeFace(rest)
	case "idea":
		env, code = ideaFace(rest)
	case "doc-triage":
		env, code = docTriageFace(rest)
	case "request":
		env, code = requestFace(rest)
	case "edit":
		env, code = editFace(rest)
	case "close", "reopen":
		env, code = lifecycleFace(face, rest)
	case "supersede":
		env, code = supersedeFace(rest)
	case "class":
		env, code = classFace(rest)
	case "decision":
		env, code = decisionFace(rest)
	case "mail":
		env, code = mailFace(rest)
	case "verdict":
		env, code = verdictFace(rest)
	case "amend-call":
		env, code = amendCallFace(rest)
	case "release-deferred":
		env, code = releaseDeferredFace(rest)
	case "outside-work":
		env, code = outsideWorkFace(rest)
	case "export":
		env, code = exportFace(rest)
	case "import":
		env, code = importFace(rest)
	case "compete-select":
		return competeSelectFace(rest)
	default:
		return fail(item.Usagef("unknown face %q: want %s", face, faceList))
	}

	// A face that produced a record prints it whatever its exit code: a rejection is
	// the answer to "may this item be written", not a dropped artifact. A face that
	// could not answer at all returns no record and prints only its diagnostic.
	if env.Kind != "" {
		raw, err := encodeEnvelope(env)
		if err != nil {
			return fail(item.Internalf("encoding the record: %v", err))
		}
		fmt.Println(string(raw))
	}
	return code
}

// applyFace writes one item.record and echoes it as stored.
func applyFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("apply")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", "", "the repository holding config/tillr/deny-list.json and config/tillr/checklists/ (default: parent of .tillr store, else .)")
	input := fs.String("input", "", "the item.record to apply")
	reason := fs.String("reason", "", "why a finished item leaves its state")
	by := fs.String("by", "", "the actor authorizing a finished-state move")
	resolvesVia := fs.String("resolves-via", "", "the item, commit or document resolving the item")
	incidentClass := fs.String("incident-class", "", "incident class recorded on the item.add event when creating an item")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *input == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("apply needs --store <path>, --input <record> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	env, err := readInput(*input, item.RecordKind)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	applyRoot := resolveApplyRoot(*root, *path)
	denyList, err := item.ReadDenyList(applyRoot)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	checklistNames, err := item.ExtractRecordChecklists(env.Payload)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	loadedChecklists, err := item.ReadChecklists(applyRoot, checklistNames)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	// The injected clock is the record's clock: updated_at and the event's timestamp
	// both come from it, so two runs of one input produce the same bytes.
	env.CreatedAt = at.UTC()
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.ApplyWithReceipt(ctx, tx, env, item.MoveReceipt{Reason: *reason, By: *by, ResolvesVia: *resolvesVia, FiledBy: *by, IncidentClass: *incidentClass, IntakeSource: item.IntakeSourceApply, ReserveApplyIntakeSource: true, DenyList: denyList, Checklists: loadedChecklists, Root: applyRoot})
	})
}

func resolveApplyRoot(explicitRoot, storePath string) string {
	if explicitRoot != "" {
		return explicitRoot
	}
	if abs, err := filepath.Abs(storePath); err == nil {
		dir := filepath.Dir(abs)
		if filepath.Base(dir) == ".tillr" {
			return filepath.Dir(dir)
		}
	}
	return "."
}

// rankFace changes one existing item's priority without re-presenting its definition.
func rankFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("rank")
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item whose priority changes (or positional <id>)")
	rank := fs.String("rank", "", "the lexical priority token; empty clears priority")
	before := fs.String("before", "", "place this item immediately before <item> (anchors if <item> is roadmap-backed)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	hasRank := false
	hasBefore := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "rank":
			hasRank = true
		case "before":
			hasBefore = true
		}
	})
	if *path == "" || *id == "" || (!hasRank && !hasBefore) {
		return record.Envelope{}, fail(item.Usagef("rank needs --store <path>, --item <id> (or positional <id>) and either --rank <token> (empty clears priority) or --before <item>"))
	}
	if hasRank && hasBefore {
		return record.Envelope{}, fail(item.Usagef("rank accepts --rank or --before, not both"))
	}
	if hasBefore && *before == "" {
		return record.Envelope{}, fail(item.Usagef("rank --before requires a non-empty target item id"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		if hasBefore {
			return item.SetRankBefore(ctx, tx, *id, *before, at)
		}
		return item.SetRank(ctx, tx, *id, *rank, at)
	})
}

// scheduleFace sets, pushes out, or clears due_at and recur_interval_ms on an existing item.
func scheduleFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("schedule")
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item whose schedule changes (or positional <id>)")
	due := fs.String("due", "", "due instant (RFC 3339 / ISO-8601 or +duration), or empty to clear")
	every := fs.String("every", "", "recurrence interval (e.g. 7d, 36h), or empty to clear")
	by := fs.String("by", "", "the actor authorizing the schedule change (owner or whale)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	var hasDue, hasEvery bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "due":
			hasDue = true
		case "every":
			hasEvery = true
		}
	})
	if *path == "" || *id == "" || (!hasDue && !hasEvery) {
		return record.Envelope{}, fail(item.Usagef("schedule needs --store <path>, --item <id> (or positional <id>), and at least one of --due <when>|\"\" or --every <duration>|\"\""))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	update := item.ScheduleUpdate{
		SetDueAt:           hasDue,
		SetRecurIntervalMs: hasEvery,
	}
	if hasDue && *due != "" {
		ms, err := item.ParseDue(*due, at)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --due: %v", err))
		}
		update.DueAt = &ms
	}
	if hasEvery && *every != "" {
		ms, err := item.ParseScheduleDurationMs(*every)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --every: %v", err))
		}
		update.RecurIntervalMs = &ms
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SetSchedule(ctx, tx, *id, update, *by, at)
	})
}

// depFace adds or removes scheduling edges on an existing item without rewriting other
// fields or changing its rank/place.
func depFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("dep")
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item whose dependencies change (or positional <id>)")
	var add, remove []string
	fs.Func("add", "an item id to add to blocked_by; repeat for each", func(v string) error {
		add = append(add, v)
		return nil
	})
	fs.Func("remove", "an item id to remove from dependencies (blocked_by or legacy after); repeat for each", func(v string) error {
		remove = append(remove, v)
		return nil
	})
	by := fs.String("by", "", "actor linking the waiters (e.g. mechanic); with --add records added_by on an item.dep event")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	if *path == "" || *id == "" || (len(add) == 0 && len(remove) == 0) {
		return record.Envelope{}, fail(item.Usagef("dep needs --store <path>, --item <id> (or positional <id>), and at least one --add <id> or --remove <id>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	env, code := writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SetDepsBy(ctx, tx, *id, add, remove, *by, at)
	})
	if code == record.ExitOK && env.Kind != "" {
		var p struct {
			Warning string `json:"warning"`
		}
		if err := json.Unmarshal(env.Payload, &p); err == nil && p.Warning != "" {
			fmt.Fprintln(os.Stderr, p.Warning)
		}
	}
	return env, code
}

// syncFace reads the item blocks of every tracked Markdown file under <root>/docs/ and writes
// the items they declare through the one record→row mapping. It is the only intake from
// documents (docs/reference/tillr-convergence.md). --dry-run reads the same documents
// and store and prints the same report, writing nothing.
//
// The report is text by default, since a person runs this face to see what their documents
// declare; --json prints the item.sync record instead, which is what the drain reads.
//
// Exit 0: every block was read and written or already matched. Exit 1: at least one block has
// a finding, and the documents without one were still written. Exit 2: usage. Exit 3: the
// store cannot be opened. Exit 4: git could not list the tracked documents.
func syncFace(args []string) int {
	fs := newFlagSet("sync")
	fs.Usage = func() {
		out := fs.Output()
		fmt.Fprintf(out, "Usage: tillr-item sync --store <db> [--root <repo>] [--roadmap <path>]... [flags]\n\n")
		fmt.Fprintf(out, "Mirrors unparked design documents linked from configured roadmaps (and their companion\n")
		fmt.Fprintf(out, "*-plan.md files) into queue items. Keep roadmaps in plain Markdown without HTML comment\n")
		fmt.Fprintf(out, "directives; queue standalone work with `tillr-item request` or `tillr-item idea`.\n\n")
		fmt.Fprintf(out, "Limit the imported roadmaps with --roadmap, or set [sync] roadmaps in .tillr.toml:\n\n")
		fmt.Fprintf(out, "  [sync]\n  roadmaps = [\"docs/roadmap.md\"]\n\n")
		fs.PrintDefaults()
	}
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "the repository root whose tracked docs/**/*.md are read")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: the wall clock)")
	dryRun := fs.Bool("dry-run", false, "read and report, write nothing")
	checkPlan := fs.String("check-plan", "", "validate one companion *-plan.md against its parent design without opening the store")
	trunkRef := fs.String("trunk", "", "deprecated no-op retained for compatibility with --check-plan callers")
	asJSON := fs.Bool("json", false, "print the item.sync record instead of the text report")
	questionsCmd := fs.String("questions-cmd", "", "the program that answers Vantage's index, as one command line (default: "+vantage.IndexCommandName(nil)+")")
	var roadmaps []string
	fs.Func("roadmap", "limit imports to this tracked Markdown roadmap and its unparked direct links (overrides [sync] roadmaps in .tillr.toml); repeat in desired order", func(path string) error {
		roadmaps = append(roadmaps, path)
		return nil
	})
	if err := parseFlagsOptionalStore(fs, args); err != nil {
		return fail(err)
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	if *trunkRef != "" && *checkPlan == "" {
		return fail(item.Usagef("--trunk is only valid with --check-plan"))
	}
	if *checkPlan != "" {
		report, err := item.CheckCompanionPlanWithOptions(*root, *checkPlan, item.CheckPlanOptions{
			TrunkRef: *trunkRef,
		})
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			env, err := item.SyncEnvelope(report, at)
			if err != nil {
				return fail(err)
			}
			raw, err := record.Encode(env)
			if err != nil {
				return fail(item.Internalf("encoding the record: %v", err))
			}
			fmt.Println(string(raw))
		} else {
			fmt.Print(item.SyncText(report, at))
		}
		if len(report.Findings) > 0 {
			return record.ExitNegative
		}
		return record.ExitOK
	}
	if *path == "" {
		return fail(item.Usagef("sync needs --store <path>"))
	}
	docs, selected, err := item.ReadRoadmapDocuments(*root, roadmaps)
	if err != nil {
		return fail(err)
	}
	syncCfg, err := item.ReadSyncSettings(*root)
	if err != nil {
		return fail(item.Externalf("%v", err))
	}
	in := item.SyncInput{Root: *root, Documents: docs, At: at, Partial: len(selected) > 0, Roadmaps: selected, DesignDirs: syncCfg.EffectiveDesignDirs(), QuestionsCmd: strings.Fields(*questionsCmd)}

	ctx := context.Background()
	var report item.SyncReport
	switch _, statErr := os.Stat(*path); {
	case *dryRun && errors.Is(statErr, os.ErrNotExist):
		// A store nobody has created holds no item, so the preview is against an empty one.
		if report, err = item.Sync(ctx, nil, nil, in); err != nil {
			return fail(err)
		}
	case *dryRun:
		s, err := store.OpenRead(ctx, *path)
		if err != nil {
			return fail(openFailure(err))
		}
		defer s.Close()
		var needsIndex bool
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			needsIndex, err = item.NeedsDesignIndex(r, in)
			return err
		}); err != nil {
			return fail(err)
		}
		if needsIndex {
			var idx vantage.VantageIndex
			if len(in.QuestionsCmd) > 0 {
				idx = vantage.ReadVantageIndex(ctx, in.Root, in.QuestionsCmd)
			} else {
				idx = docquestions.ReadTree(in.Root)
			}
			in.Index = &idx
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			report, err = item.Sync(ctx, r, nil, in)
			return err
		}); err != nil {
			return fail(err)
		}
	default:
		s, err := store.Open(ctx, *path, true)
		if err != nil {
			return fail(openFailure(err))
		}
		defer s.Close()
		// Read whether design mirroring needs the external Vantage index in a
		// short ReadTx and run the subprocess outside any SQLite transaction so
		// tillr-item sync never holds the store write lock across vantage-check.
		var needsIndex bool
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			needsIndex, err = item.NeedsDesignIndex(r, in)
			return err
		}); err != nil {
			return fail(err)
		}
		if needsIndex {
			var idx vantage.VantageIndex
			if len(in.QuestionsCmd) > 0 {
				idx = vantage.ReadVantageIndex(ctx, in.Root, in.QuestionsCmd)
			} else {
				idx = docquestions.ReadTree(in.Root)
			}
			in.Index = &idx
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			report, err = item.Sync(ctx, tx.Reader(), tx, in)
			return err
		}); err != nil {
			return fail(err)
		}
	}

	if *asJSON {
		env, err := item.SyncEnvelope(report, at)
		if err != nil {
			return fail(err)
		}
		raw, err := record.Encode(env)
		if err != nil {
			return fail(item.Internalf("encoding the record: %v", err))
		}
		fmt.Println(string(raw))
	} else {
		fmt.Print(item.SyncText(report, at))
	}
	if len(report.Findings) > 0 {
		return record.ExitNegative
	}
	return record.ExitOK
}

// listFace answers item summaries from one read-only store snapshot.
func listFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("list")
	path := fs.String("store", "", "the store to read")
	table := fs.Bool("table", false, "print a readable table instead of an item.list record")
	jsonOutput := fs.Bool("json", false, "print the item.list record (default; accepted for scripts)")
	allItems := fs.Bool("all", false, "include every state (clear --state filters)")
	var states, kinds []string
	fs.Func("state", "keep items in this state; repeat to include multiple states", func(state string) error {
		states = append(states, state)
		return nil
	})
	fs.Func("kind", "keep items of this kind; repeat to include multiple kinds", func(kind string) error {
		kinds = append(kinds, kind)
		return nil
	})
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("list needs --store <path>"))
	}
	if *allItems && len(states) != 0 {
		return record.Envelope{}, fail(item.Usagef("list takes --all or --state, not both"))
	}
	if *allItems {
		states = nil
	}
	if *table && *jsonOutput {
		return record.Envelope{}, fail(item.Usagef("list takes --table or --json, not both"))
	}
	if *table {
		var out string
		_, code := readStore(*path, func(_ context.Context, r *store.Reader) (record.Envelope, error) {
			items, err := item.ListSummariesForKinds(r, states, kinds)
			if err != nil {
				return record.Envelope{}, err
			}
			out = item.FormatListTable(items)
			return record.Envelope{}, nil
		})
		if code != record.ExitOK {
			return record.Envelope{}, code
		}
		fmt.Print(out)
		return record.Envelope{}, record.ExitOK
	}
	return readStore(*path, func(_ context.Context, r *store.Reader) (record.Envelope, error) {
		return item.ListForKinds(r, states, kinds)
	})
}

// showFace answers the stored item.record for one item, with the open questions of the
// design document it points at read from that document.
func showFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("show")
	path := fs.String("store", "", "the store to read")
	id := fs.String("item", "", "the item to show (or positional <id>)")
	root := fs.String("root", ".", "the directory a relative design_doc resolves against")
	questionsCmd := fs.String("questions-cmd", "", "the program that answers Vantage's index, as one command line (default: "+vantage.IndexCommandName(nil)+")")
	asJSON := fs.Bool("json", false, "print the item.record as JSON (default)")
	text := fs.Bool("text", false, "print a human-readable summary instead of the item.record")
	allowMissingDesignDoc := fs.Bool("allow-missing-design-doc", false, "return the stored item.record even if design_doc is absent on disk")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	if *asJSON && *text {
		return record.Envelope{}, fail(item.Usagef("show takes --json or --text, not both"))
	}
	*id = resolvedID
	if *path == "" || *id == "" {
		return record.Envelope{}, fail(item.Usagef("show needs --store <path> and --item <id> (or positional <id>)"))
	}

	ctx := context.Background()
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return record.Envelope{}, fail(openFailure(err))
	}
	defer s.Close()

	var stored record.Envelope
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var qSrc docquestions.QuestionSource
		if cmdFields := strings.Fields(*questionsCmd); len(cmdFields) > 0 {
			qSrc = &vantage.VantageQuestions{Root: *root, Command: cmdFields, Context: ctx}
		} else {
			qSrc = docquestions.NewTreeQuestions(*root)
		}
		var err error
		if *allowMissingDesignDoc {
			stored, err = item.ShowWithQuestionsAllowMissingDesignDoc(r, *id, *root, qSrc)
		} else {
			stored, err = item.ShowWithQuestions(r, *id, *root, qSrc)
		}
		return err
	})
	if err != nil {
		// show writes nothing, so it has no injected clock to stamp a rejection with.
		return rejectionOrFailure(err, time.Now().UTC())
	}
	if *text {
		out, err := item.FormatShowText(stored)
		if err != nil {
			return record.Envelope{}, fail(err)
		}
		fmt.Print(out)
		return record.Envelope{}, record.ExitOK
	}
	return stored, record.ExitOK
}

// stateFace moves one item's own state and echoes the item as stored. It is the writer of
// the item states of docs/reference/tillr-item-states.md, as distinct from the criterion states the
// verdict face moves: an item's state says where its work stands, a criterion's says what a
// judge found, and one face writing both would make a criterion's freeze depend on a
// caller's care.
func stateFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("state")
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item whose state moves (or positional <id>)")
	state := fs.String("state", "", "the state to move it to")
	waiter := fs.String("waiter", "", "blocked waiter: owner, design, plan, or item:<id>")
	reason := fs.String("reason", "", "why the item waits, releases a hold, or enters/leaves a finished state (required for some moves)")
	why := fs.String("why", "", "alias of --reason; both set with different text is a usage error")
	by := fs.String("by", "", "the actor blocking, releasing a hold, or authorizing a finished-state move")
	resolvesVia := fs.String("resolves-via", "", "finished-state evidence: item:<id>, commit:<sha>, or doc:<path>")
	requireVerdicts := fs.Bool("require-verdicts", false, "refuse the move unless every stored criterion has a recorded verdict")
	finishExistingLanding := fs.Bool("finish-existing-landing", false, "finish as landed using an unreverted landing; requires --reason, --by and --resolves-via item:<id> or commit:<sha>; incompatible with --require-verdicts")
	handAction := fs.String("hand-action", "", "the operator hand-action kind, 1 to 7, recorded when --by is operator (default: inferred)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	if err := mergeReasonAlias("state", reason, why); err != nil {
		return record.Envelope{}, fail(err)
	}
	kind, err := handaction.Parse(*handAction)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--hand-action: %v", err))
	}
	if *path == "" || *id == "" || *state == "" {
		return record.Envelope{}, fail(item.Usagef("state needs --store <path>, --item <id> (or positional <id>) and --state <state>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	var flags []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "reason", "by", "resolves-via", "waiter":
			flags = append(flags, f.Name)
		}
	})
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SetStateWithReceipt(ctx, tx, *id, *state, at.UTC(), item.MoveReceipt{
			Reason: *reason, By: *by, ResolvesVia: *resolvesVia, Flags: flags,
			RequireVerdicts: *requireVerdicts, FinishExistingLanding: *finishExistingLanding, HandAction: kind,
		}, item.WaitingOn{Waiter: *waiter, Reason: *reason})
	})
}

// lifecycleFace records an explicit owner disposition with its reason and actor.
func lifecycleFace(verb string, args []string) (record.Envelope, int) {
	fs := newFlagSet(verb)
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item to "+verb+" (or positional <id>)")
	reason := fs.String("reason", "", "why the item is being "+verb+"d")
	why := fs.String("why", "", "alias of --reason; both set with different text is a usage error")
	by := fs.String("by", "", "who requests the transition")
	handAction := fs.String("hand-action", "", "the operator hand-action kind, 1 to 7, recorded when --by is operator (default: inferred)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	if err := mergeReasonAlias(verb, reason, why); err != nil {
		return record.Envelope{}, fail(err)
	}
	kind, err := handaction.Parse(*handAction)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--hand-action: %v", err))
	}
	if *path == "" || *id == "" {
		return record.Envelope{}, fail(item.Usagef("%s needs --store <path> and --item <id> (or positional <id>)", verb))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		if verb == "close" {
			return item.CloseAs(ctx, tx, *id, *reason, *by, at, kind)
		}
		return item.Reopen(ctx, tx, *id, *reason, *by, at)
	})
}

// supersedeFace replaces a frozen criterion's text with standing replacement text and reason.
func supersedeFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("supersede")
	fs.Usage = func() {
		out := fs.Output()
		fmt.Fprintf(out, "Usage: tillr-item supersede --store <db> --item <id> --criterion <cid> --text <text> --reason <text> --by <who>\n\n")
		fmt.Fprintf(out, "This replaces one frozen criterion of an item with new text. It does not retire the item.\n")
		fmt.Fprintf(out, "To retire an item you split or replaced, first move its dependents to the new items, then use\n")
		fmt.Fprintf(out, "tillr-item close, or tillr-item state --state resolved-elsewhere --resolves-via <pointer>.\n\n")
		fs.PrintDefaults()
	}
	path := fs.String("store", "", "the store to write")
	id := fs.String("item", "", "the item whose criterion is superseded (or positional <id>)")
	criterionID := fs.String("criterion", "", "the criterion id to supersede")
	text := fs.String("text", "", "the replacement criterion text")
	reason := fs.String("reason", "", "why the criterion is being superseded")
	why := fs.String("why", "", "alias of --reason; both set with different text is a usage error")
	by := fs.String("by", "", "who requests the supersession")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	if err := mergeReasonAlias("supersede", reason, why); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *id == "" || *criterionID == "" {
		return record.Envelope{}, fail(item.Usagef("supersede needs --store <path>, --item <id> (or positional <id>), and --criterion <cid>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SupersedeCriterion(ctx, tx, *id, *criterionID, *text, *reason, *by, at)
	})
}

// classFace switches a non-terminal item between the ordinary and express lane pools.
func classFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("class")
	path := fs.String("store", "", "the store to write")
	idFlag := fs.String("id", "", "the item whose lane class changes (or positional <id>)")
	itemFlag := fs.String("item", "", "alias for --id (or positional <id>)")
	express := fs.Bool("express", false, "move the item to the express lane pool")
	ordinary := fs.Bool("ordinary", false, "move the item to the ordinary lane pool")
	reason := fs.String("reason", "", "alias of --why")
	why := fs.String("why", "", "why the item's lane class changes (required; --reason is an alias)")
	by := fs.String("by", "owner", "the actor changing the lane class")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	id, err := parseItemArgs(fs, args, idFlag, itemFlag)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	if err := mergeReasonAlias("class", why, reason); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *express == *ordinary {
		return record.Envelope{}, fail(item.Usagef("class needs exactly one of --express or --ordinary"))
	}
	if *path == "" || id == "" || strings.TrimSpace(*why) == "" {
		return record.Envelope{}, fail(item.Usagef("class needs --store <path>, --id <id> (or --item <id>, or positional <id>), --express|--ordinary, and --why <text> (or --reason <text>)"))
	}
	if strings.TrimSpace(*by) == "" {
		return record.Envelope{}, fail(item.Usagef("class needs a non-empty --by <who>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SetClass(ctx, tx, id, *express, *why, *by, at)
	})
}

// decisionFace dispatches the decision noun's four verbs.
func decisionFace(args []string) (record.Envelope, int) {
	if verbHelp("decision", "record, supersede, revoke or list", args) {
		return record.Envelope{}, record.ExitOK
	}
	if len(args) == 0 {
		return record.Envelope{}, fail(item.Usagef("decision needs a verb: record, supersede, revoke or list"))
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "record":
		return decisionRecordFace(rest)
	case "supersede":
		return decisionSupersedeFace(rest)
	case "revoke":
		return decisionRevokeFace(rest)
	case "list":
		return decisionListFace(rest)
	default:
		return record.Envelope{}, fail(item.Usagef("unknown decision verb %q: want record, supersede, revoke or list", verb))
	}
}

// decisionRecordFace writes one decision.
func decisionRecordFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("decision record")
	path := fs.String("store", "", "the store to write")
	input := fs.String("input", "", "the decision.record to write")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *input == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("decision record needs --store <path>, --input <record> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	env, err := readInput(*input, item.DecisionRecordKind)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	env.CreatedAt = at.UTC()
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.RecordDecision(ctx, tx, env)
	})
}

// decisionSupersedeFace writes one decision and marks the one it replaces.
func decisionSupersedeFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("decision supersede")
	path := fs.String("store", "", "the store to write")
	input := fs.String("input", "", "the successor decision.record")
	supersedes := fs.String("decision", "", "the decision this one replaces")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *input == "" || *supersedes == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("decision supersede needs --store <path>, --decision <id>, --input <record> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	env, err := readInput(*input, item.DecisionRecordKind)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	env.CreatedAt = at.UTC()
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SupersedeDecision(ctx, tx, env, *supersedes)
	})
}

// decisionRevokeFace marks one decision revoked.
func decisionRevokeFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("decision revoke")
	path := fs.String("store", "", "the store to write")
	id := fs.String("decision", "", "the decision to revoke")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *id == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("decision revoke needs --store <path>, --decision <id> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.RevokeDecision(ctx, tx, *id, at)
	})
}

// decisionListFace answers the decisions in one status.
func decisionListFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("decision list")
	path := fs.String("store", "", "the store to read")
	status := fs.String("status", "", "the status to list: active, superseded or revoked")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("decision list needs --store <path>"))
	}
	return readStore(*path, func(ctx context.Context, r *store.Reader) (record.Envelope, error) {
		return item.ListDecisions(ctx, r, *status)
	})
}

// mailFace dispatches the mail noun's three verbs.
func mailFace(args []string) (record.Envelope, int) {
	if verbHelp("mail", "send, list or ack", args) {
		return record.Envelope{}, record.ExitOK
	}
	if len(args) == 0 {
		return record.Envelope{}, fail(item.Usagef("mail needs a verb: send, list or ack"))
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "send":
		return mailSendFace(rest)
	case "list":
		return mailListFace(rest)
	case "ack":
		return mailAckFace(rest)
	default:
		return record.Envelope{}, fail(item.Usagef("unknown mail verb %q: want send, list or ack", verb))
	}
}

// mailSendFace records one delivery as intent.
func mailSendFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("mail send")
	path := fs.String("store", "", "the store to write")
	input := fs.String("input", "", "the mail.delivery to record")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *input == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("mail send needs --store <path>, --input <record> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	env, err := readInput(*input, item.MailRecordKind)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	env.CreatedAt = at.UTC()
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.SendMail(ctx, tx, env)
	})
}

// mailListFace answers the deliveries to one target, or every delivery.
func mailListFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("mail list")
	path := fs.String("store", "", "the store to read")
	to := fs.String("to", "", "the target whose deliveries to list")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("mail list needs --store <path>"))
	}
	return readStore(*path, func(ctx context.Context, r *store.Reader) (record.Envelope, error) {
		return item.ListMail(ctx, r, *to)
	})
}

// mailAckFace marks one delivery acknowledged.
func mailAckFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("mail ack")
	path := fs.String("store", "", "the store to write")
	id := fs.String("mail", "", "the delivery to acknowledge")
	by := fs.String("by", "", "the session acknowledging it")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || *id == "" || *by == "" || *now == "" {
		return record.Envelope{}, fail(item.Usagef("mail ack needs --store <path>, --mail <id>, --by <session> and --now <RFC3339>"))
	}
	at, err := time.Parse(time.RFC3339, *now)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.AckMail(ctx, tx, *id, *by, at)
	})
}

// verdictFace dispatches the verdict noun's one verb.
func verdictFace(args []string) (record.Envelope, int) {
	if verbHelp("verdict", "record", args) {
		return record.Envelope{}, record.ExitOK
	}
	if len(args) == 0 {
		return record.Envelope{}, fail(item.Usagef("verdict needs a verb: record"))
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "record":
		return verdictRecordFace(rest)
	default:
		return record.Envelope{}, fail(item.Usagef("unknown verdict verb %q: want record", verb))
	}
}

// verdictRecordFace records one item.verdict, which is the only writer of a criterion's
// state.
func verdictRecordFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("verdict record")
	path := fs.String("store", "", "the store to write")
	input := fs.String("input", "", "the item.verdict to record (mutually exclusive with --item/--criterion/--verdict/--reason)")
	itemID := fs.String("item", "", "the item id (builds the record without --input)")
	criterionID := fs.String("criterion", "", "the criterion id (builds the record without --input)")
	verdict := fs.String("verdict", "", "the verdict: done, not-done, blocked or defective")
	reason := fs.String("reason", "", "why the criterion received this verdict")
	actorKind := fs.String("actor-kind", "", "the actor kind: mechanical, agent or human (default: mechanical without --input)")
	actor := fs.String("actor", "", "the actor issuing the verdict")
	judgedActor := fs.String("judged-actor", "", "the actor whose work the criterion judges (agent verdicts)")
	claimClass := fs.String("claim-class", "", "the criterion claim class (default: the stored criterion's claim class)")
	var evidence []string
	fs.Func("evidence", "an evidence pointer read by this verdict; repeat for each", func(ref string) error {
		evidence = append(evidence, ref)
		return nil
	})
	var landed []string
	fs.Func("landed", "a landed ref for this verdict; repeat for each", func(ref string) error {
		landed = append(landed, ref)
		return nil
	})
	head := fs.String("head", "", "the exact candidate commit SHA (agent verdicts only)")
	workflow := fs.String("workflow", "", "the persisted workflow reference")
	node := fs.String("evaluator-node", "", "the persisted evaluator node")
	digest := fs.String("graph-sha256", "", "SHA-256 of the exact persisted expanded graph")

	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current time)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("verdict record needs --store <path> and either --input <record> or --item, --criterion, --verdict and --reason"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}

	hasInput := *input != ""
	hasFlags := *itemID != "" || *criterionID != "" || *verdict != "" || *reason != "" ||
		*actorKind != "" || *actor != "" || *judgedActor != "" || *claimClass != "" ||
		len(evidence) > 0 || len(landed) > 0
	if hasInput && hasFlags {
		return record.Envelope{}, fail(item.Usagef("verdict record takes either --input <record> or flag fields (--item, --criterion, --verdict, --reason), not both"))
	}
	if !hasInput && !hasFlags {
		return record.Envelope{}, fail(item.Usagef("verdict record needs --store <path> and either --input <record> or --item, --criterion, --verdict and --reason"))
	}

	var env record.Envelope
	var payload map[string]any
	if hasInput {
		var err error
		env, err = readInput(*input, item.VerdictRecordKind)
		if err != nil {
			return record.Envelope{}, fail(err)
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return record.Envelope{}, fail(item.Usagef("reading verdict payload: %v", err))
		}
		if payload == nil {
			return record.Envelope{}, fail(item.Usagef("verdict payload must be a JSON object"))
		}
	} else {
		if *itemID == "" || *criterionID == "" || *verdict == "" || *reason == "" {
			return record.Envelope{}, fail(item.Usagef("verdict record without --input needs --item <id>, --criterion <id>, --verdict <verdict> and --reason <text>"))
		}
		ak := *actorKind
		if ak == "" {
			ak = item.ActorMechanical
		}
		payload = map[string]any{
			"item_id":      *itemID,
			"criterion_id": *criterionID,
			"verdict":      *verdict,
			"reason":       *reason,
			"actor_kind":   ak,
		}
		if *actor != "" {
			payload["actor"] = *actor
		}
		if *judgedActor != "" {
			payload["judged_actor"] = *judgedActor
		}
		if *claimClass != "" {
			payload["claim_class"] = *claimClass
		}
		if len(evidence) > 0 {
			payload["evidence"] = evidence
		}
		if len(landed) > 0 {
			payload["landed"] = landed
		}
		env = record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.VerdictRecordKind,
		}
	}

	for key, value := range map[string]string{"workflow": *workflow, "evaluator_node": *node, "graph_sha256": *digest, "evaluated_head": *head} {
		if value == "" {
			continue
		}
		if prior, ok := payload[key]; ok && prior != "" && prior != value {
			return rejectionOrFailure(item.Rejectionf("evaluator-binding", fmt.Sprint(payload["item_id"]), "--%s differs from verdict payload", strings.ReplaceAll(key, "_", "-")), at)
		}
		payload[key] = value
	}
	if *head != "" {
		tree, err := judgeGitObject(*head + "^{tree}")
		if err != nil {
			return record.Envelope{}, fail(err)
		}
		if prior, ok := payload["evaluated_tree"]; ok && prior != "" && prior != tree {
			return rejectionOrFailure(item.Rejectionf("evaluated-tree", fmt.Sprint(payload["item_id"]), "candidate tree differs from verdict payload"), at)
		}
		payload["evaluated_tree"] = tree
	}

	env.CreatedAt = at.UTC()
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		if !hasInput {
			text, storedClass, err := item.LookupCriterion(ctx, tx.Reader(), *itemID, *criterionID)
			if err != nil {
				return record.Envelope{}, err
			}
			payload["criterion_hash"] = item.CriterionHash(text)
			if payload["claim_class"] == nil || payload["claim_class"] == "" {
				payload["claim_class"] = storedClass
			}
		}
		var err error
		env.Payload, err = json.Marshal(payload)
		if err != nil {
			return record.Envelope{}, item.Internalf("encoding verdict payload: %v", err)
		}
		stored, err := item.RecordVerdict(ctx, tx, env)
		if err != nil {
			return record.Envelope{}, err
		}
		if payload["actor_kind"] == item.ActorAgent {
			candidate, _ := payload["evaluated_head"].(string)
			resolved, err := judgeCommit(candidate)
			if err != nil {
				return record.Envelope{}, err
			}
			if resolved != candidate {
				return record.Envelope{}, item.Rejectionf("evaluated-head", fmt.Sprint(payload["item_id"]), "verdict head is not the exact candidate commit")
			}
			tree, err := judgeGitObject(candidate + "^{tree}")
			if err != nil {
				return record.Envelope{}, err
			}
			if tree != payload["evaluated_tree"] {
				return record.Envelope{}, item.Rejectionf("evaluated-tree", fmt.Sprint(payload["item_id"]), "verdict tree differs from the candidate tree")
			}
		}
		return stored, nil
	})
}

// readInput reads one input record and refuses a kind this face does not consume.
func readInput(path, kind string) (record.Envelope, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return record.Envelope{}, item.Usagef("reading %s: %v", path, err)
	}
	env, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, item.Usagef("%v", err)
	}
	if env.Kind != kind {
		return record.Envelope{}, item.Usagef("this face consumes %s, not %q", kind, env.Kind)
	}
	return env, nil
}

// writeStore opens the store, runs one write face in a transaction and answers its
// record and exit code. The transaction is the face's: a refusal rolls back the rows
// and the event together.
func writeStore(path string, at time.Time, fn func(context.Context, *store.Tx) (record.Envelope, error)) (record.Envelope, int) {
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		return record.Envelope{}, fail(openFailure(err))
	}
	defer s.Close()

	var stored record.Envelope
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		stored, err = fn(ctx, tx)
		return err
	})
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	return stored, record.ExitOK
}

// readStore opens the store read-only and runs one read face.
func readStore(path string, fn func(context.Context, *store.Reader) (record.Envelope, error)) (record.Envelope, int) {
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return record.Envelope{}, fail(openFailure(err))
	}
	defer s.Close()

	var stored record.Envelope
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		stored, err = fn(ctx, r)
		return err
	})
	if err != nil {
		return rejectionOrFailure(err, time.Now().UTC())
	}
	return stored, record.ExitOK
}

// rejectionOrFailure answers a face's error: a rejection is a negative decision and
// carries its record, anything else is a diagnostic and no record.
// encodeEnvelope encodes one record envelope without HTML-escaping angle brackets in
// command placeholders such as "--by <who> --why <reason>".
func encodeEnvelope(env record.Envelope) ([]byte, error) {
	env.CreatedAt = env.CreatedAt.UTC()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func rejectionOrFailure(err error, at time.Time) (record.Envelope, int) {
	rej, ok := item.RejectionOf(err)
	if !ok {
		return record.Envelope{}, fail(err)
	}
	return item.RejectionEnvelope(rej, at), record.ExitNegative
}

// outsideWorkFace dispatches the outside-work noun's three verbs.
func outsideWorkFace(args []string) (record.Envelope, int) {
	if verbHelp("outside-work", "list, file or dismiss", args) {
		return record.Envelope{}, record.ExitOK
	}
	if len(args) == 0 {
		return record.Envelope{}, fail(item.Usagef("outside-work needs a verb: list, file or dismiss"))
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "list":
		return outsideWorkListFace(rest)
	case "file":
		return outsideWorkFileFace(rest)
	case "dismiss":
		return outsideWorkDismissFace(rest)
	default:
		return record.Envelope{}, fail(item.Usagef("unknown outside-work verb %q: want list, file or dismiss", verb))
	}
}

func outsideWorkListFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("outside-work list")
	path := fs.String("store", "", "the store to read")
	pending := fs.Bool("pending", false, "show only pending-triage and held-at-limit reports")
	held := fs.Bool("held", false, "compatibility alias for --pending")
	mode := fs.String("mode", "", "filter by mode: continue or block")
	sourceItem := fs.String("source-item", "", "filter by source item id")
	targetItem := fs.String("target-item", "", "filter by target item id")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("outside-work list needs --store <path>"))
	}
	return readStore(*path, func(ctx context.Context, r *store.Reader) (record.Envelope, error) {
		records, err := item.ListOutsideWork(r, item.OutsideWorkFilter{
			PendingOnly:  *pending || *held,
			HeldOnly:     *held,
			Mode:         *mode,
			SourceItemID: *sourceItem,
			TargetItemID: *targetItem,
		})
		if err != nil {
			return record.Envelope{}, err
		}
		return item.OutsideWorkListEnvelope(records, time.Now().UTC())
	})
}

func outsideWorkFileFace(args []string) (record.Envelope, int) {
	var posID string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		posID = args[0]
		args = args[1:]
	}
	fs := newFlagSet("outside-work file")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", "", "the repository holding config/tillr/deny-list.json (default: parent of .tillr store, else .)")
	idFlag := fs.String("id", "", "the followup_link_id to promote")
	by := fs.String("by", "", "the actor promoting this report")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current UTC time)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	linkID := posID
	if linkID == "" {
		linkID = *idFlag
	}
	if linkID == "" && fs.NArg() > 0 {
		linkID = fs.Arg(0)
	}
	if *path == "" || linkID == "" || *by == "" {
		return record.Envelope{}, fail(item.Usagef("outside-work file needs <followup_link_id>, --store <path> and --by <who>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
	}
	denyList, err := item.ReadDenyList(resolveApplyRoot(*root, *path))
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		res, err := item.PromoteOutsideWork(ctx, tx, item.PromoteOutsideWorkInput{
			FollowupLinkID: linkID,
			By:             *by,
			DenyList:       denyList,
			At:             at,
		})
		if err != nil {
			return record.Envelope{}, err
		}
		return item.OutsideWorkPromoteEnvelope(res, at)
	})
}

func outsideWorkDismissFace(args []string) (record.Envelope, int) {
	var posID string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		posID = args[0]
		args = args[1:]
	}
	fs := newFlagSet("outside-work dismiss")
	path := fs.String("store", "", "the store to write")
	idFlag := fs.String("id", "", "the followup_link_id to dismiss")
	by := fs.String("by", "", "the actor dismissing this report")
	reason := fs.String("reason", "", "why this report is dismissed")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current UTC time)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	linkID := posID
	if linkID == "" {
		linkID = *idFlag
	}
	if linkID == "" && fs.NArg() > 0 {
		linkID = fs.Arg(0)
	}
	if *path == "" || linkID == "" || *by == "" || *reason == "" {
		return record.Envelope{}, fail(item.Usagef("outside-work dismiss needs <followup_link_id>, --store <path>, --by <who> and --reason <text>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		rec, err := item.DismissOutsideWork(ctx, tx, item.DismissOutsideWorkInput{
			FollowupLinkID: linkID,
			By:             *by,
			Reason:         *reason,
			At:             at,
		})
		if err != nil {
			return record.Envelope{}, err
		}
		return item.OutsideWorkDismissEnvelope(rec, at)
	})
}

func editFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("edit")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", "", "the repository holding config/tillr/deny-list.json and workflows (default: parent of .tillr store, else .)")
	var itemIDs []string
	fs.Func("item", "an open item id to edit (repeatable: the same field edits apply to every item, in one transaction)", func(s string) error {
		itemIDs = append(itemIDs, s)
		return nil
	})
	batch := fs.String("batch", "", "JSON array or JSONL file (or - for stdin) of EditItemInput entries")
	by := fs.String("by", "", "the actor authorizing the edit (required)")
	reason := fs.String("reason", "", "why the item is being edited")
	why := fs.String("why", "", "alias of --reason")
	words := fs.String("words", "", "updated request_words text")
	wordsFile := fs.String("words-file", "", "read updated request_words from a file")
	wordsStdin := fs.Bool("words-stdin", false, "read updated request_words from stdin")
	title := fs.String("title", "", "updated one-line title")
	task := fs.String("task", "", "updated task text")
	seat := fs.String("seat", "", "updated seat")
	workflow := fs.String("workflow", "", "updated workflow reference")
	milestone := fs.String("milestone", "", "updated roadmap milestone membership")
	express := fs.Bool("express", false, "updated express flag")
	timeout := fs.Duration("timeout", 0, "wall timeout for this item's write stages, e.g. 3h; the lane lease follows it and it applies from the next attempt; 0 clears it")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current time)")
	var criteria []string
	fs.Func("criterion", "replace non-standard criteria (repeatable)", func(s string) error {
		criteria = append(criteria, s)
		return nil
	})
	var paths []string
	fs.Func("path", "replace declared allowed_paths (repeatable)", func(s string) error {
		paths = append(paths, s)
		return nil
	})
	var sharedPaths []string
	fs.Func("shared-path", "replace shared_paths, the globs this item may change outside its drain's [scope] owns (repeatable)", func(s string) error {
		sharedPaths = append(sharedPaths, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return record.Envelope{}, fail(errHelp)
		}
		return record.Envelope{}, fail(item.Usagef("%v", err))
	}
	if err := storepath.Require(fs); err != nil {
		return record.Envelope{}, fail(item.Usagef("%v", err))
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("edit needs --store <path>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})
	if *why != "" {
		if *reason != "" && *reason != *why {
			return record.Envelope{}, fail(item.Usagef("edit takes --reason or --why, not both with different text"))
		}
		*reason = *why
	}

	editRoot := resolveApplyRoot(*root, *path)
	denyList, err := item.ReadDenyList(editRoot)
	if err != nil {
		return record.Envelope{}, fail(err)
	}

	if *batch != "" {
		if fs.NArg() > 0 {
			return record.Envelope{}, fail(item.Usagef("edit --batch takes no positional arguments"))
		}
		if len(itemIDs) > 0 || setFlags["words"] || *wordsFile != "" || *wordsStdin ||
			setFlags["title"] || setFlags["task"] || setFlags["seat"] || setFlags["workflow"] ||
			setFlags["express"] || setFlags["milestone"] || setFlags["timeout"] || setFlags["criterion"] || setFlags["path"] || setFlags["shared-path"] {
			return record.Envelope{}, fail(item.Usagef("edit --batch cannot be combined with single-item field flags"))
		}
		var raw []byte
		if *batch == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(*batch)
		}
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("reading --batch %s: %v", *batch, err))
		}
		inputs, err := parseBatchEditInputs(raw, *by, *reason, at, denyList)
		if err != nil {
			return record.Envelope{}, fail(err)
		}
		for _, in := range inputs {
			if in.Workflow != nil && *in.Workflow != "" {
				if err := item.RequestWorkflowCheck(editRoot, *in.Workflow); err != nil {
					return rejectionOrFailure(err, at)
				}
			}
		}
		return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
			return item.EditItemsBatch(ctx, tx, inputs)
		})
	}

	var targets []string
	seenTarget := map[string]bool{}
	for _, id := range append(append([]string(nil), itemIDs...), fs.Args()...) {
		id = strings.TrimSpace(id)
		if id == "" || seenTarget[id] {
			continue
		}
		seenTarget[id] = true
		targets = append(targets, id)
	}
	if len(targets) == 0 {
		return record.Envelope{}, fail(item.Usagef("edit needs --item <id> (or positional <id>) or --batch <file>"))
	}
	if strings.TrimSpace(*by) == "" {
		return record.Envelope{}, fail(item.Usagef("edit needs --by <actor>"))
	}

	wordSources := 0
	if setFlags["words"] {
		wordSources++
	}
	if *wordsFile != "" {
		wordSources++
	}
	if *wordsStdin {
		wordSources++
	}
	if wordSources > 1 {
		return record.Envelope{}, fail(item.Usagef("edit takes at most one of --words, --words-file, or --words-stdin"))
	}

	in := item.EditItemInput{
		By:       *by,
		Reason:   *reason,
		At:       at,
		DenyList: denyList,
	}
	if setFlags["words"] {
		w := *words
		in.RequestWords = &w
	} else if *wordsFile != "" {
		b, err := os.ReadFile(*wordsFile)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("reading --words-file %s: %v", *wordsFile, err))
		}
		w := string(b)
		in.RequestWords = &w
	} else if *wordsStdin {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("reading --words-stdin: %v", err))
		}
		w := string(b)
		in.RequestWords = &w
	}
	if setFlags["title"] {
		v := *title
		in.Title = &v
	}
	if setFlags["task"] {
		v := *task
		in.Task = &v
	}
	if setFlags["seat"] {
		v := *seat
		in.Seat = &v
	}
	if setFlags["workflow"] {
		v := *workflow
		in.Workflow = &v
		if v != "" {
			if err := item.RequestWorkflowCheck(editRoot, v); err != nil {
				return rejectionOrFailure(err, at)
			}
		}
	}
	if setFlags["express"] {
		v := *express
		in.Express = &v
	}
	if setFlags["milestone"] {
		v := *milestone
		in.RoadmapMilestone = &v
	}
	if setFlags["timeout"] {
		if *timeout%time.Second != 0 {
			return record.Envelope{}, fail(item.Usagef("--timeout %s must be a whole number of seconds", *timeout))
		}
		v := timeout.Milliseconds()
		in.TimeoutMS = &v
	}
	if setFlags["criterion"] {
		c := append([]string(nil), criteria...)
		in.Criteria = &c
	}
	if setFlags["path"] {
		p := append([]string(nil), paths...)
		in.AllowedPaths = &p
	}
	if setFlags["shared-path"] {
		p := append([]string(nil), sharedPaths...)
		in.SharedPaths = &p
	}

	if len(targets) == 1 {
		in.ItemID = targets[0]
		return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
			return item.EditItem(ctx, tx, in)
		})
	}
	inputs := make([]item.EditItemInput, 0, len(targets))
	for _, id := range targets {
		one := in
		one.ItemID = id
		inputs = append(inputs, one)
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.EditItemsBatch(ctx, tx, inputs)
	})
}

func parseBatchEditInputs(raw []byte, defaultBy, defaultReason string, defaultAt time.Time, denyList item.DenyList) ([]item.EditItemInput, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, item.Usagef("batch input is empty")
	}
	var inputs []item.EditItemInput
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &inputs); err != nil {
			return nil, item.Usagef("parsing JSON batch edit array: %v", err)
		}
	} else {
		for lineNo, line := range strings.Split(string(trimmed), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var in item.EditItemInput
			if err := json.Unmarshal([]byte(line), &in); err != nil {
				return nil, item.Usagef("parsing JSONL batch edit line %d: %v", lineNo+1, err)
			}
			inputs = append(inputs, in)
		}
	}
	for i := range inputs {
		if strings.TrimSpace(inputs[i].By) == "" {
			inputs[i].By = defaultBy
		}
		if strings.TrimSpace(inputs[i].Reason) == "" {
			inputs[i].Reason = defaultReason
		}
		if inputs[i].At.IsZero() && strings.TrimSpace(inputs[i].AtStr) == "" {
			inputs[i].At = defaultAt
		}
		inputs[i].DenyList = denyList
	}
	return inputs, nil
}

const topHelpText = `Usage:
  tillr-item <face> [flags]

Manage work items and their decision, mail, and verdict ledgers.

Daily commands (in task order):
  sync      Import item blocks from tracked documents
  request   File a work request from stdin
  idea      Save rich foreground context for the design seat (happy path for features)
  list      List items in the queue
  show      Show one item record
  place     Move an item in the queue order
  state     Move an item's own state

Examples:
  tillr-item list --store .tillr/state.db
  tillr-item show --store .tillr/state.db --item item-example
  printf 'Fix flaky test\n' | tillr-item request --store .tillr/state.db --root . --title "Fix flaky test"

Run ` + "`tillr-item <face> --help`" + ` for one face's flags, defaults, and arguments.
See tools/tillr-item/README.md for component behavior, invariants, and all faces.
`

// faceList is this binary's faces, in the order the usage lines print them. One home,
// so the refusal and unknown-face line cannot disagree.
const faceList = "apply, rank, dep, schedule, wait-question, wait-condition, answer-condition, triage-condition, sync, stamp-audit, reconcile, comments, comment, list, show, state, place, idea, doc-triage, request, edit, close, reopen, supersede, class, decision, mail, verdict, judge, amend-call, release-deferred, outside-work, export, import or compete-select"

func competeSelectFace(args []string) int {
	fs := newFlagSet("compete-select")
	inputsFile := fs.String("inputs", os.Getenv("TILLR_INPUTS_FILE"), "path to inputs.json (default: TILLR_INPUTS_FILE)")
	outputsDir := fs.String("outputs", os.Getenv("TILLR_OUTPUTS_DIR"), "path to outputs directory (default: TILLR_OUTPUTS_DIR)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if _, _, err := item.RunCompeteSelect(*inputsFile, *outputsDir); err != nil {
		return fail(err)
	}
	return record.ExitOK
}

// errHelp is what parseFlags answers for a `--help`. A face's flags are the layer-1
// surface (docs/reference/tillr-distribution.md, "Documentation split"), so a help request is an answer
// and not a usage error: fail turns it into exit 0 and prints nothing.
var errHelp = errors.New("help requested")

func newFlagSet(face string) *flag.FlagSet {
	fs := flag.NewFlagSet("tillr-item "+face, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags turns a flag error into the usage exit, with the diagnostic on stderr. A
// face that needs a store and got no --store takes the repository's store
// (storepath.Require), and refuses naming the expected path when there is none.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := parseFlagsStore(fs, args, storepath.Require); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return item.Usagef("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// parseFlagsOptionalStore is parseFlags for a face whose store is optional or whose
// --root fallback names the store (sync --check-plan, reconcile, comments): it takes the
// repository's store when there is one and never refuses for a missing store.
func parseFlagsOptionalStore(fs *flag.FlagSet, args []string) error {
	if err := parseFlagsStore(fs, args, storepath.Default); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return item.Usagef("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

func parseFlagsAllowPositional(fs *flag.FlagSet, args []string) error {
	return parseFlagsStore(fs, args, storepath.Require)
}

func parseFlagsStore(fs *flag.FlagSet, args []string, store func(*flag.FlagSet) error) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return errHelp
		}
		return item.Usagef("%v", err)
	}
	if err := store(fs); err != nil {
		return item.Usagef("%v", err)
	}
	return nil
}

func stampAuditFace(args []string) int {
	fs := newFlagSet("stamp-audit")
	root := fs.String("root", ".", "the repository root whose docs/ are read")
	allOpenOQs := fs.Bool("all-open-oqs", false, "stamp all routed open-stage frontmatter-bearing documents with unanswered questions")
	clear := fs.Bool("clear", false, "remove the design-audit frontmatter key from the named documents")
	dryRun := fs.Bool("dry-run", false, "print planned actions without writing files")
	questionsCmd := fs.String("questions-cmd", "", "the program that answers Vantage's index, as one command line (default: "+vantage.IndexCommandName(nil)+")")
	if err := parseFlagsAllowPositional(fs, args); err != nil {
		return fail(err)
	}
	if *allOpenOQs && *clear {
		return fail(item.Usagef("stamp-audit cannot combine --all-open-oqs with --clear"))
	}
	if *allOpenOQs && fs.NArg() > 0 {
		return fail(item.Usagef("stamp-audit cannot combine --all-open-oqs with <doc>..."))
	}
	if !*allOpenOQs && fs.NArg() == 0 {
		return fail(item.Usagef("stamp-audit needs <doc>... or --all-open-oqs"))
	}

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return fail(item.Usagef("resolving --root %q: %v", *root, err))
	}
	resolveDoc := func(arg string) (string, string, error) {
		rel := arg
		if filepath.IsAbs(arg) {
			r, err := filepath.Rel(absRoot, arg)
			if err != nil {
				return "", "", item.Usagef("resolving %q relative to %q: %v", arg, absRoot, err)
			}
			rel = r
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		return rel, filepath.Join(absRoot, filepath.FromSlash(rel)), nil
	}

	type pendingWrite struct {
		relPath  string
		fullPath string
		data     []byte
		mode     os.FileMode
		changed  bool
	}
	var pending []pendingWrite

	switch {
	case *clear:
		for _, arg := range fs.Args() {
			relPath, fullPath, err := resolveDoc(arg)
			if err != nil {
				return fail(err)
			}
			info, err := os.Stat(fullPath)
			if err != nil {
				return fail(item.Usagef("reading %s: %v", relPath, err))
			}
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				return fail(item.Usagef("reading %s: %v", relPath, err))
			}
			cleared, err := vantage.ClearDesignAudit(raw)
			if err != nil {
				return fail(item.Usagef("%s: %v", relPath, err))
			}
			pending = append(pending, pendingWrite{
				relPath:  relPath,
				fullPath: fullPath,
				data:     cleared,
				mode:     info.Mode().Perm(),
				changed:  !bytes.Equal(cleared, raw),
			})
		}
		for _, p := range pending {
			if !p.changed {
				fmt.Printf("unchanged %s\n", p.relPath)
				continue
			}
			if *dryRun {
				fmt.Printf("would clear %s\n", p.relPath)
				continue
			}
			if err := os.WriteFile(p.fullPath, p.data, p.mode); err != nil {
				return fail(item.Internalf("writing %s: %v", p.relPath, err))
			}
			fmt.Printf("cleared %s\n", p.relPath)
		}
		return record.ExitOK

	case *allOpenOQs:
		docs, index, byPath, err := item.RoutedOpenOQDesignDocs(context.Background(), *root, strings.Fields(*questionsCmd))
		if err != nil {
			return fail(err)
		}
		for _, relPath := range docs {
			doc := byPath[relPath]
			fullPath := filepath.Join(absRoot, filepath.FromSlash(relPath))
			info, err := os.Stat(fullPath)
			if err != nil {
				return fail(item.Usagef("reading %s: %v", relPath, err))
			}
			unanswered, err := index.DesignUnansweredQuestions(relPath)
			if err != nil {
				return fail(item.Externalf("index-unreadable: %v", err))
			}
			stamped, err := vantage.StampDesignAudit(relPath, doc.Content, unanswered, "")
			if err != nil {
				return fail(item.Usagef("%s: %v", relPath, err))
			}
			pending = append(pending, pendingWrite{
				relPath:  relPath,
				fullPath: fullPath,
				data:     stamped,
				mode:     info.Mode().Perm(),
				changed:  !bytes.Equal(stamped, doc.Content),
			})
		}

	default:
		var index vantage.VantageIndex
		if fields := strings.Fields(*questionsCmd); len(fields) > 0 {
			index = vantage.ReadVantageIndex(context.Background(), *root, fields)
		} else {
			index = docquestions.ReadTree(*root)
		}
		if _, err := index.StageRole(""); err != nil {
			return fail(item.Externalf("index-unreadable: %v", err))
		}
		for _, arg := range fs.Args() {
			relPath, fullPath, err := resolveDoc(arg)
			if err != nil {
				return fail(err)
			}
			info, err := os.Stat(fullPath)
			if err != nil {
				return fail(item.Usagef("reading %s: %v", relPath, err))
			}
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				return fail(item.Usagef("reading %s: %v", relPath, err))
			}
			unanswered, err := index.DesignUnansweredQuestions(relPath)
			if err != nil {
				return fail(item.Externalf("index-unreadable: %v", err))
			}
			stamped, err := vantage.StampDesignAudit(relPath, raw, unanswered, "")
			if err != nil {
				return fail(item.Usagef("%s: %v", relPath, err))
			}
			pending = append(pending, pendingWrite{
				relPath:  relPath,
				fullPath: fullPath,
				data:     stamped,
				mode:     info.Mode().Perm(),
				changed:  !bytes.Equal(stamped, raw),
			})
		}
	}

	for _, p := range pending {
		if !p.changed {
			fmt.Printf("unchanged %s\n", p.relPath)
			continue
		}
		if *dryRun {
			fmt.Printf("would stamp %s\n", p.relPath)
			continue
		}
		if err := os.WriteFile(p.fullPath, p.data, p.mode); err != nil {
			return fail(item.Internalf("writing %s: %v", p.relPath, err))
		}
		fmt.Printf("stamped %s\n", p.relPath)
	}
	return record.ExitOK
}

// printHelp writes one face's flags to stdout, under the face's own name: a reader
// learns a flag from the binary and never from a document.
func printHelp(fs *flag.FlagSet) {
	fs.SetOutput(os.Stdout)
	fs.Usage()
}

// verbHelp answers `<noun> --help` with the verbs the noun accepts, and reports whether
// it answered. A noun's verbs are its surface, so the request is not a usage error.
func verbHelp(noun, verbs string, args []string) bool {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Printf("tillr-item %s: %s\nRun `tillr-item %s <verb> --help` for one verb's flags.\n", noun, verbs, noun)
		return true
	}
	return false
}

// waitQuestionFace records which design questions an item waits on, as an override of
// what the companion plan recorded. The drain holds the item on those questions alone.
func waitQuestionFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("wait-question")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "the repository root a prose question's document is read from")
	id := fs.String("item", "", "the item whose question waits change (or positional <id>)")
	add := fs.String("add", "", "wait on <doc>#<OQ-id>, or on <doc>#<heading-slug> with --quote")
	drop := fs.String("drop", "", "stop waiting on <doc>#<id-or-heading-slug>")
	none := fs.Bool("none", false, "wait on no question at all (opts a legacy item out of the whole-document hold)")
	quote := fs.String("quote", "", "the prose question an unmarked --add waits on")
	reason := fs.String("reason", "", "why the wait changes (required; --why is an alias)")
	why := fs.String("why", "", "alias of --reason; both set with different text is a usage error")
	by := fs.String("by", "owner", "actor making the change")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	resolvedID, err := parseItemArgs(fs, args, id)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	*id = resolvedID
	if err := mergeReasonAlias("wait-question", reason, why); err != nil {
		return record.Envelope{}, fail(err)
	}
	ops := 0
	c := item.QuestionWaitChange{Reason: *reason, Actor: *by, Root: *root, Quote: *quote}
	if *add != "" {
		ops++
		c.Op, c.Ref = "add", *add
	}
	if *drop != "" {
		ops++
		c.Op, c.Ref = "drop", *drop
	}
	if *none {
		ops++
		c.Op = "none"
	}
	if *path == "" || *id == "" || ops != 1 {
		return record.Envelope{}, fail(item.Usagef("wait-question needs --store <path>, an item (--item <id> or positional <id>), and exactly one of --add <doc>#<id>, --drop <doc>#<id> or --none, with --reason (or --why)"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.WriteQuestionWait(ctx, tx, *id, c, at)
	})
}

// waitConditionFace holds one or more open items on a named outside condition, or drops
// that hold, in one write.
func waitConditionFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("wait-condition")
	path := fs.String("store", "", "the store to write")
	var ids []string
	fs.Func("id", "an item to hold on the condition; repeat for each (or positional <id>, several allowed)", func(id string) error {
		ids = append(ids, id)
		return nil
	})
	condition := fs.String("condition", "", "the outside condition's short name, such as \"models present\"")
	why := fs.String("why", "", "what the item needs from the condition (required to drop; --reason is an alias)")
	reason := fs.String("reason", "", "alias of --why")
	by := fs.String("by", "owner", "actor making the change")
	drop := fs.Bool("drop", false, "stop waiting on the condition instead of starting")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	var leading []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		leading = append(leading, args[0])
		args = args[1:]
	}
	if err := parseFlagsAllowPositional(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	ids = append(append(leading, ids...), fs.Args()...)
	for i, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return record.Envelope{}, fail(item.Usagef("wait-condition takes non-empty item ids"))
		}
		ids[i] = trimmed
	}
	if err := mergeReasonAlias("wait-condition", why, reason); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || len(ids) == 0 || strings.TrimSpace(*condition) == "" {
		return record.Envelope{}, fail(item.Usagef("wait-condition needs --store <path>, at least one item id (--id <item> or positional <id>), and --condition <name>"))
	}
	if *drop && strings.TrimSpace(*why) == "" {
		return record.Envelope{}, fail(item.Usagef("wait-condition --drop needs --why"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		if *drop {
			return item.DropConditionWaits(ctx, tx, ids, item.DropConditionWaitRequest{Condition: *condition, By: *by, Reason: *why, At: at})
		}
		return item.WaitConditions(ctx, tx, ids, item.WaitConditionRequest{Condition: *condition, Reason: *why, Source: item.ConditionSourceHand, By: *by, At: at})
	})
}

// answerConditionFace records the one clearing fact that releases every item waiting on
// a named outside condition.
func answerConditionFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("answer-condition")
	path := fs.String("store", "", "the store to write")
	condition := fs.String("condition", "", "the outside condition's short name")
	by := fs.String("by", "", "who is answering (required)")
	why := fs.String("why", "", "the clearing fact: what changed in the world (required; --reason is an alias)")
	reason := fs.String("reason", "", "alias of --why")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if err := mergeReasonAlias("answer-condition", why, reason); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || strings.TrimSpace(*condition) == "" {
		return record.Envelope{}, fail(item.Usagef("answer-condition needs --store <path>, --condition <name>, --by <who> and --why <fact> (or --reason <fact>)"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.AnswerCondition(ctx, tx, item.AnswerConditionRequest{Condition: *condition, By: *by, Why: *why, At: at})
	})
}

// triageConditionFace settles a condition awaiting triage: it confirms the key, or moves
// every wait on it onto another key. Exactly one of --confirm and --rename-to is required.
func triageConditionFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("triage-condition")
	path := fs.String("store", "", "the store to write")
	condition := fs.String("condition", "", "the pending or escalated condition name to settle")
	confirm := fs.Bool("confirm", false, "confirm the condition as a shared condition")
	renameTo := fs.String("rename-to", "", "move every wait on the condition onto this condition name")
	by := fs.String("by", "", "who is triaging (required)")
	why := fs.String("why", "", "why the condition is distinct, or why it is the same as the target (required)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" || strings.TrimSpace(*condition) == "" || strings.TrimSpace(*by) == "" || strings.TrimSpace(*why) == "" {
		return record.Envelope{}, fail(item.Usagef("triage-condition needs --store <path>, --condition <name>, --by <who>, --why <reason> and one of --confirm or --rename-to <target>"))
	}
	if *confirm == (strings.TrimSpace(*renameTo) != "") {
		return record.Envelope{}, fail(item.Usagef("triage-condition needs exactly one of --confirm or --rename-to <target>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		return item.TriageCondition(ctx, tx, item.TriageConditionRequest{Condition: *condition, RenameTo: *renameTo, By: *by, Why: *why, At: at})
	})
}
