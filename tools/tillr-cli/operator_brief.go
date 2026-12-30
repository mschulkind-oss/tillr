package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	briefSchemaVersion = 1
	briefStoreTimeout  = 2 * time.Second
	briefFixerStallAge = 30 * time.Minute
)

type operatorBrief struct {
	SchemaVersion   int                 `json:"schema_version"`
	ContractVersion int                 `json:"contract_version"`
	GeneratedAt     string              `json:"generated_at"`
	EventHeadSeq    int64               `json:"event_head_seq"`
	Loop            briefLoop           `json:"loop"`
	Trunk           briefTrunk          `json:"trunk"`
	Capacity        briefCapacity       `json:"capacity"`
	Workers         []briefWorker       `json:"workers"`
	Queue           briefQueue          `json:"queue"`
	Alerts          briefAlerts         `json:"alerts"`
	AuthorityQueue  briefAuthorityQueue `json:"authority_queue"`
	WastedWork1H    briefWastedWork1H   `json:"wasted_work_1h"`
}

type briefLoop struct {
	Running        bool   `json:"running"`
	PID            int    `json:"pid"`
	BuildSHA       string `json:"build_sha"`
	RestartPending bool   `json:"restart_pending"`
	LastPassAt     string `json:"last_pass_at"`
	PassLagSeconds int64  `json:"pass_lag_seconds"`
	StoreHealthy   bool   `json:"store_healthy"`
	StoreError     string `json:"store_error"`
}

type briefActiveFixer struct {
	ItemID         string `json:"item_id"`
	State          string `json:"state"`
	Lane           string `json:"lane"`
	RunID          string `json:"run_id"`
	AgeSeconds     int64  `json:"age_seconds"`
	LastActivityAt string `json:"last_activity_at"`
	Stalled        bool   `json:"stalled"`
}

type briefTrunk struct {
	Health              string             `json:"health"`
	TipSHA              string             `json:"tip_sha"`
	GreenSHA            string             `json:"green_sha"`
	CommitsUnproved     int                `json:"commits_unproved"`
	FailingChecks       []string           `json:"failing_checks"`
	ProofRunning        bool               `json:"proof_running"`
	ProofStalledSeconds int64              `json:"proof_stalled_seconds"`
	ActiveFixers        []briefActiveFixer `json:"active_fixers"`
}

type briefCapacity struct {
	OrdinaryLimit       int      `json:"ordinary_limit"`
	OrdinaryRunning     int      `json:"ordinary_running"`
	ExpressRunning      int      `json:"express_running"`
	DrainingLanes       []string `json:"draining_lanes"`
	WorktreeBytes       int64    `json:"worktree_bytes"`
	WorktreeBudgetBytes int64    `json:"worktree_budget_bytes"`
}

type briefWorker struct {
	Lane           string `json:"lane"`
	ItemID         string `json:"item_id"`
	RunID          string `json:"run_id"`
	Seat           string `json:"seat"`
	PID            int    `json:"pid"`
	Alive          bool   `json:"alive"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
}

type briefQueueCounts struct {
	NotStarted int `json:"not_started"`
	InQueue    int `json:"in_queue"`
	Running    int `json:"running"`
	Blocked    int `json:"blocked"`
	Landed     int `json:"landed"`
	Closed     int `json:"closed"`
}

type briefBottleneck struct {
	ItemID        string `json:"item_id"`
	State         string `json:"state"`
	Seat          string `json:"seat"`
	Reason        string `json:"reason"`
	Mover         string `json:"mover"`
	WaitedSeconds int64  `json:"waited_seconds"`
}

type briefQueue struct {
	Counts      briefQueueCounts  `json:"counts"`
	Bottlenecks []briefBottleneck `json:"bottlenecks"`
}

type briefEscalatedAlert struct {
	AlertID         string `json:"alert_id"`
	RuleID          string `json:"rule_id"`
	Subject         string `json:"subject"`
	Rung            int    `json:"rung"`
	EscalatedTo     string `json:"escalated_to"`
	OpenedAt        string `json:"opened_at"`
	OccurrenceCount int64  `json:"occurrence_count"`
	RemedyCommand   string `json:"remedy_command"`
}

type briefAutoItemAlert struct {
	AlertID        string `json:"alert_id"`
	RuleID         string `json:"rule_id"`
	Subject        string `json:"subject"`
	ItemID         string `json:"item_id"`
	ItemState      string `json:"item_state"`
	Quiet          bool   `json:"quiet"`
	QuietWakeCause string `json:"quiet_wake_cause"`
	LastActivityAt string `json:"last_activity_at"`
}

type briefAlerts struct {
	LiveUnsettledCount       int                   `json:"live_unsettled_count"`
	HistoricalUnsettledCount int                   `json:"historical_unsettled_count"`
	Escalated                []briefEscalatedAlert `json:"escalated"`
	AutoItems                []briefAutoItemAlert  `json:"auto_items"`
}

type briefOwnerWait struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
	Since  string `json:"since"`
}

type briefWhaleAction struct {
	Kind             string `json:"kind"`
	PriorityRank     int    `json:"priority_rank"`
	ID               string `json:"id"`
	Summary          string `json:"summary"`
	SuggestedCommand string `json:"suggested_command"`
}

type briefAuthorityQueue struct {
	OwnerWaits   []briefOwnerWait   `json:"owner_waits"`
	WhaleActions []briefWhaleAction `json:"whale_actions"`
}

type briefWastedWork1H struct {
	GateMinutesPerLanding float64 `json:"gate_minutes_per_landing"`
	RegateCount           int     `json:"regate_count"`
	SquashConflicts       int     `json:"squash_conflicts"`
	TrunkRedMinutes       float64 `json:"trunk_red_minutes"`
	IdleWithReadyMinutes  float64 `json:"idle_with_ready_minutes"`
}

func runOperatorBrief(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr operator brief", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "emit machine-readable JSON")
	rootFlag := fs.String("root", ".", "repository root directory")
	storeFlag := fs.String("store", "", "path to the tillr state database (default <root>/.tillr/state.db)")
	rulesFlag := fs.String("rules", "", "path to the watch rules directory (default <root>/config/tillr/watch)")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr operator brief [--json] [--root <dir>] [--store <path>] [--rules <dir>]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr operator brief: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr operator brief: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}

	root := strings.TrimSpace(*rootFlag)
	if root == "" {
		fmt.Fprintln(stderr, "tillr operator brief: --root must not be empty")
		return record.ExitUsage
	}
	storePath := strings.TrimSpace(*storeFlag)
	if storePath == "" {
		storePath = filepath.Join(root, ".tillr", "state.db")
	}
	rulesDir := strings.TrimSpace(*rulesFlag)
	if rulesDir == "" {
		rulesDir = filepath.Join(root, "config", "tillr", "watch")
	}

	brief, exitCode := buildOperatorBrief(root, storePath, rulesDir, time.Now().UTC())

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(brief); err != nil {
			fmt.Fprintf(stderr, "tillr operator brief: encode json: %v\n", err)
			return record.ExitInternal
		}
		return exitCode
	}

	renderOperatorBriefText(stdout, brief)
	return exitCode
}

func newEmptyBrief(now time.Time) operatorBrief {
	stamp := buildstamp.Read()
	buildSHA := stamp.Revision
	if buildSHA == "" {
		buildSHA = stamp.GreenCommit
	}
	return operatorBrief{
		SchemaVersion:   briefSchemaVersion,
		ContractVersion: whaleContractVersion,
		GeneratedAt:     now.UTC().Format(time.RFC3339),
		Loop: briefLoop{
			BuildSHA: buildSHA,
		},
		Trunk: briefTrunk{
			Health:        "unproved",
			FailingChecks: make([]string, 0),
			ActiveFixers:  make([]briefActiveFixer, 0),
		},
		Capacity: briefCapacity{
			DrainingLanes: make([]string, 0),
		},
		Workers: make([]briefWorker, 0),
		Queue: briefQueue{
			Bottlenecks: make([]briefBottleneck, 0),
		},
		Alerts: briefAlerts{
			Escalated: make([]briefEscalatedAlert, 0),
			AutoItems: make([]briefAutoItemAlert, 0),
		},
		AuthorityQueue: briefAuthorityQueue{
			OwnerWaits:   make([]briefOwnerWait, 0),
			WhaleActions: make([]briefWhaleAction, 0),
		},
	}
}

func buildOperatorBrief(root, storePath, rulesDir string, now time.Time) (operatorBrief, int) {
	brief := newEmptyBrief(now)
	laneRoot := resolveBriefLaneRoot(root, storePath)

	// Run store-independent Git trunk inspection and bounded worktree size measurement
	// concurrently with the store read so neither can block or time out storeCtx.
	gitCtx, gitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer gitCancel()
	var trunk briefTrunk
	trunk.Health = "unproved"
	trunk.FailingChecks = make([]string, 0)
	trunk.ActiveFixers = make([]briefActiveFixer, 0)
	trunkDone := make(chan struct{})
	go func() {
		defer close(trunkDone)
		populateTrunkFromGit(gitCtx, root, "", &trunk)
	}()

	wtCtx, wtCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer wtCancel()
	var worktreeBytes int64
	wtDone := make(chan struct{})
	go func() {
		defer close(wtDone)
		worktreeBytes = measureWorktreeBytes(wtCtx, laneRoot)
	}()

	storeCtx, storeCancel := context.WithTimeout(context.Background(), briefStoreTimeout)
	defer storeCancel()

	s, err := store.OpenRead(storeCtx, storePath, store.WithBusyTimeout(briefStoreTimeout))
	if err != nil {
		<-trunkDone
		<-wtDone
		brief.Trunk = trunk
		brief.Loop.StoreHealthy = false
		brief.Loop.StoreError = err.Error()
		brief.Capacity.WorktreeBytes = worktreeBytes
		populateWorkersFromOS(storePath, &brief)
		return brief, record.ExitUsage
	}
	defer s.Close()

	// Verify the store is actually readable within the 2s deadline.
	var headSeq int64
	var hasAlertsTable bool
	if err := s.ReadTx(storeCtx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&headSeq); err != nil {
			return err
		}
		brief.EventHeadSeq = headSeq
		brief.Loop.StoreHealthy = true

		if err := populateLoopFromStore(r, storePath, now, &brief.Loop, &brief.Capacity); err != nil {
			return err
		}
		if err := populateWorkersAndCapacity(r, storePath, now, &brief); err != nil {
			return err
		}
		if err := populateFixersAndQueue(r, now, &brief); err != nil {
			return err
		}
		if err := populateAuthorityQueue(r, now, &brief.AuthorityQueue); err != nil {
			return err
		}
		addTrunkRedStallWhaleAction(root, &brief)
		if err := populateWastedWork1H(r, storePath, now, &brief.WastedWork1H); err != nil {
			return err
		}
		hasAlertsTable, _ = briefTableExists(r, "alert_episodes")
		return nil
	}); err != nil {
		<-trunkDone
		<-wtDone
		brief.Trunk = trunk
		brief.Loop.StoreHealthy = false
		brief.Loop.StoreError = err.Error()
		brief.Capacity.WorktreeBytes = worktreeBytes
		populateWorkersFromOS(storePath, &brief)
		return brief, record.ExitUsage
	}

	// Read watch alerts using watch.Evaluator (strictly read-only) when alert_episodes exists.
	if hasAlertsTable {
		if err := populateAlerts(storeCtx, s, root, rulesDir, &brief); err != nil {
			// If alert reading failed due to lock/timeout, degrade cleanly.
			if store.IsBusy(err) || errors.Is(err, context.DeadlineExceeded) {
				<-trunkDone
				<-wtDone
				brief.Trunk = trunk
				brief.Loop.StoreHealthy = false
				brief.Loop.StoreError = err.Error()
				brief.Capacity.WorktreeBytes = worktreeBytes
				return brief, record.ExitUsage
			}
		}
	}

	<-trunkDone
	<-wtDone
	// Preserve any ActiveFixers populated from the store while adopting Git trunk fields.
	trunk.ActiveFixers = brief.Trunk.ActiveFixers
	brief.Trunk = trunk
	brief.Capacity.WorktreeBytes = worktreeBytes
	if cfg, cfgErr := settings.Read(root); cfgErr == nil {
		brief.Capacity.WorktreeBudgetBytes = cfg.Worktrees.EffectiveDiskBudgetBytes(brief.Capacity.OrdinaryLimit)
	}

	return brief, record.ExitOK
}

func populateTrunkFromGit(ctx context.Context, root, storePath string, trunk *briefTrunk) {
	// Fast path: resolve git-common-dir and HEAD in one git call, and refs/tillr/green in one call.
	// Only invoke heavy.ReadStatusForBranch when heavy proof files exist under <common-dir>/tillr-gate.
	if out, err := heavy.GitOutput(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir", "HEAD"); err == nil {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) >= 2 {
			commonDir := strings.TrimSpace(lines[0])
			headSHA := strings.TrimSpace(lines[1])
			gateDir := filepath.Join(commonDir, "tillr-gate")
			_, hasHeavy := os.Stat(filepath.Join(gateDir, "heavy.json"))
			_, hasRunning := os.Stat(filepath.Join(gateDir, heavy.RunningLockFile))
			if os.IsNotExist(hasHeavy) && os.IsNotExist(hasRunning) {
				trunk.TipSHA = headSHA
				if greenOut, gErr := heavy.GitOutput(ctx, root, "for-each-ref", "--format=%(objectname)", heavy.GreenRef); gErr == nil {
					trunk.GreenSHA = strings.TrimSpace(greenOut)
				}
				if trunk.GreenSHA != "" && trunk.GreenSHA == trunk.TipSHA {
					trunk.Health = "green"
					trunk.CommitsUnproved = 0
				} else {
					trunk.Health = "unproved"
					if trunk.GreenSHA != "" && trunk.TipSHA != "" {
						if rawCount, cErr := heavy.GitOutput(ctx, root, "rev-list", "--count", trunk.GreenSHA+".."+trunk.TipSHA); cErr == nil {
							if n, pErr := strconv.Atoi(strings.TrimSpace(rawCount)); pErr == nil {
								trunk.CommitsUnproved = n
							}
						}
					} else if trunk.TipSHA != "" {
						if rawCount, cErr := heavy.GitOutput(ctx, root, "rev-list", "--count", trunk.TipSHA); cErr == nil {
							if n, pErr := strconv.Atoi(strings.TrimSpace(rawCount)); pErr == nil {
								trunk.CommitsUnproved = n
							}
						}
					}
				}
				return
			}
		}
	}

	trunkBranch := ""
	if cfg, err := settings.Read(root); err == nil {
		trunkBranch = cfg.TrunkBranch()
	}
	if hs, err := heavy.ReadStatusForBranch(ctx, root, storePath, trunkBranch); err == nil {
		trunk.TipSHA = hs.TipCommit
		trunk.GreenSHA = hs.GreenCommit
		trunk.FailingChecks = make([]string, 0, len(hs.FailingChecks))
		for _, fc := range hs.FailingChecks {
			trunk.FailingChecks = append(trunk.FailingChecks, fc.CheckID)
		}
		if strings.HasPrefix(hs.Detail, "running") {
			trunk.ProofRunning = true
		}
		switch {
		case hs.Result == "red" || len(hs.FailingChecks) > 0:
			trunk.Health = "red"
		case hs.GreenCommit != "" && (hs.AtGreen || hs.GreenCommit == hs.TipCommit):
			trunk.Health = "green"
		default:
			trunk.Health = "unproved"
		}
		if hs.GreenCommit != "" && hs.TipCommit != "" && hs.GreenCommit != hs.TipCommit {
			if rawCount, err := heavy.GitOutput(ctx, root, "rev-list", "--count", hs.GreenCommit+".."+hs.TipCommit); err == nil {
				if n, err := strconv.Atoi(strings.TrimSpace(rawCount)); err == nil {
					trunk.CommitsUnproved = n
				}
			} else {
				trunk.CommitsUnproved = hs.LandingsSince
			}
		} else if hs.GreenCommit == "" && hs.TipCommit != "" {
			if rawCount, err := heavy.GitOutput(ctx, root, "rev-list", "--count", hs.TipCommit); err == nil {
				if n, err := strconv.Atoi(strings.TrimSpace(rawCount)); err == nil {
					trunk.CommitsUnproved = n
				}
			}
		} else {
			trunk.CommitsUnproved = 0
		}
		return
	}

	// Fallback if heavy.ReadStatusForBranch couldn't read settings or green ref.
	if head, err := heavy.GitOutput(ctx, root, "rev-parse", "HEAD"); err == nil {
		trunk.TipSHA = head
	}
	if green, err := heavy.Green(ctx, root); err == nil {
		trunk.GreenSHA = green
	}
	if trunk.GreenSHA != "" && trunk.GreenSHA == trunk.TipSHA {
		trunk.Health = "green"
		trunk.CommitsUnproved = 0
	} else {
		trunk.Health = "unproved"
	}
}

func populateWorkersFromOS(storePath string, brief *operatorBrief) {
	resolved, err := presence.StoreIdentity(storePath)
	if err != nil {
		return
	}
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		return
	}
	uid := uint32(os.Geteuid())
	self := os.Getpid()
	wantStore := "TILLR_LOOP_STORE=" + resolved
	pids := map[string]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		raw, err := presence.RunProcessEnvironment(filepath.Join("/proc", entry.Name()), uid)
		if err != nil {
			continue
		}
		var runID string
		var hasStore bool
		for _, kv := range bytes.Split(raw, []byte{0}) {
			s := string(kv)
			if s == wantStore {
				hasStore = true
			} else if strings.HasPrefix(s, "TILLR_RUN_ID=") {
				runID = strings.TrimPrefix(s, "TILLR_RUN_ID=")
			}
		}
		if hasStore && runID != "" {
			if prev, ok := pids[runID]; !ok || pid < prev {
				pids[runID] = pid
			}
		}
	}
	if len(pids) == 0 {
		return
	}
	runIDs := make([]string, 0, len(pids))
	for runID := range pids {
		runIDs = append(runIDs, runID)
	}
	sort.Strings(runIDs)
	for _, runID := range runIDs {
		brief.Workers = append(brief.Workers, briefWorker{
			RunID: runID,
			PID:   pids[runID],
			Alive: true,
		})
	}
}

func resolveBriefLaneRoot(root, storePath string) string {
	if root != "" {
		if cfg, err := settings.Read(root); err == nil && cfg.Drain.LaneRootSet && cfg.Drain.LaneRoot != "" {
			if filepath.IsAbs(cfg.Drain.LaneRoot) {
				return cfg.Drain.LaneRoot
			}
			return filepath.Join(root, cfg.Drain.LaneRoot)
		}
	}
	storeDir := filepath.Dir(storePath)
	legacy := filepath.Join(storeDir, "lanes")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return filepath.Join(storeDir, "items")
}

func measureWorktreeBytes(ctx context.Context, laneRoot string) int64 {
	if laneRoot == "" || ctx.Err() != nil {
		return 0
	}
	entries, err := os.ReadDir(laneRoot)
	if err != nil {
		return 0
	}
	var total int64
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		if !entry.IsDir() {
			continue
		}
		itemDir := filepath.Join(laneRoot, entry.Name())
		for _, sub := range []string{"worktree", "scratch"} {
			if ctx.Err() != nil {
				break
			}
			_ = filepath.WalkDir(filepath.Join(itemDir, sub), func(_ string, d fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return filepath.SkipAll
				}
				if err != nil || d.IsDir() {
					return nil
				}
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
				return nil
			})
		}
	}
	return total
}

func briefTableExists(r *store.Reader, table string) (bool, error) {
	var count int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func briefTableHasColumn(r *store.Reader, table, col string) (bool, error) {
	rows, err := r.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

func renderOperatorBriefText(w io.Writer, b operatorBrief) {
	fmt.Fprintf(w, "Whale Briefing (schema_version=%d, contract_version=%d, generated_at=%s, event_head_seq=%d)\n\n",
		b.SchemaVersion, b.ContractVersion, b.GeneratedAt, b.EventHeadSeq)

	// 1. escalate_meta_alarms
	fmt.Fprintln(w, "## 1. escalate_meta_alarms")
	fmt.Fprintf(w, "  loop: running=%v pid=%d build_sha=%s restart_pending=%v pass_lag=%ds store_healthy=%v\n",
		b.Loop.Running, b.Loop.PID, b.Loop.BuildSHA, b.Loop.RestartPending, b.Loop.PassLagSeconds, b.Loop.StoreHealthy)
	if !b.Loop.StoreHealthy && b.Loop.StoreError != "" {
		fmt.Fprintf(w, "  store_error: %s\n", b.Loop.StoreError)
	}
	fmt.Fprintf(w, "  alerts: live_unsettled=%d historical_unsettled=%d escalated=%d\n",
		b.Alerts.LiveUnsettledCount, b.Alerts.HistoricalUnsettledCount, len(b.Alerts.Escalated))
	for _, e := range b.Alerts.Escalated {
		fmt.Fprintf(w, "  - [%s] rule=%s subject=%s rung=%d occurrences=%d\n",
			e.AlertID, e.RuleID, e.Subject, e.Rung, e.OccurrenceCount)
	}
	fmt.Fprintln(w)

	// 2. trunk_and_fixers
	fmt.Fprintln(w, "## 2. trunk_and_fixers")
	fmt.Fprintf(w, "  trunk: health=%s tip=%s green=%s unproved=%d proof_running=%v failing_checks=%v\n",
		b.Trunk.Health, b.Trunk.TipSHA, b.Trunk.GreenSHA, b.Trunk.CommitsUnproved, b.Trunk.ProofRunning, b.Trunk.FailingChecks)
	for _, f := range b.Trunk.ActiveFixers {
		fmt.Fprintf(w, "  - fixer %s state=%s lane=%s run=%s age=%ds stalled=%v\n",
			f.ItemID, f.State, f.Lane, f.RunID, f.AgeSeconds, f.Stalled)
	}
	fmt.Fprintln(w)

	// 3. owner_waits
	fmt.Fprintln(w, "## 3. owner_waits")
	for _, ow := range b.AuthorityQueue.OwnerWaits {
		fmt.Fprintf(w, "  - [%s] %s: %s (since %s)\n", ow.Kind, ow.ID, ow.Reason, ow.Since)
	}
	fmt.Fprintln(w)

	// 4. whale_actions
	fmt.Fprintln(w, "## 4. whale_actions")
	for _, wa := range b.AuthorityQueue.WhaleActions {
		fmt.Fprintf(w, "  - [%s] %s: %s -> %s\n", wa.Kind, wa.ID, wa.Summary, wa.SuggestedCommand)
	}
	for _, ai := range b.Alerts.AutoItems {
		fmt.Fprintf(w, "  - auto_item %s rule=%s item=%s (%s) quiet=%v wake=%s\n",
			ai.AlertID, ai.RuleID, ai.ItemID, ai.ItemState, ai.Quiet, ai.QuietWakeCause)
	}
	fmt.Fprintln(w)

	// 5. queue_bottlenecks
	fmt.Fprintln(w, "## 5. queue_bottlenecks")
	fmt.Fprintf(w, "  counts: not_started=%d in_queue=%d running=%d blocked=%d landed=%d closed=%d\n",
		b.Queue.Counts.NotStarted, b.Queue.Counts.InQueue, b.Queue.Counts.Running, b.Queue.Counts.Blocked, b.Queue.Counts.Landed, b.Queue.Counts.Closed)
	for _, bn := range b.Queue.Bottlenecks {
		fmt.Fprintf(w, "  - %s (%s, seat=%s) reason=%s mover=%s waited=%ds\n",
			bn.ItemID, bn.State, bn.Seat, bn.Reason, bn.Mover, bn.WaitedSeconds)
	}
	fmt.Fprintln(w)

	// 6. capacity_scaling
	fmt.Fprintln(w, "## 6. capacity_scaling")
	fmt.Fprintf(w, "  capacity: ordinary=%d/%d express_running=%d draining=%v worktree_bytes=%d\n",
		b.Capacity.OrdinaryRunning, b.Capacity.OrdinaryLimit, b.Capacity.ExpressRunning, b.Capacity.DrainingLanes, b.Capacity.WorktreeBytes)
	fmt.Fprintf(w, "  workers: %d\n", len(b.Workers))
	for _, wk := range b.Workers {
		fmt.Fprintf(w, "  - lane=%s item=%s run=%s seat=%s pid=%d alive=%v elapsed=%ds\n",
			wk.Lane, wk.ItemID, wk.RunID, wk.Seat, wk.PID, wk.Alive, wk.ElapsedSeconds)
	}
	fmt.Fprintf(w, "  wasted_work_1h: gate_min_per_landing=%.2f regates=%d squash_conflicts=%d trunk_red_min=%.2f idle_with_ready_min=%.2f\n",
		b.WastedWork1H.GateMinutesPerLanding, b.WastedWork1H.RegateCount, b.WastedWork1H.SquashConflicts, b.WastedWork1H.TrunkRedMinutes, b.WastedWork1H.IdleWithReadyMinutes)
}

func addTrunkRedStallWhaleAction(root string, brief *operatorBrief) {
	if brief == nil || len(brief.Queue.Bottlenecks) == 0 {
		return
	}
	var parked int
	checkSet := map[string]bool{}
	for _, b := range brief.Queue.Bottlenecks {
		if !strings.HasPrefix(b.Reason, "trunk-already-red:") {
			continue
		}
		parked++
		rest := strings.TrimSpace(strings.TrimPrefix(b.Reason, "trunk-already-red:"))
		if idx := strings.Index(rest, "("); idx >= 0 {
			rest = strings.TrimSpace(rest[:idx])
		}
		for _, part := range strings.Split(rest, ",") {
			if id := strings.TrimSpace(part); id != "" {
				checkSet[id] = true
			}
		}
	}
	if parked == 0 {
		return
	}
	checks := make([]string, 0, len(checkSet))
	for id := range checkSet {
		checks = append(checks, id)
	}
	sort.Strings(checks)
	readsByCheck := readCheckReadsMap(root, checkSet)
	var readsDesc []string
	for _, id := range checks {
		if rs := readsByCheck[id]; len(rs) > 0 {
			readsDesc = append(readsDesc, fmt.Sprintf("%s reads [%s]", id, strings.Join(rs, ", ")))
		}
	}
	summary := fmt.Sprintf("%d item(s) parked behind trunk-already-red (%s)", parked, strings.Join(checks, ", "))
	if len(readsDesc) > 0 {
		summary += "; " + strings.Join(readsDesc, "; ")
	}
	summary += "; narrow reads, split oversized check, or enable decouple_trunk: true in config/tillr/gate-policy.json"
	brief.AuthorityQueue.WhaleActions = append(brief.AuthorityQueue.WhaleActions, briefWhaleAction{
		Kind:             "trunk-red-stall",
		PriorityRank:     len(brief.AuthorityQueue.WhaleActions) + 1,
		ID:               "trunk-red-stall",
		Summary:          summary,
		SuggestedCommand: "tillr doctor --root " + root,
	})
}

func readCheckReadsMap(root string, want map[string]bool) map[string][]string {
	out := map[string][]string{}
	if root == "" || len(want) == 0 {
		return out
	}
	entries, err := os.ReadDir(filepath.Join(root, "tools", "gate", "checks"))
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", entry.Name()))
		if err != nil {
			continue
		}
		var decl struct {
			ID    string   `json:"id"`
			Reads []string `json:"reads"`
		}
		if json.Unmarshal(raw, &decl) == nil && want[decl.ID] && len(decl.Reads) > 0 {
			out[decl.ID] = decl.Reads
		}
	}
	return out
}
