package itemmeta

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// SQLExecutor is satisfied by *sql.DB and *sql.Tx so test builders can seed
// item rows inside an existing transaction or directly on a database.
type SQLExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// SeedCriterion describes one criterion row to seed alongside a SeedItem.
type SeedCriterion struct {
	CriterionID string
	Text        string
	State       string
	ClaimClass  string
}

// SeedItem describes an item row and its criteria and dependency edges for tests.
type SeedItem struct {
	ItemID          string
	Title           string
	BodyRef         string
	State           string
	WaitingOn       *WaitingOn
	UnderlyingState string
	CloseReason     string
	DesignDoc       string
	AllowedPaths    []string
	Rank            string
	Seat            string
	Workflow        string
	WorkflowArgs    string
	JudgeMode       string
	Finding         string
	IntakeSource    string
	Express         bool
	Exclusive       bool
	UpdatedAt       int64
	Criteria        []SeedCriterion
	BlockedBy       []string
	After           []string
	Replace         bool
	Ignore          bool
}

var itemTableDDLs = []string{
	`CREATE TABLE IF NOT EXISTS items (
		item_id TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		body_ref TEXT,
		state TEXT NOT NULL,
		design_doc TEXT,
		updated_at INTEGER,
		event_seq INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE TABLE IF NOT EXISTS item_criteria (
		item_id TEXT NOT NULL,
		criterion_id TEXT NOT NULL,
		text TEXT NOT NULL,
		state TEXT NOT NULL,
		PRIMARY KEY (item_id, criterion_id)
	)`,
	`CREATE TABLE IF NOT EXISTS item_edges (
		item_id TEXT NOT NULL,
		blocked_by TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'blocked_by',
		PRIMARY KEY (item_id, blocked_by, kind)
	)`,
}

var itemTableColumns = []struct {
	table, col, def string
}{
	{"item_criteria", "claim_class", "TEXT NOT NULL DEFAULT 'verification-only'"},
	{"item_criteria", "live_check", "TEXT NOT NULL DEFAULT ''"},
	{"item_edges", "kind", "TEXT NOT NULL DEFAULT 'blocked_by'"},
	{"items", "allowed_paths", "TEXT NOT NULL DEFAULT ''"},
	{"items", "rank", "TEXT NOT NULL DEFAULT ''"},
	{"items", "seat", "TEXT NOT NULL DEFAULT ''"},
	{"items", "prose", "TEXT NOT NULL DEFAULT ''"},
	{"items", "express", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "exclusive", "INTEGER NOT NULL DEFAULT 0"},
	{"items", "task", "TEXT NOT NULL DEFAULT ''"},
	{"items", "judge_mode", "TEXT NOT NULL DEFAULT ''"},
	{"items", "workflow", "TEXT NOT NULL DEFAULT ''"},
	{"items", "workflow_args", "TEXT NOT NULL DEFAULT ''"},
	{"items", "waiting_on", "TEXT NOT NULL DEFAULT ''"},
	{"items", "underlying_state", "TEXT NOT NULL DEFAULT ''"},
	{"items", "close_reason", "TEXT NOT NULL DEFAULT ''"},
	{"items", "closed_at", "TEXT NOT NULL DEFAULT ''"},
	{"items", "closed_by", "TEXT NOT NULL DEFAULT ''"},
	{"items", "closed_from", "TEXT NOT NULL DEFAULT ''"},
	{"items", "lifecycle_reason", "TEXT NOT NULL DEFAULT ''"},
	{"items", "lifecycle_by", "TEXT NOT NULL DEFAULT ''"},
	{"items", "resolves_via", "TEXT NOT NULL DEFAULT ''"},
	{"items", "finding", "TEXT NOT NULL DEFAULT ''"},
	{"items", "intake_source", "TEXT NOT NULL DEFAULT ''"},
	{"items", "due_at", "INTEGER"},
	{"items", "recur_interval_ms", "INTEGER"},
	{"items", "timeout_ms", "INTEGER NOT NULL DEFAULT 0"},
}

// EnsureItemTables creates the item tables and additive columns if absent,
// without registering schemas globally.
func EnsureItemTables(exec SQLExecutor) error {
	for _, ddl := range itemTableDDLs {
		if _, err := exec.Exec(ddl); err != nil {
			return err
		}
	}
	for _, c := range itemTableColumns {
		_, err := exec.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.table, c.col, c.def))
		if err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// SeedItems ensures item tables exist and inserts test items, criteria, and
// dependency edges through item's own column encoding.
func SeedItems(exec SQLExecutor, items ...SeedItem) error {
	if err := EnsureItemTables(exec); err != nil {
		return fmt.Errorf("ensuring item tables: %w", err)
	}
	for _, it := range items {
		if err := it.Insert(exec); err != nil {
			return err
		}
	}
	return nil
}

// Insert writes this SeedItem and its criteria and edges into exec.
func (s SeedItem) Insert(exec SQLExecutor) error {
	if s.ItemID == "" {
		return fmt.Errorf("SeedItem requires ItemID")
	}
	state := s.State
	if state == "" {
		state = StateInQueue
	}
	title := s.Title
	if title == "" {
		title = s.ItemID
	}
	allowedPaths := ""
	if s.AllowedPaths != nil {
		raw, err := json.Marshal(s.AllowedPaths)
		if err != nil {
			return fmt.Errorf("encoding allowed_paths for %s: %w", s.ItemID, err)
		}
		allowedPaths = string(raw)
	}
	waitingOn := ""
	if s.WaitingOn != nil {
		raw, err := json.Marshal(s.WaitingOn)
		if err != nil {
			return fmt.Errorf("encoding waiting_on for %s: %w", s.ItemID, err)
		}
		waitingOn = string(raw)
	}
	express := 0
	if s.Express {
		express = 1
	}
	exclusive := 0
	if s.Exclusive {
		exclusive = 1
	}
	insertState := state
	needsMove := insertState != StateInQueue && insertState != StateNotStarted
	if needsMove {
		insertState = StateInQueue
	}
	verb := "INSERT"
	if s.Ignore {
		verb = "INSERT OR IGNORE"
	}
	var err error
	if s.Replace {
		_, err = exec.Exec(
			`INSERT INTO items (
				item_id, title, body_ref, state, waiting_on, underlying_state, close_reason,
				design_doc, allowed_paths, rank, seat, workflow, workflow_args, judge_mode,
				finding, intake_source, express, exclusive, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(item_id) DO UPDATE SET
				title = excluded.title, body_ref = excluded.body_ref, state = excluded.state,
				waiting_on = excluded.waiting_on, underlying_state = excluded.underlying_state,
				close_reason = excluded.close_reason, design_doc = excluded.design_doc,
				allowed_paths = excluded.allowed_paths, rank = excluded.rank, seat = excluded.seat,
				workflow = excluded.workflow, workflow_args = excluded.workflow_args,
				judge_mode = excluded.judge_mode, finding = excluded.finding,
				intake_source = excluded.intake_source, express = excluded.express,
				exclusive = excluded.exclusive, updated_at = excluded.updated_at`,
			s.ItemID, title, s.BodyRef, insertState, waitingOn, s.UnderlyingState, s.CloseReason,
			s.DesignDoc, allowedPaths, s.Rank, s.Seat, s.Workflow, s.WorkflowArgs, s.JudgeMode,
			s.Finding, s.IntakeSource, express, exclusive, s.UpdatedAt,
		)
	} else {
		_, err = exec.Exec(
			verb+` INTO items (
				item_id, title, body_ref, state, waiting_on, underlying_state, close_reason,
				design_doc, allowed_paths, rank, seat, workflow, workflow_args, judge_mode,
				finding, intake_source, express, exclusive, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.ItemID, title, s.BodyRef, insertState, waitingOn, s.UnderlyingState, s.CloseReason,
			s.DesignDoc, allowedPaths, s.Rank, s.Seat, s.Workflow, s.WorkflowArgs, s.JudgeMode,
			s.Finding, s.IntakeSource, express, exclusive, s.UpdatedAt,
		)
	}
	if err != nil {
		return fmt.Errorf("inserting item %s: %w", s.ItemID, err)
	}
	if needsMove {
		if _, err := exec.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, s.ItemID); err != nil {
			return fmt.Errorf("moving seeded item %s to %s: %w", s.ItemID, state, err)
		}
	}
	cVerb := verb
	if s.Replace {
		cVerb = "INSERT OR REPLACE"
	}
	for _, c := range s.Criteria {
		cState := c.State
		if cState == "" {
			cState = "pending"
		}
		claimClass := c.ClaimClass
		if claimClass == "" {
			claimClass = "verification-only"
		}
		if _, err := exec.Exec(
			cVerb+` INTO item_criteria (item_id, criterion_id, text, state, claim_class) VALUES (?, ?, ?, ?, ?)`,
			s.ItemID, c.CriterionID, c.Text, cState, claimClass,
		); err != nil {
			return fmt.Errorf("inserting criterion %s/%s: %w", s.ItemID, c.CriterionID, err)
		}
	}
	for _, dep := range s.BlockedBy {
		if _, err := exec.Exec(
			verb+` INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, 'blocked_by')`,
			s.ItemID, dep,
		); err != nil {
			return fmt.Errorf("inserting blocked_by edge %s->%s: %w", s.ItemID, dep, err)
		}
	}
	for _, dep := range s.After {
		if _, err := exec.Exec(
			verb+` INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, 'after')`,
			s.ItemID, dep,
		); err != nil {
			return fmt.Errorf("inserting after edge %s->%s: %w", s.ItemID, dep, err)
		}
	}
	return nil
}
