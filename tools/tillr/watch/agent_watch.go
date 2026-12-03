package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// RuleSourceAgentWatch is the origin of a rule compiled from an ad-hoc agent
// watch rather than loaded from a rule file.
const RuleSourceAgentWatch = "agent_watch"

// agentWatchesDDL holds the ad-hoc watches of a standalone state file: one row
// per watch, its source and condition as spec_json, and retired_at set once a
// --once watch's notice has been confirmed.
const agentWatchesDDL = `
CREATE TABLE IF NOT EXISTS agent_watches (
 watch_id TEXT PRIMARY KEY,
 owner_handle TEXT NOT NULL,
 once INTEGER NOT NULL DEFAULT 0,
 spec_json TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 retired_at INTEGER
);
`

// AgentWatchSpec is what `add` records: one source (exactly one of Jsonl, Log,
// GitRepo, Pid, PidFile or LockFile) and the condition to report. It compiles
// to the same Rule a [[rule]] table loads to.
type AgentWatchSpec struct {
	Jsonl      string `json:"jsonl,omitempty"`
	Log        string `json:"log,omitempty"`
	Matches    string `json:"matches,omitempty"`
	GitRepo    string `json:"git_repo,omitempty"`
	Pid        int64  `json:"pid,omitempty"`
	PidFile    string `json:"pid_file,omitempty"`
	LockFile   string `json:"lock_file,omitempty"`
	Where      string `json:"where,omitempty"`
	ClearWhere string `json:"clear_where,omitempty"`
	Pattern    string `json:"pattern,omitempty"`
	Window     string `json:"window,omitempty"`
	Threshold  int64  `json:"threshold,omitempty"`
	GroupBy    string `json:"group_by,omitempty"`
	Severity   string `json:"severity,omitempty"`
	Note       string `json:"note,omitempty"`
}

// AgentWatch is one ad-hoc watch row.
type AgentWatch struct {
	ID        string         `json:"id"`
	Owner     string         `json:"owner"`
	Once      bool           `json:"once"`
	Spec      AgentWatchSpec `json:"spec"`
	CreatedAt time.Time      `json:"created_at"`
	RetiredAt *time.Time     `json:"retired_at,omitempty"`
}

// Active reports whether the watch is still evaluated.
func (w AgentWatch) Active() bool { return w.RetiredAt == nil }

// SourceType names the source the spec watches.
func (s AgentWatchSpec) SourceType() string {
	switch {
	case s.Jsonl != "":
		return RuleSourceTypeJSONL
	case s.Log != "":
		return RuleSourceTypeLog
	case s.GitRepo != "":
		return RuleSourceTypeGit
	}
	return RuleSourceTypeProcess
}

// Rule compiles the spec into a validated Rule: it builds the [[rule]] table
// the spec stands for and loads it through the loader a standing rule file
// uses, so expressions, patterns and sources are checked identically.
func (s AgentWatchSpec) Rule(id, owner string) (Rule, error) {
	if id == "" || len(id) > 128 {
		return Rule{}, errors.New("a watch id must be 1 to 128 bytes")
	}
	if !isValidReceiver(owner) {
		return Rule{}, fmt.Errorf("owner %q is not a <role> handle", owner)
	}
	sources := 0
	source := map[string]any{}
	for _, set := range []bool{s.Jsonl != "", s.Log != "", s.GitRepo != "", s.Pid != 0, s.PidFile != "", s.LockFile != ""} {
		if set {
			sources++
		}
	}
	if sources != 1 {
		return Rule{}, errors.New("name exactly one source: --jsonl, --log, --git-repo, --pid, --pid-file or --lock-file")
	}
	if s.Matches != "" && s.Log == "" {
		return Rule{}, errors.New("--matches applies only to --log")
	}
	reads := map[string]any{}
	pattern, groupBy := s.Pattern, s.GroupBy
	if pattern == "" {
		pattern = PredicateMatch
	}
	if groupBy == "" {
		groupBy = "global"
	}
	where := s.Where
	switch s.SourceType() {
	case RuleSourceTypeJSONL:
		source["type"], source["path"] = RuleSourceTypeJSONL, s.Jsonl
		kinds := whereEventKinds(s.Where, s.ClearWhere)
		if len(kinds) == 0 {
			return Rule{}, errors.New(`--jsonl reads named event kinds: name one in --where or --clear-where, such as --where 'event.kind == "build.failed"'`)
		}
		reads["events"] = kinds
	case RuleSourceTypeLog:
		source["type"], source["path"] = RuleSourceTypeLog, s.Log
		if s.Matches != "" {
			if _, err := regexp.Compile(s.Matches); err != nil {
				return Rule{}, fmt.Errorf("--matches: %w", err)
			}
			source["match"] = s.Matches
		}
		reads["events"] = []string{"line"}
	case RuleSourceTypeGit:
		source["type"], source["repo"] = RuleSourceTypeGit, s.GitRepo
		reads["events"] = []string{"ref.updated"}
	default:
		source["type"] = RuleSourceTypeProcess
		switch {
		case s.Pid != 0:
			source["pid"] = s.Pid
		case s.PidFile != "":
			source["pid_file"] = s.PidFile
		default:
			source["lock_file"] = s.LockFile
		}
		reads["events"], reads["projections"] = []string{"process.exited"}, []string{ProcessProjection}
		if where == "" {
			where = "process.alive == false"
		}
	}
	when := map[string]any{"pattern": pattern, "group_by": groupBy}
	if where != "" {
		when["match"] = where
	}
	if s.ClearWhere != "" {
		when["clear_when"] = s.ClearWhere
	}
	switch window := s.Window; {
	case window != "":
		when["window"] = window
	case s.ClearWhere == "" || pattern != PredicateMatch:
		when["window"] = "1h"
	}
	if s.Threshold != 0 {
		when["threshold"] = s.Threshold
	} else if slices.Contains([]string{CountInWindow, ConsecutiveCount, AlternatingPair}, pattern) {
		when["threshold"] = int64(1)
	}
	severity := s.Severity
	if severity == "" {
		severity = "warning"
	}
	summary := strings.TrimSpace(s.Note)
	if summary == "" {
		summary = "Ad-hoc watch " + id + " fired."
	}
	table := map[string]any{
		"id": id, "severity": severity, "source": source, "reads": reads, "when": when,
		"guidance": map[string]any{
			"summary": strings.ReplaceAll(strings.ReplaceAll(summary, "{{", "{ {"), "}}", "} }"),
			"check":   []string{"Read the observation behind this watch."},
			"do":      []string{"Act on it, then confirm with `seen --through <seq>`."},
		},
		"delivery": map[string]any{"remediation": RemediationEscalate, "receiver": owner},
	}
	data, err := toml.Marshal(map[string]any{"rule": []any{table}})
	if err != nil {
		return Rule{}, err
	}
	rules, err := LoadStandaloneRuleDocument("agent watch "+id, data)
	if err != nil {
		return Rule{}, err
	}
	if len(rules) != 1 {
		return Rule{}, errors.New("an agent watch compiles to exactly one rule")
	}
	rules[0].origin = RuleSourceAgentWatch
	return rules[0], nil
}

// AddAgentWatch validates w, compiling its spec as the rule it stands for,
// and records it. A watch id already in use is refused. Sources already
// watched by another active watch must be the same source, because one run
// reads one source.
func AddAgentWatch(ctx context.Context, st WatchState, w AgentWatch) error {
	rule, err := w.Spec.Rule(w.ID, w.Owner)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(w.Spec)
	if err != nil {
		return err
	}
	now := w.CreatedAt
	if now.IsZero() {
		now = time.Now()
	}
	return st.WriteState(ctx, func(tx StateWriter) error {
		active, err := ActiveAgentWatchRules(tx)
		if err != nil {
			return err
		}
		for _, other := range active {
			if other.ID == w.ID {
				return fmt.Errorf("watch %q already exists", w.ID)
			}
			if !sameRuleSource(other.Source, rule.Source) {
				return fmt.Errorf("watch %q reads a different source than active watch %q; one state file reads one source, so drop %q or use another --state file", w.ID, other.ID, other.ID)
			}
		}
		var exists int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM agent_watches WHERE watch_id = ?`, w.ID).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return fmt.Errorf("watch %q already exists (retired); drop it first", w.ID)
		}
		_, err = tx.Exec(`INSERT INTO agent_watches (watch_id, owner_handle, once, spec_json, created_at) VALUES (?, ?, ?, ?, ?)`,
			w.ID, w.Owner, w.Once, string(raw), now.UnixMilli())
		return err
	})
}

func sameRuleSource(a, b RuleSource) bool {
	x, _ := json.Marshal(a.Config)
	y, _ := json.Marshal(b.Config)
	return a.Type == b.Type && string(x) == string(y)
}

// DropAgentWatch deletes the watch id, answering an error when none exists.
func DropAgentWatch(ctx context.Context, st WatchState, id string) error {
	return st.WriteState(ctx, func(tx StateWriter) error {
		res, err := tx.Exec(`DELETE FROM agent_watches WHERE watch_id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no watch %q", id)
		}
		return nil
	})
}

// EditAgentWatch validates and updates an existing active watch in place,
// preserving created_at, existing alert_episodes, and foreground_delivery
// cursor state. Unknown or retired watches are refused, and active watches must
// still share one source.
func EditAgentWatch(ctx context.Context, st WatchState, w AgentWatch) error {
	rule, err := w.Spec.Rule(w.ID, w.Owner)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(w.Spec)
	if err != nil {
		return err
	}
	return st.WriteState(ctx, func(tx StateWriter) error {
		var retired sql.NullInt64
		err := tx.QueryRow(`SELECT retired_at FROM agent_watches WHERE watch_id = ?`, w.ID).Scan(&retired)
		if errors.Is(err, sql.ErrNoRows) || isMissingTableError(err, "agent_watches") {
			return fmt.Errorf("no watch %q", w.ID)
		}
		if err != nil {
			return err
		}
		if retired.Valid {
			return fmt.Errorf("watch %q is retired and cannot be edited", w.ID)
		}
		active, err := ActiveAgentWatchRules(tx)
		if err != nil {
			return err
		}
		for _, other := range active {
			if other.ID == w.ID {
				continue
			}
			if !sameRuleSource(other.Source, rule.Source) {
				return fmt.Errorf("watch %q reads a different source than active watch %q; one state file reads one source, so drop %q or use another --state file", w.ID, other.ID, other.ID)
			}
		}
		res, err := tx.Exec(`UPDATE agent_watches SET owner_handle = ?, once = ?, spec_json = ? WHERE watch_id = ? AND retired_at IS NULL`,
			w.Owner, w.Once, string(raw), w.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("no active watch %q", w.ID)
		}
		return nil
	})
}

// ReadAgentWatches lists the watches in creation order, only the active ones
// unless includeRetired. A state without the table has none.
func ReadAgentWatches(rd StateQuerier, includeRetired bool) ([]AgentWatch, error) {
	query := `SELECT watch_id, owner_handle, once, spec_json, created_at, retired_at FROM agent_watches`
	if !includeRetired {
		query += ` WHERE retired_at IS NULL`
	}
	rows, err := rd.Query(query + ` ORDER BY created_at, watch_id`)
	if err != nil {
		if isMissingTableError(err, "agent_watches") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []AgentWatch
	for rows.Next() {
		var w AgentWatch
		var once bool
		var spec string
		var created int64
		var retired sql.NullInt64
		if err := rows.Scan(&w.ID, &w.Owner, &once, &spec, &created, &retired); err != nil {
			return nil, err
		}
		w.Once, w.CreatedAt = once, time.UnixMilli(created)
		if retired.Valid {
			t := time.UnixMilli(retired.Int64)
			w.RetiredAt = &t
		}
		if err := json.Unmarshal([]byte(spec), &w.Spec); err != nil {
			return nil, fmt.Errorf("watch %q: spec_json: %w", w.ID, err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ActiveAgentWatchRules compiles every active watch into the Rule it stands
// for, in creation order. A retired watch is excluded.
func ActiveAgentWatchRules(rd StateQuerier) ([]Rule, error) {
	watches, err := ReadAgentWatches(rd, false)
	if err != nil {
		return nil, err
	}
	rules := make([]Rule, 0, len(watches))
	for _, w := range watches {
		r, err := w.Spec.Rule(w.ID, w.Owner)
		if err != nil {
			return nil, fmt.Errorf("watch %q: %w", w.ID, err)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// retireConfirmedAgentWatches retires each active --once watch of owner whose
// opening notice is at or before the owner's confirmed seen cursor. Printing a
// notice moves shown_seq only, so it never retires a watch.
func retireConfirmedAgentWatches(tx StateWriter, owner string, seen int64, now time.Time) error {
	t := noticeTables(tx)
	ok, err := tableExists(tx, "agent_watches")
	if err != nil || !ok {
		return err
	}
	_, err = tx.Exec(`UPDATE agent_watches SET retired_at = ?
 WHERE once = 1 AND retired_at IS NULL AND owner_handle = ?
   AND EXISTS (SELECT 1 FROM alert_episodes a JOIN `+t.Events+` n ON n.object_id = a.alert_id
               WHERE a.rule_id = agent_watches.watch_id AND n.kind = ? AND n.seq <= ?)`,
		now.UnixMilli(), owner, openedKind, seen)
	return err
}

// whereEventKinds lists the event kinds the expressions compare event.kind
// with, in first-seen order. An expression that does not parse names none; the
// rule loader reports it.
func whereEventKinds(exprs ...string) []string {
	var kinds []string
	for _, text := range exprs {
		exp, err := ParseExpression(text)
		if err != nil || exp == nil {
			continue
		}
		for _, cmp := range exp.eventComparisons {
			if cmp.field != "kind" || (cmp.op != "==" && cmp.op != "in") {
				continue
			}
			for _, kind := range cmp.values {
				if !slices.Contains(kinds, kind) {
					kinds = append(kinds, kind)
				}
			}
		}
	}
	return kinds
}
