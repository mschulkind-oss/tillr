package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

var stdinIsTerminal = isTerminalFile

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fd := f.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func readRequestBody(stdin *os.File, body string, bodyExplicit bool, bodyFile string, bodyFileExplicit bool, isTTY func(*os.File) bool) ([]byte, error) {
	if bodyExplicit && bodyFileExplicit {
		return nil, item.Usagef("cannot combine --body and --body-file")
	}
	if bodyExplicit {
		return []byte(body), nil
	}
	if bodyFileExplicit {
		if bodyFile == "" {
			return nil, item.Usagef("--body-file requires a non-empty file path")
		}
		if bodyFile == "-" {
			if isTTY != nil && isTTY(stdin) {
				return nil, item.Usagef("refusing to read request body from an interactive terminal: pipe body on stdin, pass --body/--body-file, or redirect </dev/null")
			}
			return io.ReadAll(io.LimitReader(stdin, item.MaxIdeaWords+1))
		}
		f, err := os.Open(bodyFile)
		if err != nil {
			return nil, item.Usagef("open --body-file %q: %v", bodyFile, err)
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, item.MaxIdeaWords+1))
	}
	if isTTY != nil && isTTY(stdin) {
		return nil, item.Usagef("refusing to read request body from an interactive terminal: pipe body on stdin, pass --body/--body-file, or redirect </dev/null")
	}
	return io.ReadAll(io.LimitReader(stdin, item.MaxIdeaWords+1))
}

// requestFace files one request: the words on standard input (or --body / --body-file) become an
// item that runs an existing workflow with no document block.
func runIDOrEnv(v string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("TILLR_RUN_ID"))
}

// envDefaultDependency is TILLR_ITEM_ID when the request should default to depending on it: the
// filer did not pass --independent, did not already name it in --blocked-by, and the variable
// is set. The caller adds it only when the store holds that item (D-IRAS4).
func envDefaultDependency(blockedBy []string, independent bool) string {
	if independent {
		return ""
	}
	envItemID := strings.TrimSpace(os.Getenv("TILLR_ITEM_ID"))
	if envItemID == "" {
		return ""
	}
	for _, id := range blockedBy {
		if strings.TrimSpace(id) == envItemID {
			return ""
		}
	}
	return envItemID
}

// withStoredDefaultDependency adds the default dependency to the explicit ones only when the
// store holds that item, and reports the default it skipped otherwise. It runs inside the
// filing transaction, before the request's input hash is computed (D-IRAS4).
func withStoredDefaultDependency(ctx context.Context, tx *store.Tx, explicit []string, defaultID string) ([]string, bool, error) {
	if defaultID == "" {
		return explicit, false, nil
	}
	exists, err := item.ItemExists(ctx, tx.Reader(), defaultID)
	if err != nil {
		return nil, false, err
	}
	if !exists {
		return explicit, true, nil
	}
	return append(slices.Clone(explicit), defaultID), false, nil
}

// requestWorkflowForSeat is the workflow a request runs when no workflow is named: the
// repository's [workflows.default] entry for the seat, else the built-in default for the seat.
func requestWorkflowForSeat(defaults map[string]string, seat string) string {
	if wf := defaults[seat]; wf != "" {
		return wf
	}
	if wf := item.RequestDefaultWorkflow[seat]; wf != "" {
		return wf
	}
	return item.SingleWorkerWorkflow
}

func requestFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("request")
	fs.Usage = func() {
		out := fs.Output()
		fmt.Fprintf(out, "Usage: tillr item request --store <db> --title <title> [--body <text> | --body-file <path>] [flags]\n\n")
		fmt.Fprintf(out, "Reads the request body from --body, --body-file (use - for standard input), or standard input.\n")
		fmt.Fprintf(out, "When neither --body nor --body-file is given and stdin is an interactive terminal, request\n")
		fmt.Fprintf(out, "refuses immediately instead of waiting on stdin.\n\n")
		fmt.Fprintf(out, "Examples:\n")
		fmt.Fprintf(out, "  printf 'Fix X in tools/tillr-item/...\\n' | tillr item request --store .tillr/state.db --title \"Fix X\"\n")
		fmt.Fprintf(out, "  tillr item request --store .tillr/state.db --title \"Fix X\" --body \"Fix X in tools/tillr-item/...\"\n")
		fmt.Fprintf(out, "  tillr item request --store .tillr/state.db --title \"Fix X\" --body-file request.txt\n")
		fmt.Fprintf(out, "  tillr item request --store .tillr/state.db --title \"Fix X\" <<'EOF'\n")
		fmt.Fprintf(out, "  Details...\n")
		fmt.Fprintf(out, "  EOF\n\n")
		fmt.Fprintf(out, "Two-doors intake standard (Principle Zero):\n")
		fmt.Fprintf(out, "  - Quick/tactical work (bug fixes, test flakes, small doc/config chores,\n")
		fmt.Fprintf(out, "    single-scope operational repairs) stays fast on `tillr item request` (classify -> build).\n")
		fmt.Fprintf(out, "  - Features, new capabilities, UX/subsystem additions, and multi-part work must\n")
		fmt.Fprintf(out, "    enter the roadmap/milestone-backed path (`tillr item idea` -> roadmap milestone +\n")
		fmt.Fprintf(out, "    design/plan doc so clearing .tillr/state.db + `tillr-item sync` recovers them).\n")
		fmt.Fprintf(out, "  - Misfiled feature or multi-package requests are automatically detected and\n")
		fmt.Fprintf(out, "    promoted onto the roadmap-backed design path.\n\n")
		fs.PrintDefaults()
	}
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "the repository holding config/tillr/workflows")
	title := fs.String("title", "", "the item's one-line title")
	body := fs.String("body", "", "request body text (avoids reading standard input)")
	bodyFile := fs.String("body-file", "", "path to a file containing the request body (use - for standard input)")
	milestone := fs.String("milestone", "", "roadmap milestone membership for this item")
	seat := fs.String("seat", "", "optional override of the item's seat (default build); requests run the [workflows.default] entry for the seat or single-worker@v1")
	var paths, sharedPaths, checklists, criteria, blockedBy, alerts, topics []string
	fs.Func("path", "deprecated and ignored: items no longer use an allow-list", func(p string) error {
		paths = append(paths, p)
		return nil
	})
	fs.Func("shared-path", "a repo-relative glob this item may change outside its drain's [scope] owns (repeatable)", func(p string) error {
		sharedPaths = append(sharedPaths, p)
		return nil
	})
	fs.Func("checklist", "a tracked checklist under config/tillr/checklists/<name>.json; repeat for each", func(name string) error {
		checklists = append(checklists, name)
		return nil
	})
	fs.Func("criterion", "an extra criterion, judged with the fixed four; repeat for each (at most four)", func(c string) error {
		criteria = append(criteria, c)
		return nil
	})
	fs.Func("blocked-by", "an item id this request waits on; repeat for each", func(id string) error {
		blockedBy = append(blockedBy, id)
		return nil
	})
	var externalRefs []string
	fs.Func("external-ref", "an external ticket <bridge>:<id> to link the item to as an inbound link; repeat for each", func(ref string) error {
		externalRefs = append(externalRefs, ref)
		return nil
	})
	independent := fs.Bool("independent", false, "do not default --blocked-by to TILLR_ITEM_ID when filed from inside a running lane")
	var waitConditions []string
	fs.Func("wait-condition", "an outside condition name this request waits on from filing; repeat for each", func(c string) error {
		waitConditions = append(waitConditions, c)
		return nil
	})
	conditionWhy := fs.String("condition-why", "", "why the request waits on its --wait-condition names")
	fs.Func("alert", "an alert id to link to this request; repeat for each", func(id string) error {
		alerts = append(alerts, id)
		return nil
	})
	fs.Func("topic", "a topic tag stored with the request; repeat for each", func(t string) error {
		topics = append(topics, t)
		return nil
	})
	to := fs.String("to", "", "first or last (default last when no other destination is given)")
	before := fs.String("before", "", "place before this item")
	after := fs.String("after", "", "place after this item")
	express := fs.Bool("express", false, "use express lanes for exceptional repairs only")
	ordinary := fs.Bool("ordinary", false, "file for the ordinary lanes (the default; accepted for compatibility)")
	exclusive := fs.Bool("exclusive", false, "run solo when no other ordinary agent, candidate gate, base replay or trunk proof is running")
	trunkRepair := fs.Bool("trunk-repair", false, "file as a trunk-repair task (forbids trunk obstacles and omits the unproved-base warning)")
	by := fs.String("by", "owner", "actor filing the request")
	filedBy := fs.String("filed-by", "", "provenance actor filing the request (e.g. tillr-triage); defaults to --by")
	dedupKey := fs.String("dedup-key", "", "idempotence key (<rule_id>:<cause_key>) to deduplicate open requests for one cause")
	incidentClass := fs.String("incident-class", "", "incident class recorded on the item.add event when creating an item")
	mechanicRunID := fs.String("mechanic-run-id", "", "mechanic run counted against the per-run cap of 8 new items with --filed-by mechanic (default: TILLR_RUN_ID)")
	via := fs.String("via", "cli", "face filing the request")
	due := fs.String("due", "", "due instant (RFC 3339 / ISO-8601 or relative +duration such as +7d)")
	every := fs.String("every", "", "recurrence interval (e.g. 7d, 36h)")
	now := fs.String("now", "", "injected RFC 3339 clock")
	var questionSet bool
	fs.Func("question", "not supported here; use `tillr item comment`", func(string) error {
		questionSet = true
		return nil
	})
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if questionSet {
		return record.Envelope{}, fail(item.Usagef("tillr item request does not accept --question; use `tillr item comment` to relay owner comments or question rulings"))
	}
	if err := item.ValidateRequestLaneFlags(*express, *ordinary, *exclusive); err != nil {
		return record.Envelope{}, fail(err)
	}
	byExplicit := false
	bodyExplicit := false
	bodyFileExplicit := false
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "by":
			byExplicit = true
		case "body":
			bodyExplicit = true
		case "body-file":
			bodyFileExplicit = true
		}
	})
	actor := *by
	if *filedBy != "" && !byExplicit {
		actor = *filedBy
	}
	dest := item.Destination{To: *to, Before: *before, After: *after}
	if dest == (item.Destination{}) {
		dest.To = "last"
	}
	if *path == "" || !dest.Valid() || fs.NArg() != 0 {
		return record.Envelope{}, fail(item.Usagef("request needs --store, --title, and at most one of --to first|last, --before <item>, --after <item>; pass --body, --body-file, or pipe the body on standard input"))
	}
	at := time.Now()
	if *now != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, *now); err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --now: %v", err))
		}
	}
	var dueAt *int64
	if *due != "" {
		ms, err := item.ParseDue(*due, at)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --due: %v", err))
		}
		dueAt = &ms
	}
	var recurMs *int64
	if *every != "" {
		ms, err := item.ParseScheduleDurationMs(*every)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --every: %v", err))
		}
		recurMs = &ms
	}
	words, err := readRequestBody(os.Stdin, *body, bodyExplicit, *bodyFile, bodyFileExplicit, stdinIsTerminal)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	// Every file this face reads is read here, before the write transaction opens.
	denyList, err := item.ReadDenyList(*root)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	if err := denyList.CheckPaths("", paths); err != nil {
		return rejectionOrFailure(err, at)
	}
	if len(paths) > 0 {
		fmt.Fprintln(os.Stderr, "notice: --path is deprecated and ignored; items no longer carry a list of allowed paths")
	}
	loadedChecklists, err := item.ReadChecklists(*root, checklists)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	refs, err := item.ParseExternalRefs(externalRefs)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	envDefault := envDefaultDependency(blockedBy, *independent)
	topics, err = item.NormalizeTopics(topics)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	filing := item.RequestFiling{Words: words, Title: *title, Seat: *seat, RoadmapMilestone: *milestone, SeatExplicit: *seat != "", Paths: paths, SharedPaths: sharedPaths, DenyList: denyList, Checklists: loadedChecklists, Criteria: criteria, BlockedBy: blockedBy, Alerts: alerts, Topics: topics, WaitConditions: waitConditions, ConditionReason: *conditionWhy, FiledBy: *filedBy, DedupKey: *dedupKey, IncidentClass: *incidentClass, MechanicRunID: runIDOrEnv(*mechanicRunID), Express: *express, Ordinary: *ordinary, Exclusive: *exclusive, TrunkRepair: *trunkRepair, DueAt: dueAt, RecurIntervalMs: recurMs, Destination: dest, At: at, By: actor, Via: *via}
	if filing.Seat == "" {
		filing.Seat = "build"
	}
	config, err := settings.Read(*root)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("%v", err))
	}
	abs, err := filepath.Abs(*path)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	if _, err := os.Stat(abs); err != nil {
		return record.Envelope{}, fail(openFailure(err))
	}
	ctx := context.Background()
	if wf := config.WorkflowDefaults[filing.Seat]; wf != "" {
		filing.Workflow = wf
		if err := item.RequestWorkflowCheck(*root, filing.Workflow); err != nil {
			return rejectionOrFailure(err, at)
		}
	} else {
		var def definition.Definition
		if r, openErr := store.OpenRead(ctx, abs); openErr == nil {
			_ = r.ReadTx(ctx, func(tx *store.Reader) error {
				if rec, err := definition.ForReader(tx); err == nil {
					def = rec.Parsed
				}
				return nil
			})
			r.Close()
		}
		if def.Completes == "hook" {
			charterWF, ok := item.ResolveCharterDefaultWorkflow(*root, def.Name)
			if !ok {
				return rejectionOrFailure(item.Rejectionf("charter-workflow-required", "", "store uses non-landing charter %q (completes: hook) with no [workflows.default] for seat %q; configure [workflows.default] in .tillr.toml", def.Name, filing.Seat), at)
			}
			filing.Workflow = charterWF
		} else {
			filing.Workflow = requestWorkflowForSeat(config.WorkflowDefaults, filing.Seat)
			if err := item.RequestWorkflowCheck(*root, filing.Workflow); err != nil {
				return rejectionOrFailure(err, at)
			}
		}
	}
	promoteAtFiling := false
	if config.Intake.Dir != "" && len(config.Intake.Paths) > 0 && !filing.SeatExplicit && !filing.TrunkRepair {
		filedByOrBy := strings.TrimSpace(filing.FiledBy)
		if filedByOrBy == "" {
			filedByOrBy = strings.TrimSpace(filing.By)
		}
		promoteAtFiling, _ = itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
			Title:        filing.Title,
			Seat:         filing.Seat,
			Workflow:     filing.Workflow,
			IntakeSource: item.IntakeSourceRequest,
			TrunkRepair:  filing.TrunkRepair,
			FiledBy:      filedByOrBy,
			WritePaths:   filing.Paths,
		})
		if promoteAtFiling {
			filing.Seat = "design"
			filing.Category = itemmeta.CategoryFeature
			filing.Workflow = requestWorkflowForSeat(config.WorkflowDefaults, filing.Seat)
			if err := item.RequestWorkflowCheck(*root, filing.Workflow); err != nil {
				return rejectionOrFailure(err, at)
			}
		}
	}
	if !promoteAtFiling && filing.Seat == "build" && !filing.SeatExplicit && !filing.TrunkRepair && requestsDocsDesignEdit(string(filing.Words)) {
		filing.Seat = "design"
		filing.Workflow = requestWorkflowForSeat(config.WorkflowDefaults, filing.Seat)
		if err := item.RequestWorkflowCheck(*root, filing.Workflow); err != nil {
			return rejectionOrFailure(err, at)
		}
	}
	// Only a request that names alerts looks at the sidecar: an unrelated request never opens it.
	sidecar := len(filing.Alerts) > 0 && watch.HasSidecar(abs)
	if sidecar {
		// With a sidecar, every alert is checked in watch.db before any write; a missing
		// id refuses the request with nothing written.
		filing.AlertsInSidecar = true
		missing, err := watch.SidecarAlertsMissing(ctx, abs, filing.Alerts)
		if err != nil {
			return record.Envelope{}, fail(err)
		}
		if len(missing) > 0 {
			return rejectionOrFailure(item.Rejectionf("alert-not-found", missing[0], "no alert %q in this store", missing[0]), at)
		}
	}
	s, err := store.Open(ctx, abs, true)
	if err != nil {
		if store.IsBusy(err) {
			return rejectionOrFailure(item.Rejectionf("store-busy", "", "the store's writer lock did not become available; no request was filed"), at)
		}
		return record.Envelope{}, fail(openFailure(err))
	}
	defer s.Close()
	var result record.Envelope
	skippedDefault := false
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		f := filing
		var err error
		f.BlockedBy, skippedDefault, err = withStoredDefaultDependency(ctx, tx, filing.BlockedBy, envDefault)
		if err != nil {
			return err
		}
		result, err = item.FileRequest(ctx, tx, f)
		if err != nil {
			return err
		}
		itemID, err := item.ItemIDOf(result)
		if err != nil {
			return err
		}
		return item.LinkExternalRefs(tx, itemID, refs, at)
	}); err != nil {
		if store.IsBusy(err) {
			return rejectionOrFailure(item.Rejectionf("store-busy", "", "the store's writer lock did not become available; no request was filed"), at)
		}
		return rejectionOrFailure(err, at)
	}
	if skippedDefault {
		// Printed only after the filing commits, so a refused or failed filing never claims a skip.
		fmt.Fprintf(os.Stderr, "notice: TILLR_ITEM_ID=%s names no stored item, so the request files without that dependency\n", envDefault)
	}
	if sidecar && len(filing.Alerts) > 0 {
		var answer struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(result.Payload, &answer); err != nil {
			return record.Envelope{}, fail(err)
		}
		if err := watch.LinkRequestAlerts(ctx, abs, answer.ItemID, actor, filing.Alerts, at); err != nil {
			return record.Envelope{}, fail(item.Externalf("filed item %s but could not link alerts %s to it (%v); re-run the same command to link them", answer.ItemID, strings.Join(filing.Alerts, ", "), err))
		}
	}
	if promoteAtFiling {
		fmt.Fprintf(os.Stderr, "notice: principle-zero: feature request promoted to roadmap-backed design path (%s)\n", result.ID)
	}
	return result, record.ExitOK
}

// requestsDocsDesignEdit reports whether a request's words explicitly ask to edit
// a design document under docs/design/, which belongs on the design seat rather than build.
func requestsDocsDesignEdit(words string) bool {
	lower := strings.ToLower(words)
	if !strings.Contains(lower, "docs/design/") || !strings.Contains(lower, ".md") {
		return false
	}
	for _, verb := range []string{"edit ", "update ", "write ", "create ", "add ", "reconcile ", "revise ", "amend ", "graduate ", "modify "} {
		if strings.Contains(lower, verb) {
			return true
		}
	}
	return false
}
