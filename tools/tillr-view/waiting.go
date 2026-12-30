package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/quota"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-drain/spend"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// waitingRow is shared by the terminal and HTTP faces. Since is an absolute UTC
// time, or the explicit absence of a decision; it is not the item's update time.
type waitingRow struct {
	PilotPressure      *faults.PilotPressure `json:"pilot_pressure,omitempty"`
	EpisodeID          string                `json:"episode_id,omitempty"`
	EpisodeOutcome     string                `json:"episode_outcome,omitempty"`
	OwnerBlocking      *bool                 `json:"owner_blocking,omitempty"`
	OwnerDeliveryState string                `json:"owner_delivery_state,omitempty"`

	Alarm            *alarms.Alarm `json:"alarm,omitempty"`
	backendReset     time.Time
	Quota            *quota.QuotaStatus     `json:"quota,omitempty"`
	GraphChanges     []string               `json:"graph_changes,omitempty"`
	Place            int                    `json:"place,omitempty"`
	Title            string                 `json:"title,omitempty"`
	ItemID           string                 `json:"item_id"`
	Kind             string                 `json:"kind,omitempty"`
	FiledBy          string                 `json:"filed_by,omitempty"`
	RequestWords     string                 `json:"request_words,omitempty"`
	CitedDecisions   []waitingCitedDecision `json:"cited_decisions,omitempty"`
	ConflictRunID    string                 `json:"conflict_run_id,omitempty"`
	ConflictEvidence string                 `json:"conflict_evidence,omitempty"`
	RunID            string                 `json:"run_id,omitempty"`
	Backend          string                 `json:"backend,omitempty"`
	LaneID           string                 `json:"lane_id,omitempty"`
	Document         string                 `json:"document"`
	// Observation identifies a repository condition, never an item or design document.
	Observation    string `json:"observation,omitempty"`
	Class          string `json:"class"`
	Position       string `json:"position,omitempty"`
	Where          string `json:"where"`
	Why            string `json:"why"`
	HumanPhrase    string `json:"human_phrase,omitempty"`
	Mover          string `json:"mover"`
	UnblockCommand string `json:"unblock_command,omitempty"`
	// Cause is a post-run hold's cause statement (stage and normalized error); CauseNote
	// says so when such a hold was recorded without one.
	Cause       *waitingCause   `json:"cause,omitempty"`
	CauseNote   string          `json:"cause_note,omitempty"`
	Since       string          `json:"since"`
	Waited      string          `json:"waited"`
	ClassSource string          `json:"class_source"`
	LaneStatus  string          `json:"lane_status,omitempty"`
	LaneReason  string          `json:"lane_reason,omitempty"`
	SplitParent *whySplitParent `json:"split_parent,omitempty"`
	SplitPart   *whySplitPart   `json:"split_part,omitempty"`
	// QuestionRefs are the open questions a question-held companion task waits on, each with
	// its title and the planner's dependency reason (docs/reference/tillr-per-step-question-holds.md
	// Section 4.1). Rollup is the landed / draining / waiting count on a design's own item.
	QuestionRefs         []rollup.Question         `json:"question_refs,omitempty"`
	BlockedOn            []rollup.BlockerDetail    `json:"blocked_on,omitempty"`
	ConditionWaits       []conditionWaitRef        `json:"condition_waits,omitempty"`
	CyclePath            []string                  `json:"cycle_path,omitempty"`
	MissingTarget        string                    `json:"missing_target,omitempty"`
	DependencyNotices    []rollup.DependencyNotice `json:"dependency_notices,omitempty"`
	Rollup               *rollup.Design            `json:"rollup,omitempty"`
	ReadyStepHold        *readyStepHoldView        `json:"ready_step_hold,omitempty"`
	ReadyStepTransitions []readyStepTransitionView `json:"ready_step_transitions,omitempty"`
	OwedProofs           []owedProof               `json:"owed_proofs,omitempty"`
	LiveProofFlags       []liveProofFlag           `json:"live_proof_flags,omitempty"`
}

type conditionWaitRef struct {
	ConditionKey string `json:"condition_key"`
	Label        string `json:"label"`
	Source       string `json:"source"`
	HeldRunID    string `json:"held_run_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type conditionWaiter struct {
	Place     int    `json:"place,omitempty"`
	ItemID    string `json:"item_id"`
	Document  string `json:"document,omitempty"`
	Source    string `json:"source"`
	HeldRunID string `json:"held_run_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type conditionHoldGroup struct {
	ConditionKey    string            `json:"condition_key"`
	Label           string            `json:"label"`
	HoldReason      string            `json:"hold_reason"`
	Class           string            `json:"class"`
	Mover           string            `json:"mover"`
	ProbeConfigured bool              `json:"probe_configured"`
	LastProbeStatus string            `json:"last_probe_status,omitempty"`
	LastProbeAt     string            `json:"last_probe_at,omitempty"`
	LastProbeDetail string            `json:"last_probe_detail,omitempty"`
	NextProbeAt     string            `json:"next_probe_at,omitempty"`
	ClearCommand    string            `json:"clear_command"`
	Items           []conditionWaiter `json:"items"`
}

// waitingRule is the view's copy of a holdrules.Rule. The rules themselves live in
// tillr-drain/holdrules, beside the reasons they describe: adding a hold reason means
// adding its row there, and the drain module's own tests fail until it exists. This
// file keeps only the presentation of a resolved rule.
type waitingRule struct{ class, where, mover, humanPhrase string }

func waitingRuleFor(reason string) waitingRule {
	rule := holdrules.For(reason)
	return waitingRule{rule.Class, rule.Where, rule.Mover, rule.HumanPhrase}
}

func waitingFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("waiting")
	path := fs.String("store", "", "the store to read (required)")
	asJSON := fs.Bool("json", false, "print the waiting rows as JSON instead of a table")
	history := fs.Bool("history", false, "read recorded decisions instead of the current planner (also supports older stores); the planner is asked only for the cutoff split while a milestone cutoff is active")
	policyRef := fs.String("policy", "", "the loop's policy file; absent means no-policy")
	lanesArg := fs.String("lanes", "", "comma-separated lanes offered by the loop (default: all store lanes)")
	root := fs.String("root", ".", "the directory a relative design_doc resolves against")
	questionsCmd := fs.String("questions-cmd", "", questionsCmdHelp)
	plannerFlag := fs.String("tillr-drain", "", "the tillr-drain whose `why` answers (default: the one beside this executable, then PATH); it must be this program's build")
	byRoadmap := fs.Bool("by-roadmap", false, "group designs by the mirrored roadmap's order with each design's landed / draining / waiting roll-up and exact question holds")
	nowFlag := fs.String("now", "", "the clock quota windows and lease times are measured against, RFC 3339 (default: now)")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("waiting needs --store <path>")
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return record.Envelope{}, usagef("--now %q is not an RFC 3339 timestamp: %v", *nowFlag, err)
		}
		now = parsed.UTC()
	}
	ctx := context.Background()
	var questions vantage.QuestionSource
	if cmdFields := commandFields(*questionsCmd); len(cmdFields) > 0 {
		questions = &vantage.VantageQuestions{Root: *root, Command: cmdFields, Context: ctx}
	} else {
		questions = docquestions.NewTreeQuestions(*root)
	}
	if *byRoadmap {
		if err := byRoadmapFace(os.Stdout, *path, *root, questions, *asJSON); err != nil {
			return record.Envelope{}, exitFor(err)
		}
		return record.Envelope{}, record.ExitOK
	}
	var rows []waitingRow
	var active []alarms.Alarm
	var conditions []conditionHoldGroup
	var split *cutoffSplit
	var splitFault string
	var err error
	if *history {
		rows, err = readWaitingAt(ctx, *path, questions, now)
		if err == nil {
			split, splitFault = historyCutoffSplit(ctx, *path, func() (json.RawMessage, []waitingRow, error) {
				return cutoffPlannerAsk(ctx, *plannerFlag, buildInfo("none"), *path, *root, *policyRef, *lanesArg, *nowFlag, commandFields(*questionsCmd), nil)
			})
		}
	} else {
		var raw json.RawMessage
		raw, rows, err = askPlannerAt(ctx, *plannerFlag, buildInfo("none"), *path, *root, *policyRef, *lanesArg, *nowFlag, commandFields(*questionsCmd), nil)
		if err == nil {
			var answer struct {
				Alarms     []alarms.Alarm       `json:"alarms"`
				Conditions []conditionHoldGroup `json:"conditions"`
			}
			err = json.Unmarshal(raw, &answer)
			active = answer.Alarms
			conditions = answer.Conditions
			split = cutoffSplitOf(raw)
		}
	}
	if err == nil && !*history {
		s, e := store.OpenRead(ctx, *path)
		if e != nil {
			err = e
		} else {
			err = s.ReadTx(ctx, func(r *store.Reader) error {
				if e := decorateWaitingTitles(r, rows); e != nil {
					return e
				}
				quotas, e := waitingBackendQuotasWithRoot(r, now, *root)
				if e != nil {
					return e
				}
				rows = mergeQuotaWaiting(rows, quotas)
				rollups, e := readQuestionRollups(r, questions)
				if e != nil {
					return e
				}
				decorateWaitingRollups(rows, rollups)
				rows, e = appendPilotPressureWaiting(r, rows)
				if e != nil {
					return e
				}

				if e := attachWaitingDependencyNotices(r, rows); e != nil {
					return e
				}
				extra, e := waitingCommentIntake(r)
				if e != nil {
					return e
				}
				rows = append(rows, extra...)
				lanes, e := waitingLaneConditions(r)
				rows = append(rows, lanes...)
				if e != nil {
					return e
				}
				moves, e := waitingPatchMoves(r, *path)
				if e != nil {
					return e
				}
				rows = append(rows, moves...)
				if e := addGraphRevisionHistory(r, rows); e != nil {
					return e
				}
				rows, e = enrichWaitingLiveProofs(r, rows, *root, now)
				if e != nil {
					return e
				}
				normalizeWaitingRefusalRows(r, rows)
				return nil
			})
			s.Close()
		}
	}
	if err == nil {
		rows, err = policyWaitingRows(*root, rows)
	}
	if err == nil {
		rows, err = heavyWaitingRows(ctx, *root, *path, rows)
	}
	if err != nil {
		var mismatch schemaMismatch
		if errors.As(err, &mismatch) {
			fmt.Fprintf(os.Stderr, "tillr-view: %v\n", err)
			return record.Envelope{}, record.ExitIncompatible
		}
		return record.Envelope{}, exitFor(err)
	}
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return record.Envelope{}, exitFor(err)
	}
	declared, err := definition.ForStore(ctx, s)
	var quietState waitingQuietState
	if err == nil {
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			if *history {
				active, err = readAlarms(r, *root, *policyRef, now)
				if err != nil {
					return err
				}
			}
			loopSession, loopActive, _, _, loopErr := readLoopSessionState(r, now)
			if loopErr != nil {
				return loopErr
			}
			rows = appendRepeatedStopWaiting(waitingLoopDir(*path, *root), loopActive, loopSession, now, rows)
			quietState = readWaitingQuietState(r, questions, !hasActiveOrOwnerRows(rows))
			return nil
		})
	}
	s.Close()
	if err != nil {
		return record.Envelope{}, exitFor(err)
	}
	for i := range rows {
		normalizeWaitingMover(&rows[i])
	}
	sortWaitingDocuments(rows)
	if *asJSON {
		err = encodeWaitingJSON(os.Stdout, split, splitFault, alarmWaitingRows(active, rows))
	} else {
		window, readErr := spend.Read(ctx, *path, now)
		if readErr != nil {
			return record.Envelope{}, exitFor(readErr)
		}
		err = alarms.Print(os.Stdout, active)
		if err == nil {
			err = writeCutoffSplitText(os.Stdout, split, splitFault)
		}
		if err == nil {
			_, err = fmt.Fprintf(os.Stdout, "definition: %s\n%s\n", declared.Name, window)
		}
		var laneRows []laneRow
		if err == nil {
			laneRows, err = readWaitingLaneCapacityRows(ctx, *path, defaultLoopDir(*path, ""))
		}
		if err == nil {
			_, err = fmt.Fprintln(os.Stdout, laneCapacityLine(laneRows))
		}
		if err == nil {
			err = printWaitingWithQuiet(os.Stdout, rows, quietState)
		}
		if err == nil && len(conditions) > 0 {
			err = printWaitingConditions(os.Stdout, conditions)
		}
	}
	if err != nil {
		return record.Envelope{}, exitFor(err)
	}
	return record.Envelope{}, record.ExitOK
}

func readWaiting(ctx context.Context, path string, questions vantage.QuestionSource) ([]waitingRow, error) {
	return readWaitingAt(ctx, path, questions, time.Now().UTC())
}

func readWaitingAt(ctx context.Context, path string, questions vantage.QuestionSource, now time.Time) ([]waitingRow, error) {
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []waitingRow
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		version, err := tx.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		out, err = assembleWaitingAt(tx, questions, path, now)
		return err
	})
	return out, err
}

type waitingTxState struct {
	rows        []waitingRow
	active      []alarms.Alarm
	loopDir     string
	loopActive  bool
	loopSession *loopSession
	now         time.Time
}

// waitingRead reads SQLite-backed waiting rows and alarms inside ReadTx without
// shelling out to git (heavyWaitingRows) or reading policy/loop files.
func (s *server) waitingRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	now := s.clock().UTC()
	rawNow := ""
	if rawNow = req.URL.Query().Get("now"); rawNow != "" {
		parsed, err := time.Parse(time.RFC3339, rawNow)
		if err != nil {
			return nil, failure(codeBadQuery, "now %q is not an RFC 3339 timestamp: %v", rawNow, err)
		}
		now = parsed.UTC()
	}
	loopDir := ""
	if s.obs != nil {
		loopDir = s.obs.loopDir
	}
	if loopDir == "" {
		loopDir = waitingLoopDir(s.storePath, s.root)
	}
	key := "live"
	if rawNow != "" {
		key = "now=" + rawNow
	}
	return s.waitingShare.get(req.Context(), r, key, func() string {
		var maxDispatch, schemaVer, runCount, endCauseCount, intakeUnavail, intakeDocs, pendingDeliveries int64
		_ = r.QueryRow(`SELECT COALESCE(MAX(rowid), 0) FROM dispatches`).Scan(&maxDispatch)
		_ = r.QueryRow(`PRAGMA schema_version`).Scan(&schemaVer)
		_ = r.QueryRow(`SELECT COUNT(*), COUNT(end_cause) FROM runs`).Scan(&runCount, &endCauseCount)
		_ = r.QueryRow(`SELECT COALESCE(unavailable, 0) FROM comment_intake WHERE id=1`).Scan(&intakeUnavail)
		_ = r.QueryRow(`SELECT COALESCE(SUM(older), 0) FROM comment_intake_documents WHERE older>0`).Scan(&intakeDocs)
		_ = r.QueryRow(`SELECT COUNT(*) FROM comment_deliveries WHERE written=0`).Scan(&pendingDeliveries)
		return fmt.Sprintf("v=%d|s=%d|d=%d|r=%d:%d|c=%d:%d:%d|l=%s",
			s.vantage.versionNum(), schemaVer, maxDispatch, runCount, endCauseCount,
			intakeUnavail, intakeDocs, pendingDeliveries, loopResultsStamp(loopDir))
	}, func() shareBuild {
		rows, err := assembleWaitingAt(r, s.vantage.source(req.Context()), s.storePath, now)
		if err != nil {
			return shareBuild{failure: failure(codeStoreUnreadable, "waiting could not read the store: %v", err)}
		}
		active, err := readAlarms(r, s.root, s.policyRef, now)
		if err != nil {
			return shareBuild{failure: unreadable(err)}
		}
		loopSession, loopActive, _, _, err := readLoopSessionState(r, now)
		if err != nil {
			return shareBuild{failure: unreadable(err)}
		}
		return shareBuild{value: &waitingTxState{
			rows:        rows,
			active:      active,
			loopDir:     loopDir,
			loopActive:  loopActive,
			loopSession: loopSession,
			now:         now,
		}}
	})
}

// waitingPost appends policy, git heavy-proof, repeated-stop, and alarm rows after ReadTx closes.
func (s *server) waitingPost(raw any, req *http.Request) (any, *apiFailure) {
	st := raw.(*waitingTxState)
	rows := make([]waitingRow, len(st.rows))
	copy(rows, st.rows)
	var err error
	rows, err = policyWaitingRows(s.root, rows)
	if err == nil {
		rows, err = heavyWaitingRows(req.Context(), s.root, s.storePath, rows)
	}
	if err == nil {
		rows = appendRepeatedStopWaiting(st.loopDir, st.loopActive, st.loopSession, st.now, rows)
	}
	if err != nil {
		return nil, failure(codeStoreUnreadable, "waiting could not read the store: %v", err)
	}
	sortWaitingDocuments(rows)
	return alarmWaitingRows(st.active, rows), nil
}

func waitingLoopDir(storePath, root string) string {
	resolved := defaultLoopDir(storePath, "")
	if resolved != filepath.Join(filepath.Dir(storePath), "loop") {
		return resolved
	}
	beside := resolved
	if matches, err := filepath.Glob(filepath.Join(beside, "drain-*.json")); err == nil && len(matches) > 0 {
		return beside
	}
	if root != "" && root != "." {
		underRoot := settings.EffectiveLoopDir(root)
		if matches, err := filepath.Glob(filepath.Join(underRoot, "drain-*.json")); err == nil && len(matches) > 0 {
			return underRoot
		}
	}
	return beside
}

func appendRepeatedStopWaiting(loopDir string, active bool, session *loopSession, now time.Time, rows []waitingRow) []waitingRow {
	rs := repeatedStopIfUnrecovered((&observations{loopDir: loopDir}).repeatedLoopStop(), active, session, now)
	if rs == nil {
		return rows
	}
	why := fmt.Sprintf("loop exited %d times in a row (%s)", rs.Count, rs.Reason)
	if rs.Detail != "" {
		why += ": " + rs.Detail
	}
	row := waitingRow{
		Observation: "loop:repeated-exit",
		Class:       "needs you",
		Where:       "loop",
		Why:         why,
		Mover:       rs.Next,
		Since:       time.UnixMilli(rs.FirstAtMS).UTC().Format(time.RFC3339Nano),
		ClassSource: "rule",
	}
	normalizeWaitingMover(&row)
	return append(rows, row)
}

// One pinned read transaction supplies both callers. Optional utility tables are
// absent on older stores; SQL errors other than absence always refuse the read.
func assembleWaiting(r *store.Reader, questions vantage.QuestionSource, storePath string) ([]waitingRow, error) {
	return assembleWaitingAt(r, questions, storePath, time.Now().UTC())
}

func assembleWaitingAt(r *store.Reader, questions vantage.QuestionSource, storePath string, now time.Time) ([]waitingRow, error) {
	rows, err := assembleWaitingRows(r, questions, storePath, now)
	if err != nil {
		return nil, err
	}
	rollups, err := readQuestionRollups(r, questions)
	if err != nil {
		return nil, err
	}
	decorateWaitingRollups(rows, rollups)
	rows, err = appendPilotPressureWaiting(r, rows)
	if err != nil {
		return nil, err
	}
	if err := attachWaitingDependencyNotices(r, rows); err != nil {
		return nil, err
	}
	return enrichWaitingLiveProofs(r, rows, filepath.Dir(filepath.Dir(storePath)), now)
}

func appendPilotPressureWaiting(r *store.Reader, rows []waitingRow) ([]waitingRow, error) {
	pressure, err := faults.ReadPilotPressure(r)
	if err != nil {
		return nil, err
	}
	if pressure.AdmittedBroken == 0 && pressure.Parked == 0 {
		return rows, nil
	}
	class, mover := "observed", "drain"
	if len(pressure.Cords) != 0 {
		class, mover = "needs you", "owner; authorize a split, restore repair capacity, or close the affected work"
	}
	return append(rows, waitingRow{Observation: "pilot-pressure", Title: "Pilot rank pressure", Class: class, Mover: mover, Why: pressure.String(), PilotPressure: &pressure}), nil
}

func decorateWaitingTitles(r *store.Reader, rows []waitingRow) error {
	items, err := readItems(r)
	if err != nil {
		if isMissingTable(err) {
			return nil
		}
		return err
	}
	titles := make(map[string]string, len(items))
	for _, it := range items {
		titles[it.ItemID] = it.Title
	}
	for i := range rows {
		if rows[i].Title == "" {
			rows[i].Title = titles[rows[i].ItemID]
		}
	}
	return nil
}

func attachWaitingDependencyNotices(r *store.Reader, rows []waitingRow) error {
	noticesByDoc, _, err := readUnacknowledgedDependencyNotices(r)
	if err != nil {
		return err
	}
	if len(noticesByDoc) == 0 {
		return nil
	}
	items, err := readItems(r)
	if err != nil && !isMissingTable(err) {
		return err
	}
	docByItem := map[string]string{}
	for _, it := range items {
		if it.DesignDoc != "" {
			docByItem[it.ItemID] = it.DesignDoc
		}
	}
	for i := range rows {
		doc := rows[i].Document
		if doc == "" {
			doc = docByItem[rows[i].ItemID]
		}
		if doc != "" && len(rows[i].DependencyNotices) == 0 {
			if notices := noticesByDoc[doc]; len(notices) > 0 {
				rows[i].DependencyNotices = notices
			}
		}
	}
	return nil
}

func assembleWaitingRows(r *store.Reader, questions vantage.QuestionSource, storePath string, now time.Time) ([]waitingRow, error) {
	episodes, err := readWaitingRecovery(r)
	if err != nil {
		return nil, err
	}
	items, err := readOpenItems(r)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	openItemIDs := make([]string, len(items))
	for i, it := range items {
		openItemIDs[i] = it.ItemID
	}
	readyStepHolds, err := readReadyStepHoldsForItems(r, openItemIDs, now)
	if err != nil {
		return nil, err
	}
	readyStepTransitions, err := readReadyStepTransitionsForItems(r, openItemIDs, 20)
	if err != nil {
		return nil, err
	}
	conflicts, err := waitingConflictsForItems(r, openItemIDs)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	runs, err := readRunsForItems(r, openItemIDs)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	dead, deadErr := deadRunsReader(r, waitingLoopDir(storePath, ""))()
	if deadErr != nil {
		dead = map[string]bool{}
	}
	runs = reconcileDeadRuns(runs, dead)
	lanes, err := readLanesWith(r, func() (map[string]bool, error) { return dead, nil })
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	seenRun := map[string]bool{}
	var openRunIDs []string
	addRunID := func(id string) {
		if id != "" && !seenRun[id] {
			seenRun[id] = true
			openRunIDs = append(openRunIDs, id)
		}
	}
	for _, run := range runs {
		addRunID(run.RunID)
	}
	for _, lane := range lanes {
		addRunID(lane.RunID)
		for _, nodeRunID := range lane.ActiveNodes {
			addRunID(nodeRunID)
		}
	}
	allocations, err := readAllocationsFor(r, openRunIDs)
	if err != nil {
		return nil, err
	}
	runs = append(runs, liveRuns(lanes, runs, allocations)...)
	candidates, err := readCandidatesForItems(r, openItemIDs)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	candidateIDs := make([]string, len(candidates))
	for i, c := range candidates {
		candidateIDs[i] = c.CandidateID
	}
	attempts, err := readAttemptsForCandidates(r, candidateIDs)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	states := map[string]string{}
	findings := map[string]bool{}
	for _, item := range items {
		states[item.ItemID] = item.State
		if item.HasFinding {
			findings[item.ItemID] = true
		}
	}
	splits, err := readSplitsForItems(r, openItemIDs)
	if err != nil {
		return nil, err
	}
	partIndex := splitPartIndex(splits)
	var splitMeta map[string]splitItemMeta
	var closingStates map[string]splitClosingState
	if len(splits) > 0 {
		parentIDs := make([]string, 0, len(splits))
		metaSeen := map[string]bool{}
		var metaIDs []string
		for parentID, st := range splits {
			parentIDs = append(parentIDs, parentID)
			if !metaSeen[parentID] {
				metaSeen[parentID] = true
				metaIDs = append(metaIDs, parentID)
			}
			for _, p := range st.Parts {
				partID := splitPartID(parentID, p.Label, p)
				if !metaSeen[partID] {
					metaSeen[partID] = true
					metaIDs = append(metaIDs, partID)
				}
			}
		}
		splitMeta, err = readSplitItemMetaFor(r, metaIDs)
		if err != nil {
			return nil, err
		}
		closingStates, err = readSplitClosingStatesFor(r, parentIDs)
		if err != nil {
			return nil, err
		}
		for id, meta := range splitMeta {
			if _, ok := states[id]; !ok {
				states[id] = meta.State
			}
		}
	}
	var waiterIDs []string
	for _, item := range items {
		if depID, ok := strings.CutPrefix(item.Waiter, "item:"); ok && depID != "" {
			waiterIDs = append(waiterIDs, depID)
		}
	}
	if err := ensureItemStates(r, states, waiterIDs); err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Rank != items[j].Rank {
			if items[i].Rank == "" {
				return false
			}
			if items[j].Rank == "" {
				return true
			}
			return items[i].Rank < items[j].Rank
		}
		return items[i].ItemID < items[j].ItemID
	})
	itemFaults, err := faults.ReadForItems(r, openItemIDs, openRunIDs)
	if err != nil {
		return nil, err
	}
	obstacleHolds, _, err := obstacles.ReadForItems(r, openItemIDs, openRunIDs)
	if err != nil {
		return nil, err
	}
	places := itemPlaces(items)
	var defPtr *definition.Definition
	if def, hasDef := definitionForReader(r); hasDef {
		defPtr = &def
	}
	itemKinds := make(map[string]string, len(items))
	for _, it := range items {
		if it.Kind != "" {
			itemKinds[it.ItemID] = it.Kind
		}
	}
	out := []waitingRow{}
	for _, item := range items {
		if waitingTerminalFor(defPtr, item.Kind, item.State) {
			continue
		}
		row := waitingRow{Place: places[item.ItemID], Title: item.Title, ItemID: item.ItemID, Kind: item.Kind, Class: "waits on the loop", Where: "queue", Why: "not yet planned", Mover: "the next pass", Since: "no pass yet", ClassSource: "rule"}
		var latestRun *storeRun
		var active *storeRun
		for i := range runs {
			run := &runs[i]
			if run.ItemID != item.ItemID {
				continue
			}
			if latestRun == nil || waitingRunLater(*run, *latestRun) {
				latestRun = run
			}
			if run.State == liveRunState {
				active = run
			}
		}
		if latestRun != nil {
			row.Where = "lane"
		}
		for _, candidate := range candidates {
			if candidate.ItemID != item.ItemID {
				continue
			}
			row.Where = waitingFurtherStage(row.Where, "gate")
			for _, attempt := range attempts {
				if attempt.CandidateID == candidate.CandidateID {
					row.Where = waitingFurtherStage(row.Where, "land")
				}
			}
		}
		stage, err := waitingRecordedStage(r, item.ItemID, latestRun)
		if err != nil {
			return nil, err
		}
		row.Where = waitingFurtherStage(row.Where, stage)
		var stoppedAt int64
		var stopped bool
		var stoppedRun string
		if latestRun != nil {
			stoppedAt, stopped, err = readiness.ReadStoppedRun(r, latestRun.RunID)
			if err != nil {
				return nil, err
			}
			if stopped {
				stoppedRun = latestRun.RunID
				if active != nil && active.RunID == stoppedRun {
					active = nil
				}
			}
		}
		last, found, err := readiness.ReadItemDecision(r, item.ItemID, stoppedRun, stoppedAt)
		if err != nil {
			return nil, err
		}
		if found {
			hv, ok, err := readiness.ResolveHold(r, item.ItemID, last, item.OwnerOwed != nil)
			if err != nil {
				return nil, err
			}
			if !ok {
				found = false
			} else {
				row.Class, row.Why, row.Mover = hv.Class, hv.Why, hv.Mover
				row.HumanPhrase = holdrules.For(last.Reason).HumanPhrase
				if hv.Cause != nil {
					row.Cause = &waitingCause{Stage: hv.Cause.Stage, Error: hv.Cause.Error, RunID: hv.Cause.RunID}
				}
				row.CauseNote = hv.CauseNote
				row.Where = waitingFurtherStage(row.Where, hv.RuleWhere)
				row.Since = time.UnixMilli(hv.SinceMS).UTC().Format(time.RFC3339Nano)
				row.CyclePath = append(row.CyclePath, hv.CyclePath...)
				if hv.MissingTarget != "" {
					row.MissingTarget = hv.MissingTarget
				}
				latestRunID := ""
				if latestRun != nil {
					latestRunID = latestRun.RunID
				}
				normalizeWaitingRefusalRow(r, &row, latestRunID)
				if last.Reason == "question-open" {
					var excluded []string
					for other, conflict := range conflicts {
						file, id, ok := strings.Cut(conflict.QuestionRef, "#")
						if other != item.ItemID && conflict.Status == "question" && ok && file == item.DesignDoc {
							excluded = append(excluded, id)
						}
					}
					answer := readQuestions(questions, item.DesignDoc, excluded...)
					if answer.State == questionsOK && len(answer.Questions) > 0 {
						row.Mover = "owner; answer " + item.DesignDoc + "#" + answer.Questions[0].QuestionID
						row.Why += ": " + answer.Questions[0].Text
						row.BlockedOn = answer.Questions[0].BlockedOn
					} else if answer.State != "" && answer.State != questionsOK {
						row.Mover = answer.State
					}
				}
				if last.Reason == "question-blocked" || last.Reason == "question-blocked-external" || last.Reason == "dependency-cycle" || last.Reason == "dependency-target-missing" {
					if item.DesignDoc != "" {
						answer := readQuestions(questions, item.DesignDoc)
						if answer.State == questionsOK && len(answer.Questions) > 0 {
							for _, q := range answer.Questions {
								row.BlockedOn = append(row.BlockedOn, q.BlockedOn...)
							}
						}
					}
				}
				if last.Reason == "blocked" {
					edges, err := readEdges(r, item.ItemID)
					if err != nil && !isMissingTable(err) {
						return nil, err
					}
					if err := ensureEdgeStates(r, states, edges, findings); err != nil {
						return nil, err
					}
					var blockers, closedBlockers []string
					for _, edge := range edges {
						state := states[edge.BlockedBy]
						targetKind := itemKinds[edge.BlockedBy]
						if edge.Kind == edgeKindAfter {
							if waitingTerminalFor(defPtr, targetKind, state) {
								continue
							}
							blockers = append(blockers, edge.BlockedBy)
							continue
						}
						if waitingClosedFor(defPtr, targetKind, state) {
							if findings[edge.BlockedBy] {
								continue
							}
							closedBlockers = append(closedBlockers, edge.BlockedBy)
							continue
						}
						if waitingTerminalFor(defPtr, targetKind, state) {
							continue
						}
						blockers = append(blockers, edge.BlockedBy)
					}
					if len(closedBlockers) > 0 {
						allDefectiveSibling := false
						if pm, isPart := partIndex[item.ItemID]; isPart {
							allDefectiveSibling = true
							for _, b := range closedBlockers {
								bm, ok := partIndex[b]
								if !ok || bm.ParentID != pm.ParentID || bm.Part.Required == nil || !*bm.Part.Required || len(bm.Part.ReplacedBy) > 0 || !isDefectiveClose(states[b], splitMeta[b].CloseReason) {
									allDefectiveSibling = false
									break
								}
							}
							if allDefectiveSibling {
								cs := closingStates[pm.ParentID]
								if cs.Held != nil {
									row.Class, row.Mover = splitClosingHoldPresentation(cs.Held)
									row.Why = cs.Held.Reason
								} else {
									row.Class = "waits on work"
									row.Mover = "design"
									row.Why = "waiting on design seat to replace defective required part (" + strings.Join(closedBlockers, ", ") + ")"
								}
							}
						}
						if !allDefectiveSibling {
							row.Class = "needs you"
							if len(blockers) > 0 {
								row.Why = fmt.Sprintf("blocked: waiting on %s; %s closed without landing", strings.Join(blockers, ", "), strings.Join(closedBlockers, ", "))
							} else {
								row.Why = fmt.Sprintf("blocked: %s closed without landing", strings.Join(closedBlockers, ", "))
							}
							row.Mover = fmt.Sprintf("operator; remove the dependency or reopen %s", strings.Join(closedBlockers, ", "))
						}
					} else if len(blockers) > 0 {
						row.Why = "blocked: waiting on " + strings.Join(blockers, ", ")
						row.Mover = strings.Join(blockers, ", ")
					}
				}
			}
		}
		if c, ok := conflicts[item.ItemID]; ok && item.State == "blocked" && c.Status != "closed" && c.Status != "answered" {
			row.Class, row.Mover, row.Why = "waits on work", c.WaitingOn, c.ConflictID+": "+c.Text
			row.Since = time.UnixMilli(c.Since).UTC().Format(time.RFC3339Nano)
			if c.WaitingOn == "owner" {
				if len(c.CitedDecisions) > 0 {
					mover := c.Mover
					if mover != "operator" && mover != "owner" {
						mover = "owner"
					}
					reqWordsBytes, _ := requestmeta.Words(r, item.ItemID)
					reqWords := strings.ToValidUTF8(string(reqWordsBytes), "\uFFFD")
					filedBy := c.FiledBy
					if filedBy == "" {
						filedBy, _ = requestmeta.Filer(r, item.ItemID)
					}
					ev := conflictEvidenceText(c.Text)
					whyText, moverActions := formatWaitingSettledConflict(item.ItemID, filedBy, reqWords, c.BodyRef, c.RunID, mover, ev, c.CitedDecisions)
					row.Class = "needs you"
					row.Mover = mover + "; " + moverActions
					row.Why = whyText
					row.FiledBy = filedBy
					row.RequestWords = reqWords
					row.CitedDecisions = c.CitedDecisions
					row.ConflictRunID = c.RunID
					row.ConflictEvidence = ev
				} else {
					actor := "operator"
					if c.Mover != "" {
						actor = c.Mover
					}
					action, missing := ownerConflictAction(c, item.ItemID, item.DesignDoc, item.WaitingSource)
					row.Class, row.Mover = "needs you", actor+"; "+action
					row.Why += missing
					if boundaryNoSplitHold(item.WaitingSource) && item.WaitingReason != "" {
						// The stored hold names the boundary wait; a later conflict must not replace its reason.
						row.Why = strings.TrimPrefix(item.WaitingSource, "conflict:") + ": " + item.WaitingReason
					}
				}
			}
		}
		if c := conflicts[item.ItemID]; item.State == "blocked" && item.Waiter != "" && c.TriageVersion == "" {
			if item.Waiter == "owner" && len(c.CitedDecisions) > 0 {
				// Already formatted above from the active settled-decision conflict.
			} else {
				row.Class, row.Mover, row.Why = "waits on work", item.Waiter, item.WaitingReason
				if strings.TrimSpace(row.Why) == "" {
					row.Why = "waiting reason not recorded"
				}
				row.ClassSource = "store"
				row.Since = time.UnixMilli(item.UpdatedAtMS).UTC().Format(time.RFC3339Nano)
				if item.Waiter == "owner" {
					actor := "owner"
					if c.Mover != "" {
						actor = c.Mover
					}
					row.Class, row.Mover = "needs you", actor+"; resolve the recorded hold"
					if c.ConflictID != "" {
						action, missing := ownerConflictAction(c, item.ItemID, item.DesignDoc, item.WaitingSource)
						row.Mover = actor + "; " + action
						row.Why += missing
					}
				} else if depID, ok := strings.CutPrefix(item.Waiter, "item:"); ok && states[depID] == "closed" {
					row.Class = "needs you"
					row.Why = depID + " closed without landing"
					if strings.TrimSpace(item.WaitingReason) != "" {
						row.Why += ": " + item.WaitingReason
					}
					row.Mover = "operator; remove the dependency or reopen " + depID
				}
			}
			if st, isSplitParent := splits[item.ItemID]; isSplitParent {
				sp := &whySplitParent{}
				var closedRequired, defectiveRequired, unlandedRequired []string
				for _, p := range st.Parts {
					if len(p.ReplacedBy) > 0 {
						continue
					}
					sp.TotalParts++
					partID := splitPartID(item.ItemID, p.Label, p)
					req := p.Required != nil && *p.Required
					if req {
						sp.RequiredParts++
					}
					partState := states[partID]
					if partState == "" {
						partState = splitMeta[partID].State
					}
					switch {
					case partState == "landed":
						sp.Landed++
						if req {
							sp.RequiredLanded++
						}
					case waitingTerminalFor(defPtr, splitMeta[partID].Kind, partState):
						sp.Closed++
						if req {
							if isDefectiveClose(partState, splitMeta[partID].CloseReason) {
								defectiveRequired = append(defectiveRequired, partID)
							} else {
								closedRequired = append(closedRequired, partID)
							}
							unlandedRequired = append(unlandedRequired, partID)
						}
					default:
						if req {
							unlandedRequired = append(unlandedRequired, partID)
						}
						sp.Queued++
					}
				}
				sp.ProgressSummary = fmt.Sprintf("%d of %d required parts landed", sp.RequiredLanded, sp.RequiredParts)
				row.SplitParent = sp
				summary := formatSplitCounts(sp.TotalParts, sp.Landed, sp.Working, sp.Held, sp.Queued, sp.Closed)
				cs := closingStates[item.ItemID]
				switch {
				case len(closedRequired) > 0:
					id := closedRequired[0]
					row.Class = "needs you"
					row.Mover = "owner; required part did not land: " + id
					row.Why = summary + "; required part did not land: " + id + " (" + states[id] + ")"
				case len(defectiveRequired) > 0:
					id := defectiveRequired[0]
					if cs.Held != nil {
						row.Class, row.Mover = splitClosingHoldPresentation(cs.Held)
						row.Why = summary + "; " + cs.Held.Reason
					} else {
						row.Class = "waits on work"
						row.Mover = "design"
						row.Why = summary + "; required part closed as defective: " + id + "; waiting on design seat"
						if cs.RefusedReason != "" {
							row.Why += "; prior extension refused: " + cs.RefusedReason
						}
					}
				case sp.RequiredLanded == sp.RequiredParts:
					if cs.Held != nil {
						row.Class, row.Mover = splitClosingHoldPresentation(cs.Held)
						row.Why = summary + "; " + cs.Held.Reason
					} else if cs.Finding != "" {
						row.Class = "waits on work"
						row.Mover = "design"
						row.Why = summary + "; " + cs.Finding
						if cs.RefusedReason != "" {
							row.Why += "; prior extension refused: " + cs.RefusedReason
						}
					} else {
						row.Class = "waits on work"
						row.Mover = "review"
						row.Why = summary + "; required parts have landed; waiting on the closing check"
					}
				default:
					row.Class = "waits on work"
					row.Why = summary
					if len(unlandedRequired) > 0 {
						row.Mover = strings.Join(unlandedRequired, ", ")
					}
				}
			}
		} else if item.State == "blocked" && !found && row.Why == "not yet planned" {
			row.Class, row.Mover, row.Why = "waits on work", "waiter not recorded", "waiter not recorded"
		} else if !found && item.State == "in-queue" {
			blockers, closedBlockers, err := unfinishedBlockers(r, defPtr, item.ItemID, states, itemKinds, findings)
			if err != nil {
				return nil, err
			}
			if len(closedBlockers) > 0 {
				allDefectiveSibling := false
				if pm, isPart := partIndex[item.ItemID]; isPart {
					allDefectiveSibling = true
					for _, b := range closedBlockers {
						bm, ok := partIndex[b]
						if !ok || bm.ParentID != pm.ParentID || bm.Part.Required == nil || !*bm.Part.Required || len(bm.Part.ReplacedBy) > 0 || !isDefectiveClose(states[b], splitMeta[b].CloseReason) {
							allDefectiveSibling = false
							break
						}
					}
					if allDefectiveSibling {
						cs := closingStates[pm.ParentID]
						if cs.Held != nil {
							row.Class, row.Mover = splitClosingHoldPresentation(cs.Held)
							row.Why = cs.Held.Reason
						} else {
							row.Class = "waits on work"
							row.Mover = "design"
							row.Why = "waiting on design seat to replace defective required part (" + strings.Join(closedBlockers, ", ") + ")"
						}
					}
				}
				if !allDefectiveSibling {
					row.Class = "needs you"
					if len(blockers) > 0 {
						row.Why = fmt.Sprintf("blocked: waiting on %s; %s closed without landing", strings.Join(blockers, ", "), strings.Join(closedBlockers, ", "))
					} else {
						row.Why = fmt.Sprintf("blocked: %s closed without landing", strings.Join(closedBlockers, ", "))
					}
					row.Mover = fmt.Sprintf("operator; remove the dependency or reopen %s", strings.Join(closedBlockers, ", "))
				}
			} else if len(blockers) > 0 {
				row.Class = "waits on work"
				row.Why = "blocked: waiting on " + strings.Join(blockers, ", ")
				row.Mover = strings.Join(blockers, ", ")
			}
		}
		fixer := ""
		if found && (last.Reason == "trunk-broken" || last.Reason == "fixer-package-busy") {
			fixer = last.DeferredBy
		}
		if strings.HasPrefix(item.Waiter, "item:fixer-main-") {
			fixer = strings.TrimPrefix(item.Waiter, "item:")
		}
		if fixer != "" {
			detail, owner, err := waitingTrunkFixer(r, fixer, conflicts)
			if err != nil {
				return nil, err
			}
			row.Why += ": " + detail
			row.Mover = detail
			if owner {
				row.Class = "needs you"
			}
		}
		if found && last.Action == "hold" && latestRun != nil && active == nil {
			cause, err := waitingEndCause(r, latestRun.RunID)
			if err != nil {
				return nil, err
			}
			// Preserve the seat, blocker, or owner that can move the item; the
			// run's termination explains the hold but does not replace its mover.
			row.Mover += "; " + cause
		}
		if latestRun != nil {
			hold, since, err := waitingRepairHold(r, item.ItemID, latestRun.RunID)
			if err != nil {
				return nil, err
			}
			if hold != nil {
				row.Class, row.Where = "needs you", "land"
				row.Why, row.Mover = "conflict-repair-staging-failed: "+hold.Cause, hold.NextAction
				row.Since = time.UnixMilli(since).UTC().Format(time.RFC3339Nano)
			}
		}
		if obsHold, held := obstacleHolds[item.ItemID]; held {
			if !(item.State == "in-queue" && found && (last.Action == "dispatch" || last.Action == "retry") && last.DispatchedMS >= obsHold.AtMS) {
				rule := waitingRuleFor(obsHold.ReasonCode())
				row.Class, row.Where = rule.class, rule.where
				row.HumanPhrase = rule.humanPhrase
				row.Why = obsHold.WhyText()
				row.Mover = obsHold.MoverText()
				row.Since = time.UnixMilli(obsHold.AtMS).UTC().Format(time.RFC3339Nano)
				row.ClassSource = "store"
			}
		}
		if fault, held := itemFaults[item.ItemID]; held {
			rule := waitingRuleFor(fault.Reason)
			row.Class, row.Where = "needs you", rule.where
			row.HumanPhrase = rule.humanPhrase
			row.Why = fmt.Sprintf("%s: %s", fault.Reason, fault.Detail)
			if fault.RunID != "" {
				row.Why += "; run " + fault.RunID
			}
			if fault.LaneID != "" {
				row.Why += "; lane " + fault.LaneID
			}
			row.Mover = fault.ClearCommand(storePath)
			row.Since = time.UnixMilli(fault.AtMS).UTC().Format(time.RFC3339Nano)
		}
		if active != nil {
			row.Class, row.Where, row.Mover = "moving", "lane", active.RunID
			if c := conflicts[item.ItemID]; c.TriageVersion != "" && c.WaitingOn == "design" {
				row.Mover = "triage on the design seat; " + active.RunID
			}
		}
		if stopped && (!found || last.DispatchedMS < stoppedAt) {
			row.Class, row.Where = "waits on the loop", "lane"
			row.Why, row.Mover = "run ended by a stop", latestRun.RunID
			row.Since = time.UnixMilli(stoppedAt).UTC().Format(time.RFC3339Nano)
			row.ClassSource = "rule"
		}
		if row.Class == "waits on work" && strings.HasPrefix(row.Why, "trunk-path-dirty: ") {
			started, err := time.Parse(time.RFC3339Nano, row.Since)
			if err != nil {
				return nil, err
			}
			elapsed := now.Sub(started).Round(time.Second)
			if elapsed < 0 {
				elapsed = 0
			}
			row.Waited = elapsed.String()
		}
		activeNodes := false
		for _, lane := range lanes {
			if len(lane.ActiveNodes) == 0 {
				continue
			}
			if allocated, ok := allocations[lane.ActiveNodes[0]]; ok && allocated.ItemID == item.ItemID {
				row.Class, row.Where = "waits on work", "lane"
				activeNodes = true
				row.Why = fmt.Sprintf("%d nodes running", len(lane.ActiveNodes))
				row.Mover = "the item's nodes to finish"
			}
		}
		if episode, ok := episodes[item.ItemID]; ok {
			row.EpisodeID, row.EpisodeOutcome = episode.id, episode.outcome
			row.OwnerBlocking, row.OwnerDeliveryState = episode.blocking, episode.delivery
		}
		if c := conflicts[item.ItemID]; c.Status == "question" {
			decorateOwnerQuestionWaiting(&row, c, questions)
		}
		_, hasFault := itemFaults[item.ItemID]
		if trs := readyStepTransitions[item.ItemID]; len(trs) > 0 {
			row.ReadyStepTransitions = trs
		}
		if hold := readyStepHolds[item.ItemID]; hold != nil {
			row.ReadyStepHold = hold
			if item.State == "in-queue" && active == nil && !activeNodes && !hasFault && !stopped && (!found || hold.FirstHeldAt >= last.DispatchedMS || row.Why == "not yet planned") {
				rule := waitingRuleFor(hold.Reason)
				row.Class, row.Where, row.Mover = rule.class, rule.where, rule.mover
				row.HumanPhrase = rule.humanPhrase
				if hold.DeferredBy != "" {
					row.Mover = "drain; " + hold.DeferredBy
				}
				switch {
				case hold.Reason == "shared-path-held" && hold.DeferredBy != "" && len(hold.ContendedPaths) > 0:
					row.Why = fmt.Sprintf("%s: %s holds %s", hold.Reason, hold.DeferredBy, strings.Join(hold.ContendedPaths, ", "))
				case hold.DeferredBy != "":
					row.Why = fmt.Sprintf("%s: held by %s", hold.Reason, hold.DeferredBy)
				default:
					row.Why = hold.Reason
				}
				row.Since = hold.HeldSince
				row.Waited = hold.Duration
				row.ClassSource = "store"
			}
		}
		if item.State == "in-queue" && item.OwnerOwed != nil && active == nil && !activeNodes && !hasFault {
			blockers, closedBlockers, err := unfinishedBlockers(r, defPtr, item.ItemID, states, itemKinds, findings)
			if err != nil {
				return nil, err
			}
			if len(blockers) == 0 && len(closedBlockers) == 0 {
				rule := waitingRuleFor("owner-only-owed")
				row.Class, row.Where, row.ClassSource = rule.class, rule.where, "store"
				row.HumanPhrase = rule.humanPhrase
				row.Why, row.Mover = item.OwnerOwed.Explanation(), item.OwnerOwed.Mover()
				row.Since = "no pass yet"
				if found && last.Reason == "owner-only-owed" {
					row.Since = time.UnixMilli(last.SinceMS).UTC().Format(time.RFC3339Nano)
				}
			}
		}
		out = append(out, row)
	}
	addConflictHistory(out, conflicts)
	if err := addHeldLaneHistory(r, out); err != nil {
		return nil, err
	}
	if err := addPreservedHistory(r, out); err != nil {
		return nil, err
	}
	windows, err := waitingBackendWindows(r, now)
	if err != nil {
		return nil, err
	}
	quotas, err := waitingBackendQuotasWithRoot(r, now, waitingRoot(storePath, questions))
	if err != nil {
		return nil, err
	}
	observed := map[string]bool{}
	for _, q := range quotas {
		observed[q.ItemID] = true
	}
	filtered := windows[:0]
	for _, w := range windows {
		if !observed[w.ItemID] {
			filtered = append(filtered, w)
		}
	}
	windows = append(filtered, quotas...)
	extra, err := waitingCommentIntake(r)
	if err != nil {
		return nil, err
	}
	laneRows, err := waitingLaneConditions(r)
	if err != nil {
		return nil, err
	}
	moves, err := waitingPatchMoves(r, storePath)
	if err != nil {
		return nil, err
	}
	out = append(out, moves...)
	all, err := appendWaitingDesigns(r, append(append(mergeQuotaWaiting(out, windows), extra...), laneRows...))
	if err != nil {
		return nil, err
	}
	if err := addGraphRevisionHistory(r, all); err != nil {
		return nil, err
	}
	for i := range all {
		normalizeWaitingMover(&all[i])
	}
	return appendPostLandingWaiting(r, all)
}

// Window rows are optional on old stores, and disappear at (not after) reset.
// The waiting face reads the durable hold; it never guesses from a run's failure.
func waitingRoot(storePath string, questions vantage.QuestionSource) string {
	if vq, ok := questions.(*vantage.VantageQuestions); ok && vq != nil && vq.Root != "" {
		return vq.Root
	}
	if rq, ok := questions.(interface{ RootDir() string }); ok && rq != nil {
		if r := rq.RootDir(); r != "" {
			return r
		}
	}
	if storePath != "" && filepath.Base(filepath.Dir(storePath)) == ".tillr" {
		return filepath.Dir(filepath.Dir(storePath))
	}
	return ""
}

func waitingBackendWindows(r *store.Reader, now time.Time) ([]waitingRow, error) {
	query := `SELECT backend, kind, reset_at FROM backend_windows WHERE reset_at > ? ORDER BY backend`
	if hasClosure, err := hasBackendWindowClosureState(r); err == nil && hasClosure {
		query = `SELECT backend, kind, reset_at FROM backend_windows WHERE closure_state = 'closed' AND reset_at > ? ORDER BY backend`
	}
	rows, err := r.Query(query, now.UnixMilli())
	if isMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waitingRow
	for rows.Next() {
		var backend, kind string
		var reset int64
		if err := rows.Scan(&backend, &kind, &reset); err != nil {
			return nil, err
		}
		reopens := time.UnixMilli(reset).UTC().Format(time.RFC3339)
		out = append(out, waitingRow{ItemID: "backend:" + backend, Class: "alarm", Where: "backend", Why: kind + " reopens " + reopens, Mover: waitingRuleFor(alarms.Window).mover, Since: "—", ClassSource: "store", backendReset: time.UnixMilli(reset).UTC()})
	}
	return out, rows.Err()
}

func hasBackendWindowClosureState(r *store.Reader) (bool, error) {
	rows, err := r.Query(`PRAGMA table_info(backend_windows)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == "closure_state" {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Run timestamps may share a second. Finish order and the store's event sequence
// distinguish those runs before an ID fallback; attempt IDs are not chronological.
func waitingRunLater(a, b storeRun) bool {
	if a.StartedAtMS != b.StartedAtMS {
		return a.StartedAtMS > b.StartedAtMS
	}
	if a.FinishedAtMS != b.FinishedAtMS {
		return a.FinishedAtMS > b.FinishedAtMS
	}
	if a.EventSeq != b.EventSeq {
		return a.EventSeq > b.EventSeq
	}
	return a.RunID > b.RunID
}

// waitingEndCause reads the last run's observed termination, never inferring it
// from state. An older store may lack the column and remains read-only here.
func waitingEndCause(r *store.Reader, runID string) (string, error) {
	var cause sql.NullString
	err := r.QueryRow(`SELECT end_cause FROM runs WHERE run_id = ?`, runID).Scan(&cause)
	if isMissingColumn(err) || errors.Is(err, sql.ErrNoRows) {
		return "end cause not recorded", nil
	}
	if err != nil {
		return "", err
	}
	switch cause.String {
	case "", "end cause not recorded":
		return "end cause not recorded", nil
	case "normal-exit":
		return "normal exit", nil
	case "time-limit":
		return "time limit", nil
	case "lease-reclaimed":
		return "lease reclaimed", nil
	case "failed-to-start":
		return "failure to start", nil
	default:
		return cause.String, nil
	}
}

func waitingTerminal(state string) bool {
	return itemmeta.IsFinished(state)
}

func waitingTerminalFor(def *definition.Definition, kind, state string) bool {
	if def != nil {
		lc := lifecycleFor(*def, kind)
		if lc.IsFinished(state) || (lc.Closed != "" && state == lc.Closed) {
			return true
		}
	}
	return waitingTerminal(state)
}

func waitingClosedFor(def *definition.Definition, kind, state string) bool {
	if def != nil {
		return isClosedState(*def, kind, state)
	}
	return state == "closed"
}

var waitingStages = []string{"queue", "lane", "fence", "judge", "gate", "land", "trunk"}

func waitingFurtherStage(a, b string) string {
	for i := len(waitingStages) - 1; i >= 0; i-- {
		if waitingStages[i] == a || waitingStages[i] == b {
			return waitingStages[i]
		}
	}
	return "queue"
}

// Current writers leave gate/refusal events and landings, not candidate rows.
// Aggregate stage evidence in SQL so event history is not copied into the view.
func waitingRecordedStage(r *store.Reader, itemID string, run *storeRun) (string, error) {
	stage, runID := "queue", ""
	if run != nil {
		runID = run.RunID
		var step int
		err := r.QueryRow(`SELECT COALESCE(MAX(CASE
   WHEN kind IN ('gate.verdict','drain.gate-verdict') THEN 4
   WHEN kind = 'drain.refusal' THEN CASE json_extract(CASE WHEN json_valid(payload) THEN payload ELSE '{}' END, '$.step')
    WHEN 'no-op' THEN 1 WHEN 'report-missing' THEN 1 WHEN 'fence' THEN 2
    WHEN 'words-missing' THEN 2 WHEN 'words-altered' THEN 2 WHEN 'idea-no-outcome' THEN 2
    WHEN 'eval-failed' THEN 3 WHEN 'judge-unreadable' THEN 3 WHEN 'gate' THEN 4
    WHEN 'land' THEN 5 WHEN 'conflict' THEN 5 ELSE 0 END
   ELSE 0 END), 0) FROM events
   WHERE object_type = 'run' AND object_id = ? AND kind IN ('gate.verdict','drain.gate-verdict','drain.refusal')`, runID).Scan(&step)
		if err != nil && !isMissingTable(err) {
			return "", err
		}
		stage = waitingStages[step]
	}
	var result string
	hasKind, kindErr := landingsHaveKind(r)
	if kindErr != nil && !isMissingTable(kindErr) {
		return "", kindErr
	}
	err := r.QueryRow(`SELECT result FROM landings WHERE item_id = ? AND (? = '' OR run_id = ?)
  AND `+landingKindExpr(hasKind, "")+` = '`+landingKindFinal+`'
  ORDER BY event_seq DESC, landing_id DESC LIMIT 1`, itemID, runID, runID).Scan(&result)
	if err != nil && !isMissingTable(err) && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		if result == "landed" {
			stage = "trunk"
		} else {
			stage = waitingFurtherStage(stage, "land")
		}
	}
	return stage, nil
}

// decorateOwnerQuestionWaiting uses the conflict record for state and the index for the title.
func decorateOwnerQuestionWaiting(row *waitingRow, c waitingConflict, source vantage.QuestionSource) {
	file, id, _ := strings.Cut(c.QuestionRef, "#")
	row.Class = "needs you"
	if c.QuestionRemovedHead != "" {
		row.Mover = "operator; restore " + c.QuestionRef + " under the item's block and land it"
		row.Why = "question-removed: " + c.QuestionRef + ": the question was removed without a ruling"
		return
	}
	row.Mover = "owner; answer " + c.QuestionRef
	row.Why = "question-open: " + c.QuestionRef
	if source == nil || file == "" || id == "" {
		return
	}
	doc, err := source.Document(file)
	if err != nil {
		return
	}
	for _, q := range doc.Questions {
		if q.ID != id {
			continue
		}
		row.Why = "question-open: " + questionText(q)
		return
	}
}

// normalizeWaitingMover keeps question answers separate from operational acts,
// including rows read from older stores that named only an owner.
func normalizeWaitingMover(row *waitingRow) {
	if row.Observation == "post-landing:push" && (row.Class == "needs you" ||
		strings.HasPrefix(row.Mover, "the heavy runner;") || strings.HasPrefix(row.Mover, "sync-remote-")) {
		return // Structured push rows already name their mover.
	}
	if row.Class == "ready" || row.Class == "moving" || row.Class == "done" {
		return
	}
	if strings.HasPrefix(row.Why, "owner-only-owed: ") {
		return
	}
	if (strings.HasPrefix(row.Why, "obstacle-owner:") || strings.HasPrefix(row.Why, "obstacle-access:")) && strings.HasPrefix(row.Mover, "owner;") {
		return
	}
	if strings.HasPrefix(row.Mover, "owner; answer ") && strings.Contains(row.Mover, "#OQ-") {
		return
	}
	if row.SplitParent != nil && strings.HasPrefix(row.Mover, "owner;") {
		return
	}
	if row.Class == "parked" && strings.HasPrefix(row.Mover, "owner;") {
		return
	}
	for _, actor := range []string{"drain;", "design seat;", "builder;", "mechanic;", "judge;", "owner;", "whale;"} {
		if strings.HasPrefix(row.Mover, actor) {
			return
		}
	}
	actor := "drain"
	if row.Mover == "design" || row.Mover == "plan" || strings.HasPrefix(row.Mover, "design;") || strings.HasPrefix(row.Mover, "plan;") || strings.Contains(row.Mover, "design seat") {
		actor = "design seat"
	}
	if row.Mover == "owner" || row.Mover == "the owner" || strings.HasPrefix(row.Mover, "owner;") || strings.HasPrefix(row.Mover, "the owner;") {
		actor = "owner"
	}
	if row.Mover == "whale" || strings.HasPrefix(row.Mover, "whale;") {
		actor = "whale"
	}
	action := row.Mover
	for _, prefix := range []string{"whale; ", "the owner; ", "owner; ", "owner: ", "the operator; ", "operator; ", "design seat; ", "design; ", "plan; ", "drain; ", "builder; ", "mechanic; ", "judge; "} {
		action = strings.TrimPrefix(action, prefix)
	}
	switch action {
	case "owner", "the owner", "operator", "the operator":
		action = "resolve the recorded hold"
	case "design", "plan":
		action = "resolve the recorded planning hold"
	case "whale":
		action = "resolve the whale-held conflict or escalate it to the owner"
	}
	row.Mover = actor + "; " + action
}

func normalizeWaitingRefusalRows(r *store.Reader, rows []waitingRow) {
	for i := range rows {
		normalizeWaitingRefusalRow(r, &rows[i], "")
	}
}

func normalizeWaitingRefusalRow(r *store.Reader, row *waitingRow, latestRunID string) {
	switch {
	case row.Why == "report-missing" || strings.HasPrefix(row.Why, "report-missing:"):
		runID := latestRunID
		if runID == "" && row.RunID != "" {
			runID = row.RunID
		}
		if runID == "" && row.Cause != nil && row.Cause.RunID != "" {
			runID = row.Cause.RunID
		}
		if runID == "" && r != nil && row.ItemID != "" {
			_ = r.QueryRow(`SELECT run_id FROM runs WHERE item_id = ? ORDER BY started_at DESC, finished_at DESC, event_seq DESC, run_id DESC LIMIT 1`, row.ItemID).Scan(&runID)
		}
		detail := ""
		if _, rest, ok := strings.Cut(row.Why, ":"); ok {
			detail = strings.TrimSpace(rest)
		}
		if detail == "" && row.Cause != nil && row.Cause.Error != "" {
			detail = row.Cause.Error
		}
		if detail == "" && r != nil && row.ItemID != "" {
			_ = r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.detail'), '') FROM events
 WHERE kind='drain.refusal' AND json_valid(payload) AND json_extract(payload,'$.item_id')=?
 AND json_extract(payload,'$.step')='report-missing' ORDER BY seq DESC LIMIT 1`, row.ItemID).Scan(&detail)
			detail = strings.TrimSpace(detail)
		}
		row.HumanPhrase = holdrules.For("report-missing").HumanPhrase
		row.Why = "worker exited without writing its summary report"
		if detail != "" {
			row.Why += ": " + detail
		}
		if runID != "" {
			row.Mover = fmt.Sprintf("drain; authorize a retry: tillr drain retry --item %s --run %s", row.ItemID, runID)
		} else {
			row.Mover = fmt.Sprintf("drain; authorize a retry: tillr drain retry --item %s --run <its latest finished run>", row.ItemID)
		}
	case row.Why == "classify-no-decision" || strings.HasPrefix(row.Why, "classify-no-decision:"):
		detail := ""
		if _, rest, ok := strings.Cut(row.Why, ":"); ok {
			detail = strings.TrimSpace(rest)
		}
		row.Class = "waits on work"
		row.Where = "queue"
		row.HumanPhrase = "Classification declined to decide; retrying with expanded context"
		row.Why = "classification declined to decide; retrying with expanded context"
		if detail != "" {
			row.Why += ": " + detail
		}
		row.Mover = "drain; retry classification with expanded context"
	}
}

type waitingQuietState struct {
	Roadmaps   []string
	SyncedAt   time.Time
	IndexError string
}

func hasActiveOrOwnerRows(rows []waitingRow) bool {
	for _, row := range rows {
		if row.Class != "done" && row.Class != "parked" {
			return true
		}
	}
	return false
}

func readWaitingQuietState(r *store.Reader, questions vantage.QuestionSource, needIndexCheck bool) waitingQuietState {
	var qs waitingQuietState
	var syncTS string
	var syncPayload []byte
	if err := r.QueryRow(`SELECT ts, payload FROM events WHERE kind = 'item.sync' ORDER BY seq DESC LIMIT 1`).Scan(&syncTS, &syncPayload); err == nil {
		if t, parseErr := time.Parse(time.RFC3339Nano, syncTS); parseErr == nil {
			qs.SyncedAt = t
		} else if t, parseErr := time.Parse(time.RFC3339, syncTS); parseErr == nil {
			qs.SyncedAt = t
		}
		var payload struct {
			MirroredRoadmaps []string `json:"mirrored_roadmaps"`
		}
		if json.Unmarshal(syncPayload, &payload) == nil {
			qs.Roadmaps = payload.MirroredRoadmaps
		}
	}
	if needIndexCheck && questions != nil {
		if vq, ok := questions.(*vantage.VantageQuestions); ok {
			_, loaded := vq.LoadedIndex()
			if len(vq.Command) > 0 || loaded || !testing.Testing() {
				if _, err := vq.DocumentPresence(""); err != nil {
					qs.IndexError = err.Error()
				}
			}
		} else if _, err := questions.Document(""); err != nil {
			qs.IndexError = err.Error()
		}
	}
	return qs
}

func printWaiting(w io.Writer, rows []waitingRow) error {
	return printWaitingWithQuiet(w, rows, waitingQuietState{})
}

// maxTableCellRunes bounds one human-table detail cell so a single long obstacle
// or conflict string cannot make tabwriter pad every row to its width. JSON output
// is not bounded; it keeps the full detail.
const maxTableCellRunes = 160

// maxTableMoverRunes bounds the mover column. Mover text carries the next action,
// often a command with a store path, so it gets a wider cap than free-text detail.
const maxTableMoverRunes = 512

// escapeTableCell quotes control characters so one item stays one row.
func escapeTableCell(cell string) string {
	return strings.NewReplacer("\t", "\\t", "\n", "\\n", "\r", "\\r").Replace(cell)
}

// boundTableCell quotes control characters, then truncates the cell to limit
// runes, marking the cut with an ellipsis.
func boundTableCell(cell string, limit int) string {
	cell = escapeTableCell(cell)
	runes := []rune(cell)
	if len(runes) <= limit {
		return cell
	}
	return string(runes[:limit-1]) + "…"
}

func printWaitingWithQuiet(w io.Writer, rows []waitingRow, quiet waitingQuietState) error {
	var mainRows, owedRows []waitingRow
	for _, row := range rows {
		if row.Observation == "live-proof:owed" && len(row.OwedProofs) > 0 {
			owedRows = append(owedRows, row)
			continue
		}
		mainRows = append(mainRows, row)
	}
	rows = mainRows
	owner, parked, parkedScope, drain, design, active := 0, 0, 0, 0, 0, 0
	for _, row := range rows {
		if row.Class == "ready" || row.Class == "moving" {
			active++
			continue
		}
		if row.Class == "done" {
			continue
		}
		if row.Class == "parked" {
			parked++
			if strings.HasPrefix(row.Why, "intake-source-paused") {
				parkedScope++
			}
			continue
		}
		switch {
		case row.Observation == "pilot-pressure" && row.Class == "needs you":
			owner++
		case row.Observation == "post-landing:push" && row.Class == "needs you":
			if strings.HasPrefix(row.Mover, "owner;") {
				owner++
			} else {
				drain++
			}
		case (strings.HasPrefix(row.Mover, "owner; answer ") && strings.Contains(row.Mover, "#OQ-")) || ((strings.HasPrefix(row.Why, "obstacle-owner:") || strings.HasPrefix(row.Why, "obstacle-access:")) && strings.HasPrefix(row.Mover, "owner;")) || (strings.HasPrefix(row.Why, "condition-wait:") && row.Mover == "owner"):
			owner++
		case strings.HasPrefix(row.Mover, "design seat;") || strings.Contains(row.Mover, "design seat"):
			design++
		default:
			drain++
		}
	}
	if _, err := fmt.Fprintf(w, "summary: owner-waiting %d; parked %d; next [drain=%d, design seat=%d]\n", owner, parked, drain, design); err != nil {
		return err
	}
	if active == 0 && drain == 0 && design == 0 && owner > 0 {
		noun := "entries wait"
		if owner == 1 {
			noun = "entry waits"
		}
		if _, err := fmt.Fprintf(w, "no ordered work: %d %s on your rulings\n", owner, noun); err != nil {
			return err
		}
		for _, row := range rows {
			if len(row.QuestionRefs) > 0 {
				for _, q := range row.QuestionRefs {
					if _, err := fmt.Fprintf(w, "  open question: %s — %s\n", q.Ref, row.ItemID); err != nil {
						return err
					}
				}
			} else if strings.HasPrefix(row.Mover, "owner;") {
				if _, err := fmt.Fprintf(w, "  owner hold: %s — %s\n", row.ItemID, row.Mover); err != nil {
					return err
				}
			}
		}
	}
	if active == 0 && owner == 0 && drain == 0 && design == 0 && len(owedRows) == 0 {
		roadmapsText := "the mirrored roadmaps"
		if len(quiet.Roadmaps) > 0 {
			roadmapsText = strings.Join(quiet.Roadmaps, ", ")
		}
		switch {
		case quiet.IndexError != "":
			if _, err := fmt.Fprintf(w, "queue state unknown: the last sync could not read the planning index (%s).\nnext: tillr item sync\n", quiet.IndexError); err != nil {
				return err
			}
		case parked > 0 && parkedScope == parked:
			noun := "items"
			if parkedScope == 1 {
				noun = "item"
			}
			if _, err := fmt.Fprintf(w, "nothing draining, nothing needs you; %d %s parked by dispatch scope.\nnext: run tillr-drain dispatch-scope --all to resume roadmap items, or file an in-scope item.\n", parkedScope, noun); err != nil {
				return err
			}
		case parked > 0 && parkedScope > 0:
			iceboxCount := parked - parkedScope
			if _, err := fmt.Fprintf(w, "nothing draining, nothing needs you; %d parked by dispatch scope, %d parked in the Icebox of %s.\nnext: run tillr-drain dispatch-scope --all or move an entry out of the Icebox to start it.\n", parkedScope, iceboxCount, roadmapsText); err != nil {
				return err
			}
		case parked > 0:
			noun := "designs"
			if parked == 1 {
				noun = "design"
			}
			if _, err := fmt.Fprintf(w, "nothing draining, nothing needs you; %d %s parked in the Icebox of %s.\nnext: move an entry out of the Icebox to start it.\n", parked, noun, roadmapsText); err != nil {
				return err
			}
		default:
			synced := ""
			if !quiet.SyncedAt.IsZero() {
				synced = fmt.Sprintf(" (synced %s)", quiet.SyncedAt.UTC().Format("3:04 PM UTC"))
			}
			if _, err := fmt.Fprintf(w, "queue empty: every design %s routes is finished%s. Nothing needs you.\nnext: link a new design from %s.\n", roadmapsText, synced, roadmapsText); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			return nil
		}
	}
	if len(rows) > 0 {
		table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(table, "#\ttitle\titem_id\tclass\twhere\twhy\tmover\tsince"); err != nil {
			return err
		}
		for _, row := range rows {
			place := placeText(row.Place)
			// Quote control characters supplied by store text so one item stays one row.
			why := row.Why
			for _, change := range row.GraphChanges {
				why += "; " + change
			}
			for _, n := range row.DependencyNotices {
				shortSHA := n.TrunkSHA
				if len(shortSHA) > 7 {
					shortSHA = shortSHA[:7]
				}
				why += fmt.Sprintf("; notice: dependency %s changed at %s", n.DependencyDoc, shortSHA)
			}
			if row.Waited != "" {
				why += " (waited " + row.Waited + ")"
			}
			identity := row.ItemID
			label := row.Title
			if row.SplitPart != nil {
				if row.SplitPart.ParentTitle != "" {
					identity = fmt.Sprintf("%s (%s · part %s)", row.ItemID, row.SplitPart.ParentTitle, row.SplitPart.PartLabel)
				} else {
					identity = fmt.Sprintf("%s (part %s)", row.ItemID, row.SplitPart.PartLabel)
				}
				if label == "" {
					label = "part " + row.SplitPart.PartLabel
				}
			}
			if row.Document != "" {
				if label == "" {
					label = row.Document
				}
				identity = row.Document
			}
			if row.Observation != "" {
				label = row.Observation
				identity = row.Observation
			}
			if label == "" {
				label = identity
			}
			class := row.Class
			if class == "moving" && row.Position == "running" {
				class += " (running)"
			}
			mover := row.Mover
			if row.UnblockCommand != "" {
				mover += "; unblock: " + row.UnblockCommand
			}
			cells := []string{place, label, identity, class, row.Where, why, mover, row.Since}
			for i, cell := range cells {
				limit := maxTableCellRunes
				if i == 6 {
					limit = maxTableMoverRunes
				}
				cells[i] = boundTableCell(cell, limit)
			}
			if _, err := fmt.Fprintln(table, strings.Join(cells, "\t")); err != nil {
				return err
			}
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}
	if len(owedRows) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w, "\nOwed live proofs:"); err != nil {
		return err
	}
	owedTable := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(owedTable, "ITEM\tLANDED\tCRITERION\tCHECK\tWHERE\tCLASS\tMOVER\tWAITED"); err != nil {
		return err
	}
	for _, row := range owedRows {
		for _, op := range row.OwedProofs {
			landed := op.LandedSHA
			if len(landed) > 12 {
				landed = landed[:12]
			}
			check := op.LiveCheck
			if check == "" {
				check = "manual"
			} else if op.Environment != "" {
				check += " @ " + op.Environment
			}
			waited := row.Waited
			if waited == "" {
				waited = "-"
			}
			cells := []string{row.ItemID, landed, op.CriterionID, check, "live", row.Class, boundTableCell(op.Mover, maxTableMoverRunes), waited}
			for i, cell := range cells {
				cells[i] = escapeTableCell(cell)
			}
			if _, err := fmt.Fprintln(owedTable, strings.Join(cells, "\t")); err != nil {
				return err
			}
		}
	}
	return owedTable.Flush()
}

func printWaitingConditions(w io.Writer, groups []conditionHoldGroup) error {
	if _, err := fmt.Fprintln(w, "conditions:"); err != nil {
		return err
	}
	for _, g := range groups {
		var header string
		if g.ProbeConfigured {
			status := g.LastProbeStatus
			if status == "" {
				status = "pending"
			}
			details := ""
			if g.LastProbeAt != "" {
				details += "; last: " + g.LastProbeAt
			}
			if g.NextProbeAt != "" {
				details += "; next: " + g.NextProbeAt
			}
			header = fmt.Sprintf("  %s (%d waiting; mover: %s; probe: %s%s)", g.ConditionKey, len(g.Items), g.Mover, status, details)
		} else {
			header = fmt.Sprintf("  %s (%d waiting; mover: %s; clear: %s)", g.ConditionKey, len(g.Items), g.Mover, g.ClearCommand)
		}
		if _, err := fmt.Fprintln(w, header); err != nil {
			return err
		}
		if g.LastProbeDetail != "" {
			if _, err := fmt.Fprintf(w, "    probe result: %s\n", strings.Join(strings.Fields(g.LastProbeDetail), " ")); err != nil {
				return err
			}
		}
		for _, item := range g.Items {
			reason := strings.Join(strings.Fields(item.Reason), " ")
			if reason != "" {
				if _, err := fmt.Fprintf(w, "    %s\t%s\t%s\t%s\n", placeText(item.Place), item.ItemID, item.Source, reason); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintf(w, "    %s\t%s\t%s\n", placeText(item.Place), item.ItemID, item.Source); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func enrichWaitingLiveProofs(r *store.Reader, rows []waitingRow, root string, now time.Time) ([]waitingRow, error) {
	hasClaimClass, _, err := itemCriteriaColumns(r)
	if err != nil {
		if isMissingTable(err) {
			return rows, nil
		}
		return nil, err
	}
	if !hasClaimClass {
		return rows, nil
	}
	var hasLiveRun bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM item_criteria WHERE claim_class = 'live-run')`).Scan(&hasLiveRun); err != nil {
		return nil, err
	}
	if !hasLiveRun {
		return rows, nil
	}
	items, err := readItems(r)
	if err != nil {
		if isMissingTable(err) {
			return rows, nil
		}
		return nil, err
	}
	edgesByItem, err := readAllEdges(r)
	if err != nil {
		if isMissingTable(err) {
			return rows, nil
		}
		return nil, err
	}
	liveProofs, err := readLiveProofSnapshot(r, root, items, edgesByItem)
	if err != nil {
		return nil, err
	}
	if len(liveProofs.OwedByItem) == 0 && len(liveProofs.FailedByItem) == 0 {
		return rows, nil
	}
	for i := range rows {
		if rows[i].ItemID == "" {
			continue
		}
		flags := transitiveLiveProofFlags(edgesByItem, rows[i].ItemID, liveProofs)
		if len(flags) == 0 {
			continue
		}
		rows[i].LiveProofFlags = flags
		for _, f := range flags {
			verb := "owes"
			if f.Status == "failed" {
				verb = "failed"
			}
			tag := fmt.Sprintf("[flagged: %s %s live proof %s]", f.BlockerID, verb, f.CriterionID)
			if !strings.Contains(rows[i].Why, tag) {
				if rows[i].Why == "" {
					rows[i].Why = tag
				} else {
					rows[i].Why += " " + tag
				}
			}
		}
	}
	for _, q := range liveProofs.QueueOwed {
		class := "waits on the loop"
		switch q.LiveState {
		case "running":
			class = "moving"
		case "manual", "probe-error":
			class = "needs you"
		}
		checkLabel := q.LiveCheck
		if checkLabel == "" {
			checkLabel = "manual"
		}
		waited := ""
		if q.Since != "" {
			if t, parseErr := time.Parse(time.RFC3339Nano, q.Since); parseErr == nil {
				d := now.Sub(t).Round(time.Second)
				if d < 0 {
					d = 0
				}
				waited = d.String()
			}
		}
		rows = append(rows, waitingRow{
			Observation: "live-proof:owed",
			ItemID:      q.ItemID,
			Class:       class,
			Where:       "live",
			Why:         fmt.Sprintf("live-proof-owed: %s (%s)", strings.Join(q.CriterionIDs, ", "), checkLabel),
			Mover:       q.Mover,
			Since:       q.Since,
			Waited:      waited,
			ClassSource: "rule",
			OwedProofs:  liveProofs.OwedByItem[q.ItemID],
		})
	}
	return rows, nil
}

// Report the latest result of each action; a successful retry clears its warning.
// Structured push results name a mover; older outcomes keep the detail-based row.
func appendPostLandingWaiting(r *store.Reader, out []waitingRow) ([]waitingRow, error) {
	rows, err := r.Query(`WITH actions AS (
    SELECT seq, json_extract(payload,'$.action') AS action, object_id, json_extract(payload,'$.detail') AS detail, COALESCE(json_extract(payload,'$.what'),'') AS what,
      COALESCE(json_extract(payload,'$.kind'),'') AS state, payload, ts
    FROM events WHERE kind = 'drain.post-landing-action'
   ), latest AS (SELECT max(seq) AS seq FROM actions GROUP BY action)
   SELECT action, COALESCE(object_id,''), COALESCE(detail,''), what, state, payload, ts FROM actions JOIN latest USING(seq)
   WHERE detail <> '' OR (action = 'push' AND state <> '') ORDER BY action`)
	if isMissingTable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var action, tip, detail, what, state, payload string
		var ts int64
		if err := rows.Scan(&action, &tip, &detail, &what, &state, &payload, &ts); err != nil {
			return nil, err
		}
		if action == "push" && state != "" {
			if state == "push-ok" || state == "remote-sync-cleared" {
				continue
			}
			ev, err := parsePushEvent(payload, tip, ts)
			if err != nil {
				return nil, err
			}
			if class, mover, why, ok := ev.pushRow(); ok {
				out = append(out, waitingRow{Observation: "post-landing:push", Class: class, Where: "push", Why: why, Mover: mover, Since: ev.since(), ClassSource: "store"})
				continue
			}
		}
		if detail == "" {
			continue
		}
		why := "push failed"
		if action == "roll" {
			why = "running build is behind the trunk"
		}
		mover := "the next relevant landing"
		if what == settings.PushAfterPostGate {
			why = "push of the proved commit failed"
			mover = "the next heavy post-gate pass"
		}
		out = append(out, waitingRow{Observation: "post-landing:" + action, Class: "waits on work", Where: action,
			Why: why + " at " + tip + ": " + strings.Join(strings.Fields(detail), " "), Mover: mover, Since: "—", ClassSource: "store"})
	}
	return out, rows.Err()
}

func readWaitingLaneCapacityRows(ctx context.Context, path, loop string) ([]laneRow, error) {
	db, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var rows []laneRow
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		rows, err = assembleWaitingLaneCapacityRows(r, loop)
		return err
	})
	return rows, err
}

func assembleWaitingLaneCapacityRows(r *store.Reader, loop string) ([]laneRow, error) {
	lanes, err := readLanesIn(r, loop)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	configured, _ := readConfiguredSessionLanes(r)
	heldByLane, err := readHeldByLaneForOpenItems(r)
	if err != nil {
		return nil, err
	}
	lanes = ensureConfiguredStoreLanes(lanes, configured, heldByLane)
	seenRun := map[string]bool{}
	var leasedRunIDs []string
	for _, lane := range lanes {
		if lane.State != laneStateLeased {
			continue
		}
		runID := lane.RunID
		if len(lane.ActiveNodes) > 0 {
			runID = lane.ActiveNodes[0]
		}
		if runID != "" && !seenRun[runID] {
			seenRun[runID] = true
			leasedRunIDs = append(leasedRunIDs, runID)
		}
	}
	runs, err := readRunsByIDs(r, leasedRunIDs)
	if err != nil {
		return nil, err
	}
	rows := make([]laneRow, 0, len(lanes))
	for _, lane := range lanes {
		row := laneRow{LaneID: lane.LaneID, State: "idle", RunningNodes: len(lane.ActiveNodes)}
		var run storeRun
		if lane.State == laneStateLeased {
			if len(lane.ActiveNodes) > 0 {
				run = runs[lane.ActiveNodes[0]]
			} else {
				run = runs[lane.RunID]
			}
		}
		row.State = laneWorkState(lane, run)
		rows = append(rows, row)
	}
	applyLaneGroups(rows, configured, heldByLane)
	return rows, nil
}

func sqlPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func ensureEdgeStates(r *store.Reader, states map[string]string, edges []storeEdge, findings ...map[string]bool) error {
	if len(edges) == 0 {
		return nil
	}
	ids := make([]string, len(edges))
	for i, e := range edges {
		ids[i] = e.BlockedBy
	}
	return ensureItemStates(r, states, ids, findings...)
}

func ensureItemStates(r *store.Reader, states map[string]string, ids []string, findings ...map[string]bool) error {
	var findingOf map[string]bool
	if len(findings) > 0 {
		findingOf = findings[0]
	}
	var missing []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		if _, ok := states[id]; ok {
			continue
		}
		seen[id] = true
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return nil
	}
	findingCol := "0"
	if findingOf != nil {
		hasFinding, err := hasItemsColumn(r, "finding")
		if err != nil {
			return err
		}
		if hasFinding {
			findingCol = "COALESCE(finding, '') != ''"
		}
	}
	const chunk = 400
	for start := 0; start < len(missing); start += chunk {
		end := start + chunk
		if end > len(missing) {
			end = len(missing)
		}
		batch := missing[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(`SELECT item_id, state, `+findingCol+` FROM items WHERE item_id IN (`+sqlPlaceholders(len(batch))+`)`, args...)
		if err != nil {
			if isMissingTable(err) {
				return nil
			}
			return err
		}
		for rows.Next() {
			var id, state string
			var hasFinding bool
			if err := rows.Scan(&id, &state, &hasFinding); err != nil {
				rows.Close()
				return err
			}
			states[id] = state
			if findingOf != nil && hasFinding {
				findingOf[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	return nil
}

func conflictEvidenceText(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "EVIDENCE:"); ok {
			if ev := strings.TrimSpace(rest); ev != "" {
				return ev
			}
		}
	}
	return strings.TrimSpace(text)
}

func formatWaitingSettledConflict(itemID, filedBy, requestWords, bodyRef, runID, actor, evidence string, decisions []waitingCitedDecision) (string, string) {
	if actor == "" {
		actor = "owner"
	}
	ids := make([]string, 0, len(decisions))
	ownerIDs := make([]string, 0, len(decisions))
	ownerSources := make([]string, 0, len(decisions))
	seenSource := map[string]bool{}
	for _, d := range decisions {
		ids = append(ids, d.ID)
		if d.Authority == "owner" {
			ownerIDs = append(ownerIDs, d.ID)
			if d.Source != "" && !seenSource[d.Source] {
				seenSource[d.Source] = true
				ownerSources = append(ownerSources, d.Source)
			}
		}
	}
	idList := strings.Join(ids, ", ")

	var b strings.Builder
	fb := strings.TrimSpace(filedBy)
	if fb == "" {
		fb = "unrecorded"
	}
	if req := strings.TrimSpace(requestWords); req != "" {
		fmt.Fprintf(&b, "Request (%s): %s", fb, req)
	} else if ref := strings.TrimSpace(bodyRef); ref != "" {
		fmt.Fprintf(&b, "Document (%s): %s", fb, ref)
	} else {
		fmt.Fprintf(&b, "Request (%s): (no request_words or body_ref recorded)", fb)
	}

	b.WriteString("\nSettled decisions broken:")
	for _, d := range decisions {
		named := ""
		if d.NamedInRequest {
			named = " (named in request)"
		}
		fmt.Fprintf(&b, "\n  - %s [%s, %s]: %s%s", d.ID, d.Authority, d.Source, d.Summary, named)
	}

	ev := strings.TrimSpace(evidence)
	if ev == "" {
		ev = "(no evidence recorded)"
	}
	if runID != "" {
		fmt.Fprintf(&b, "\nWorker conflict (%s): %s", runID, ev)
	} else {
		fmt.Fprintf(&b, "\nWorker conflict: %s", ev)
	}

	closeCmd := fmt.Sprintf("tillr item close --item %s --by %s --reason %q", itemID, actor, "conflicts with "+idList)
	retryCmd := fmt.Sprintf("tillr drain retry --item %s --run %s --by %s --why %q", itemID, runID, actor, "deliver within "+idList)
	var supersede string
	if len(ownerIDs) > 0 {
		src := strings.Join(ownerSources, ", ")
		if src == "" {
			src = "the source document"
		}
		supersede = fmt.Sprintf("only the owner may supersede %s (record dated owner words in %s or tillr item decision supersede)", strings.Join(ownerIDs, ", "), src)
	} else {
		supersede = fmt.Sprintf("revising %s requires refiling or dispatching a design revision that explicitly names %s", idList, idList)
	}

	fmt.Fprintf(&b, "\nActions:\n  - Withdraw mistaken filing: %s\n  - Keep %s and clarify: %s\n  - Supersede %s: %s", closeCmd, idList, retryCmd, idList, supersede)
	return b.String(), strings.Join([]string{closeCmd, retryCmd, supersede}, "; ")
}

// waitingCause is the stage and normalized error of a post-run hold's cause statement,
// the part of tillr-drain's drain.hold-cause record the waiting face shows.
type waitingCause struct {
	Stage string `json:"stage"`
	Error string `json:"error"`
	RunID string `json:"run_id,omitempty"`
}

func unfinishedBlockers(r *store.Reader, defPtr *definition.Definition, itemID string, states map[string]string, itemKinds map[string]string, findings map[string]bool) ([]string, []string, error) {
	edges, err := readEdges(r, itemID)
	if err != nil && !isMissingTable(err) {
		return nil, nil, err
	}
	if err := ensureEdgeStates(r, states, edges, findings); err != nil {
		return nil, nil, err
	}
	var blockers, closedBlockers []string
	for _, edge := range edges {
		state := states[edge.BlockedBy]
		targetKind := itemKinds[edge.BlockedBy]
		if edge.Kind == edgeKindAfter {
			if waitingTerminalFor(defPtr, targetKind, state) {
				continue
			}
			blockers = append(blockers, edge.BlockedBy)
			continue
		}
		if waitingClosedFor(defPtr, targetKind, state) {
			if findings[edge.BlockedBy] {
				continue
			}
			closedBlockers = append(closedBlockers, edge.BlockedBy)
			continue
		}
		if waitingTerminalFor(defPtr, targetKind, state) {
			continue
		}
		blockers = append(blockers, edge.BlockedBy)
	}
	return blockers, closedBlockers, nil
}
