package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE obs_events (
  obs_id      TEXT PRIMARY KEY,
  seq         INTEGER NOT NULL,
  kind        TEXT NOT NULL,
  ts_start    TEXT NOT NULL,
  ts_end      TEXT,
  duration_ms INTEGER,
  seam        TEXT,
  run_id      TEXT,
  lane_id     TEXT,
  item_id     TEXT,
  tick_id     TEXT,
  session_id  TEXT,
  route_id    TEXT,
  span_id     TEXT,
  summary     TEXT,
  payload     TEXT NOT NULL DEFAULT '{}',
  source      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX obs_events_run  ON obs_events(run_id, kind, ts_start);

CREATE TABLE runs_index (
  run_id      TEXT PRIMARY KEY,
  lane_id     TEXT,
  item_id     TEXT,
  backend     TEXT,
  store_state TEXT,
  exit_code   INTEGER,
  started_at  INTEGER,
  finished_at INTEGER,
  log_path    TEXT,
  log_state   TEXT,
  proc_path   TEXT,
  proc_state  TEXT,
  git_path    TEXT,
  git_state   TEXT,
  brief_path  TEXT,
  fence_path  TEXT,
  base_sha    TEXT,
  head_sha    TEXT,
  tree_sha    TEXT,
  detail      TEXT NOT NULL DEFAULT ''
);

CREATE TABLE claim_checks (
  claim_id            TEXT PRIMARY KEY,
  run_id              TEXT NOT NULL,
  lane_id             TEXT,
  item_id             TEXT,
  claim_kind          TEXT NOT NULL,
  claim_text          TEXT NOT NULL,
  observed_status     TEXT NOT NULL
    CHECK (observed_status IN ('verified','disproved','unverified')),
  discrepancy_reason  TEXT NOT NULL DEFAULT '',
  evidence_span_ids   TEXT NOT NULL DEFAULT '[]',
  last_dir_edit_at    TEXT,
  observed_at         TEXT NOT NULL
);

CREATE TABLE run_usage (
  run_id         TEXT PRIMARY KEY,
  lane_id        TEXT,
  route_id       TEXT,
  backend        TEXT,
  usage_source   TEXT NOT NULL,
  record_path    TEXT,
  tokens_total   INTEGER,
  tokens_in      INTEGER,
  tokens_cache_r INTEGER,
  tokens_out     INTEGER,
  tokens_think   INTEGER,
  cost_usd       REAL,
  model_name     TEXT
);
`

type RunMeta struct {
	RunID      string  `json:"run_id"`
	LaneID     *string `json:"lane_id"`
	ItemID     *string `json:"item_id"`
	Backend    *string `json:"backend"`
	StoreState *string `json:"store_state"`
	ExitCode   *int64  `json:"exit_code"`
	StartedAt  *int64  `json:"started_at"`
	FinishedAt *int64  `json:"finished_at"`
	LogPath    *string `json:"log_path"`
	LogState   *string `json:"log_state"`
	ProcPath   *string `json:"proc_path"`
	ProcState  *string `json:"proc_state"`
	GitPath    *string `json:"git_path"`
	GitState   *string `json:"git_state"`
	BriefPath  *string `json:"brief_path"`
	FencePath  *string `json:"fence_path"`
	BaseSHA    *string `json:"base_sha"`
	HeadSHA    *string `json:"head_sha"`
	TreeSHA    *string `json:"tree_sha"`
	Detail     string  `json:"detail"`
}

type RunSources struct {
	Log         string
	Proc        string
	RunRecord   string
	BaseSHA     string
	Brief       string
	Fence       string
	GatePlan    string
	GateVerdict string
}

type Corpus struct {
	TraceRoot string
	StorePath string
	LoopRoot  string
	DB        *sql.DB

	storeRunsCache map[string]StoreRun
	runDirsCache   map[string][]string
	storeState     string
	storeDetail    string
}

func newCorpus(traceRoot, storePath, loopDir string) (*Corpus, error) {
	if loopDir == "" {
		loopDir = filepath.Join(filepath.Dir(storePath), "loop")
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Corpus{
		TraceRoot: traceRoot,
		StorePath: storePath,
		LoopRoot:  loopDir,
		DB:        db,
	}, nil
}

func (c *Corpus) Close() {
	if c.DB != nil {
		_ = c.DB.Close()
		c.DB = nil
	}
}

func (c *Corpus) runDirs() map[string][]string {
	if c.runDirsCache == nil {
		found := make(map[string][]string)
		for _, root := range []string{c.LoopRoot, filepath.Join(c.TraceRoot, "runs")} {
			entries, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if entry.IsDir() {
					name := entry.Name()
					found[name] = append(found[name], filepath.Join(root, name))
				}
			}
		}
		c.runDirsCache = found
	}
	return c.runDirsCache
}

func (c *Corpus) storeRuns() (map[string]StoreRun, error) {
	if c.storeRunsCache == nil {
		store := openStore(c.StorePath)
		defer store.Close()
		c.storeState = store.State
		c.storeDetail = store.Detail
		runs, err := store.runs()
		if err != nil {
			return nil, err
		}
		m := make(map[string]StoreRun)
		for _, r := range runs {
			m[r.RunID] = r
		}
		c.storeRunsCache = m
	}
	return c.storeRunsCache, nil
}

func (c *Corpus) runIDs(limit int) ([]string, error) {
	sr, err := c.storeRuns()
	if err != nil {
		return nil, err
	}
	dirs := c.runDirs()
	seen := make(map[string]bool)
	var all []string
	for k := range sr {
		seen[k] = true
		all = append(all, k)
	}
	for k := range dirs {
		if !seen[k] {
			seen[k] = true
			all = append(all, k)
		}
	}

	started := func(runID string) int64 {
		if row, ok := sr[runID]; ok && row.StartedAt != nil && *row.StartedAt != 0 {
			return *row.StartedAt
		}
		var maxMtime int64
		for _, d := range dirs[runID] {
			if info, err := os.Stat(d); err == nil {
				ms := info.ModTime().UnixMilli()
				if ms > maxMtime {
					maxMtime = ms
				}
			}
		}
		return maxMtime
	}

	sort.Slice(all, func(i, j int) bool {
		si, sj := started(all[i]), started(all[j])
		if si != sj {
			return si > sj
		}
		return all[i] > all[j]
	})

	if limit > 0 && len(all) > limit {
		return all[:limit], nil
	}
	return all, nil
}

func (c *Corpus) known(runID string) (bool, error) {
	sr, err := c.storeRuns()
	if err != nil {
		return false, err
	}
	if _, ok := sr[runID]; ok {
		return true, nil
	}
	_, ok := c.runDirs()[runID]
	return ok, nil
}

func (c *Corpus) logPath(runID string, dirs []string, storeRow *StoreRun) string {
	var named string
	if storeRow != nil {
		refs := parseArtifactRefs(storeRow.ArtifactRefs)
		named = resolveRecordedArtifactPath(refs["log"], filepath.Dir(c.StorePath), filepath.Dir(c.LoopRoot))
	}
	if named != "" && fileExists(named) {
		return named
	}
	var fallback string
	if len(dirs) > 0 {
		fallback = runArtifact(dirs, runID+".log")
	}
	if fallback != "" && (fileExists(fallback) || named == "") {
		return fallback
	}
	return named
}

func (c *Corpus) runSources(runID string) (RunSources, error) {
	dirs := c.runDirs()[runID]
	srMap, err := c.storeRuns()
	if err != nil {
		return RunSources{}, err
	}
	var storeRowPtr *StoreRun
	if sr, ok := srMap[runID]; ok {
		storeRowPtr = &sr
	}
	loopDir := filepath.Join(c.LoopRoot, runID)
	return RunSources{
		Log:         c.logPath(runID, dirs, storeRowPtr),
		Proc:        runArtifact(dirs, "proc-exec.jsonl"),
		RunRecord:   runArtifact(dirs, "run.record.json"),
		BaseSHA:     runArtifact(dirs, "base_sha"),
		Brief:       runArtifact(dirs, "brief.md"),
		Fence:       runArtifact(dirs, "fence.txt"),
		GatePlan:    filepath.Join(loopDir, "gate.plan.json"),
		GateVerdict: filepath.Join(loopDir, "gate.verdict.json"),
	}, nil
}

func (c *Corpus) load(runIDs []string, kinds map[string]bool, claims bool) error {
	if _, err := c.storeRuns(); err != nil {
		return err
	}
	c.syncUnreadableStore()
	runSet := make(map[string]bool, len(runIDs))
	for _, runID := range runIDs {
		runSet[runID] = true
		if err := c.derive(runID, kinds, claims); err != nil {
			return err
		}
	}
	return c.tickDecisions(runSet)
}

var parseRunLogFn = parseRunLog

func (c *Corpus) derive(runID string, kinds map[string]bool, claims bool) error {
	srMap, err := c.storeRuns()
	if err != nil {
		return err
	}
	var storeRow *StoreRun
	if sr, ok := srMap[runID]; ok {
		storeRow = &sr
	}
	trace := &TraceContext{RunID: runID}
	if storeRow != nil {
		trace.LaneID = storeRow.LaneID
		trace.ItemID = storeRow.ItemID
	}
	dirs := c.runDirs()[runID]
	sources, err := c.runSources(runID)
	if err != nil {
		return err
	}
	runRec := parseRunRecord(sources.RunRecord)
	if storeRow != nil && storeRow.Backend != nil && *storeRow.Backend != "" {
		trace.Backend = storeRow.Backend
	} else if runRec.Backend != nil && *runRec.Backend != "" {
		trace.Backend = runRec.Backend
	}
	if trace.LaneID == nil && runRec.LaneID != nil && *runRec.LaneID != "" {
		trace.LaneID = runRec.LaneID
	}

	turnsOnly := kinds != nil && !claims && (len(kinds) == 0 || (len(kinds) == 1 && kinds["llm.turn"]))
	var logParsed Parsed
	func() {
		defer func() {
			if r := recover(); r != nil {
				logParsed = Parsed{
					Rows:   newRows("run-log", sources.Log),
					State:  "unreadable",
					Detail: fmt.Sprintf("panic: %v", r),
				}
			}
		}()
		logParsed = parseRunLogFn(sources.Log, trace, turnsOnly)
	}()
	c.insertRows(logParsed.Rows)

	var procParsed Parsed
	if turnsOnly {
		procParsed = Parsed{Rows: newRows("skip", ""), State: "unread", Detail: "not read for this answer"}
	} else {
		procParsed = parseProcExec(sources.Proc, trace)
		c.insertRows(procParsed.Rows)
		for _, gatePath := range []string{sources.GatePlan, sources.GateVerdict} {
			if fileExists(gatePath) {
				gp := parseGateRecord(gatePath, trace)
				c.insertRows(gp.Rows)
			}
		}
	}

	if logParsed.State == "missing" || logParsed.State == "unreadable" || logParsed.State == "corrupt" {
		c.insertUnreadable(trace, "run-log", sources.Log, fmt.Sprintf("%s: %s", logParsed.State, logParsed.Detail))
	}
	if procParsed.State == "unreadable" || procParsed.State == "corrupt" {
		c.insertUnreadable(trace, "proc-exec.jsonl", sources.Proc, procParsed.State)
	}

	var baseSHA *string
	if sources.BaseSHA != "" && fileExists(sources.BaseSHA) {
		if raw, err := os.ReadFile(sources.BaseSHA); err == nil {
			s := strings.TrimSpace(string(raw))
			if s != "" {
				baseSHA = &s
			}
		}
	}

	var detailBits []string
	if logParsed.Detail != "" {
		detailBits = append(detailBits, logParsed.Detail)
	}
	if storeRow == nil {
		detailBits = append(detailBits, "no store row for this run")
	}

	storeState := "unrecorded"
	var backend *string
	var exitCode, startedAt, finishedAt *int64
	if storeRow != nil {
		if storeRow.State != nil && *storeRow.State != "" {
			storeState = *storeRow.State
		}
		backend = storeRow.Backend
		exitCode = storeRow.ExitCode
		startedAt = storeRow.StartedAt
		finishedAt = storeRow.FinishedAt
	}

	var logPathPtr, procPathPtr *string
	if sources.Log != "" {
		lp := sources.Log
		logPathPtr = &lp
	}
	if sources.Proc != "" {
		pp := sources.Proc
		procPathPtr = &pp
	}

	gitState := GitRetired
	logState := logParsed.State
	procState := procParsed.State

	meta := RunMeta{
		RunID:      runID,
		LaneID:     trace.LaneID,
		ItemID:     trace.ItemID,
		Backend:    backend,
		StoreState: &storeState,
		ExitCode:   exitCode,
		StartedAt:  startedAt,
		FinishedAt: finishedAt,
		LogPath:    logPathPtr,
		LogState:   &logState,
		ProcPath:   procPathPtr,
		ProcState:  &procState,
		GitPath:    nil,
		GitState:   &gitState,
		BriefPath:  existingArtifact(dirs, "brief.md"),
		FencePath:  existingArtifact(dirs, "fence.txt"),
		BaseSHA:    baseSHA,
		Detail:     strings.Join(detailBits, "; "),
	}

	_, _ = c.DB.Exec(
		"INSERT OR REPLACE INTO runs_index (run_id, lane_id, item_id, backend, store_state,"+
			" exit_code, started_at, finished_at, log_path, log_state, proc_path, proc_state,"+
			" git_path, git_state, brief_path, fence_path, base_sha, head_sha, tree_sha, detail)"+
			" VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
		meta.RunID, meta.LaneID, meta.ItemID, meta.Backend, meta.StoreState,
		meta.ExitCode, meta.StartedAt, meta.FinishedAt, meta.LogPath, meta.LogState,
		meta.ProcPath, meta.ProcState, meta.GitPath, meta.GitState, meta.BriefPath,
		meta.FencePath, meta.BaseSHA, meta.HeadSHA, meta.TreeSHA, meta.Detail,
	)

	c.insertRunUsage(runID, trace, sources, runRec, logParsed)

	if claims {
		for _, cl := range verifyRun(c.DB, meta, logParsed.Summary) {
			_, _ = c.DB.Exec(
				"INSERT OR REPLACE INTO claim_checks (claim_id, run_id, lane_id,"+
					" item_id, claim_kind, claim_text, observed_status,"+
					" discrepancy_reason, evidence_span_ids, last_dir_edit_at,"+
					" observed_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)",
				cl.ClaimID, cl.RunID, cl.LaneID, cl.ItemID, cl.ClaimKind, cl.ClaimText,
				cl.ObservedStatus, cl.DiscrepancyReason, cl.EvidenceSpanIDs,
				cl.LastDirEditAt, cl.ObservedAt,
			)
		}
	}

	if kinds != nil {
		wanted := make([]string, 0, len(kinds)+1)
		hasUnreadable := false
		for k := range kinds {
			wanted = append(wanted, k)
			if k == Unreadable {
				hasUnreadable = true
			}
		}
		if !hasUnreadable {
			wanted = append(wanted, Unreadable)
		}
		sort.Strings(wanted)
		marks := strings.Repeat("?,", len(wanted))
		marks = marks[:len(marks)-1]
		args := make([]any, 0, len(wanted)+1)
		args = append(args, runID)
		for _, w := range wanted {
			args = append(args, w)
		}
		_, _ = c.DB.Exec(
			fmt.Sprintf("DELETE FROM obs_events WHERE run_id = ? AND kind NOT IN (%s)", marks),
			args...,
		)
	}
	return nil
}

func (c *Corpus) insertRows(rows *Rows) {
	if rows == nil || len(rows.Rows) == 0 {
		return
	}
	tx, err := c.DB.Begin()
	if err != nil {
		return
	}
	stmt, err := tx.Prepare(
		"INSERT OR REPLACE INTO obs_events (obs_id, seq, kind, ts_start, ts_end," +
			" duration_ms, seam, run_id, lane_id, item_id, tick_id, session_id," +
			" route_id, span_id, summary, payload, source)" +
			" VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
	)
	if err != nil {
		_ = tx.Rollback()
		return
	}
	defer stmt.Close()
	for _, r := range rows.Rows {
		_, _ = stmt.Exec(
			r.ObsID, r.Seq, r.Kind, r.TsStart, r.TsEnd, r.DurationMs, r.Seam,
			r.RunID, r.LaneID, r.ItemID, r.TickID, r.SessionID, r.RouteID,
			r.SpanID, r.Summary, r.Payload, r.Source,
		)
	}
	_ = tx.Commit()
}

func (c *Corpus) insertUnreadable(trace *TraceContext, artifact, path, reason string) {
	rows := newRows("unreadable", path)
	rows.addUnreadable(trace, artifact, path, reason)
	c.insertRows(rows)
}

func (c *Corpus) tickDecisions(runIDs map[string]bool) error {
	store := openStore(c.StorePath)
	defer store.Close()
	if store.State == "missing" {
		return nil
	}
	dispatches, err := store.dispatches()
	if err != nil {
		return err
	}
	for _, d := range dispatches {
		if d.RunID == nil || !runIDs[*d.RunID] {
			continue
		}
		payload := marshalJSONNoEscape(map[string]any{
			"outcome": d.Action,
			"reason":  d.Reason,
		})
		sum := truncateRunes(strings.TrimSpace(d.Action+" "+d.Reason), ExcerptMax)
		_, _ = c.DB.Exec(
			"INSERT OR REPLACE INTO obs_events (obs_id, seq, kind, ts_start,"+
				" run_id, lane_id, item_id, span_id, summary, payload, source)"+
				" VALUES (?,?,?,?,?,?,?,?,?,?,?)",
			"obs-dispatch-"+d.DecisionID, -1, "tick.decision",
			isoFromIntMs(d.DispatchedAt), *d.RunID, d.LaneID, d.ItemID,
			d.DecisionID, sum, payload, c.StorePath,
		)
	}
	return nil
}

func (c *Corpus) syncUnreadableStore() {
	if fileExists(c.StorePath) {
		return
	}
	payload := marshalJSONNoEscape(map[string]any{
		"artifact": "state.db",
		"path":     c.StorePath,
		"reason":   "absent",
	})
	_, _ = c.DB.Exec(
		"INSERT OR REPLACE INTO obs_events (obs_id, seq, kind, ts_start, run_id,"+
			" span_id, summary, payload, source) VALUES (?,?,?,?,?,?,?,?,?)",
		"obs-store-"+Unreadable, 0, Unreadable, nowISO(), "unattributed",
		"unreadable-store", fmt.Sprintf("store: unreadable (no store at %s)", c.StorePath),
		payload, c.StorePath,
	)
}

func (c *Corpus) insertRunUsage(runID string, trace *TraceContext, sources RunSources, runRec RunRecordUsage, logParsed Parsed) {
	var routeID *string
	if runRec.Route != nil && *runRec.Route != "" {
		routeID = runRec.Route
	} else if logParsed.Rows != nil {
		for _, r := range logParsed.Rows.Rows {
			if r.Kind == "llm.turn" && r.RouteID != nil && *r.RouteID != "" {
				routeID = r.RouteID
				break
			}
		}
	}

	usageSource := "none"
	var recordPath *string
	var tokTotal, tokIn, tokCacheR, tokOut, tokThink *int64
	var costUSD *float64
	var models []string

	if runRec.Present {
		usageSource = "run_record"
		rp := sources.RunRecord
		recordPath = &rp
		tokTotal = runRec.Tokens
		tokIn = runRec.TokensIn
		tokCacheR = runRec.CacheRead
		tokOut = runRec.TokensOut
		costUSD = runRec.CostUSD
		models = runRec.Models
		if len(models) == 0 {
			models = logParsed.Summary.Models
		}
	} else if logParsed.Summary.HasTokens || logParsed.Summary.HasCost {
		usageSource = "log"
		if logParsed.Summary.HasTokens {
			ti := logParsed.Summary.TokensIn
			tcr := logParsed.Summary.CacheRead
			to := logParsed.Summary.TokensOut
			tt := logParsed.Summary.Reasoning
			total := ti + to + tcr + logParsed.Summary.CacheWrite + tt
			tokTotal = &total
			tokIn = &ti
			tokCacheR = &tcr
			tokOut = &to
			tokThink = &tt
		}
		if logParsed.Summary.HasCost {
			cu := logParsed.Summary.CostUSD
			costUSD = &cu
		}
		models = logParsed.Summary.Models
	}

	var modelName *string
	if len(models) > 1 {
		m := "mixed"
		modelName = &m
	} else if len(models) == 1 {
		m := models[0]
		modelName = &m
	}

	_, _ = c.DB.Exec(
		"INSERT OR REPLACE INTO run_usage (run_id, lane_id, route_id, backend,"+
			" usage_source, record_path, tokens_total, tokens_in, tokens_cache_r,"+
			" tokens_out, tokens_think, cost_usd, model_name)"+
			" VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
		runID, trace.LaneID, routeID, trace.Backend, usageSource, recordPath,
		tokTotal, tokIn, tokCacheR, tokOut, tokThink, costUSD, modelName,
	)
}
