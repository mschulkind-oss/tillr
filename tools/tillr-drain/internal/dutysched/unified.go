package dutysched

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

// Scheduler evaluates every declared duty from one durable pass.
type Scheduler struct {
	Root      string
	StorePath string
	Now       func() time.Time
	Deliver   Deliver
}

// StepResult summarizes one unified pass.
type StepResult struct {
	Outputs   []Output
	NextDelay time.Duration
}

// Step loads all duty loop definitions, reads durable facts once, and records
// one coalesced decision for each responsibility. It never dispatches work.
func (s *Scheduler) Step(ctx context.Context) (StepResult, error) {
	if s.Now == nil {
		s.Now = func() time.Time { return time.Now().UTC() }
	}
	configs, err := loops.LoadDir(filepath.Join(s.Root, "config", "tillr", "loops"))
	if err != nil {
		return StepResult{NextDelay: 5 * time.Minute}, fmt.Errorf("dutysched: load configs: %w", err)
	}
	ws, err := store.Open(ctx, s.StorePath, true)
	if err != nil {
		return StepResult{NextDelay: 5 * time.Minute}, fmt.Errorf("dutysched: open store: %w", err)
	}
	defer ws.Close()
	now := s.Now().UTC()
	var result StepResult
	for _, cfg := range configs {
		if cfg.Responsibility == "" {
			continue
		}
		def, err := definitionFromConfig(cfg)
		if err != nil {
			return result, err
		}
		facts, err := readFacts(ctx, ws, cfg.Responsibility)
		if err != nil {
			return result, err
		}
		lastProgress, attached, err := readDutyState(ctx, ws, cfg.Responsibility, cfg.Responder)
		if err != nil {
			return result, err
		}
		out, err := Evaluate(ctx, ws, Input{Definition: def, Facts: facts, Now: now, ResponderAttached: attached, LastProgress: lastProgress, Completed: len(facts) == 0}, s.Deliver)
		if err != nil {
			return result, err
		}
		result.Outputs = append(result.Outputs, out)
		if cfg.Trigger.Interval != "" {
			interval, parseErr := time.ParseDuration(cfg.Trigger.Interval)
			if parseErr != nil {
				return result, fmt.Errorf("dutysched: trigger interval %s: %w", cfg.Trigger.Interval, parseErr)
			}
			if result.NextDelay <= 0 || interval < result.NextDelay {
				result.NextDelay = interval
			}
		}
	}
	if result.NextDelay <= 0 {
		result.NextDelay = 5 * time.Minute
	}
	return result, nil
}

func definitionFromConfig(cfg loops.Config) (Definition, error) {
	cadence, err := time.ParseDuration(cfg.Cadence)
	if err != nil {
		return Definition{}, fmt.Errorf("dutysched: cadence %s: %w", cfg.Cadence, err)
	}
	grace, err := time.ParseDuration(cfg.Grace)
	if err != nil {
		return Definition{}, fmt.Errorf("dutysched: grace %s: %w", cfg.Grace, err)
	}
	steps := make([]PressureStep, 0, len(cfg.PressureSteps))
	for _, configured := range cfg.PressureSteps {
		after, err := time.ParseDuration(configured.After)
		if err != nil {
			return Definition{}, fmt.Errorf("dutysched: pressure after %s: %w", configured.After, err)
		}
		steps = append(steps, PressureStep{After: after, Level: Decision(configured.Level)})
	}
	return Definition{Responsibility: cfg.Responsibility, Responder: cfg.Responder, Cadence: cadence, Grace: grace, PressureSteps: steps, Completion: cfg.Completion}, nil
}

func readFacts(ctx context.Context, s *store.Store, responsibility string) ([]Fact, error) {
	var facts []Fact
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		switch responsibility {
		case "ticket-triage":
			if !tableExists(r, "external_ticket_links") {
				return nil
			}
			rows, err := r.Query(`SELECT l.bridge_name || ':' || l.external_id, l.created_at
              FROM external_ticket_links l
              LEFT JOIN external_ticket_triage t ON t.bridge_name=l.bridge_name AND t.external_id=l.external_id
              WHERE l.active=1 AND l.direction='inbound' AND t.route IS NULL
              ORDER BY l.created_at, l.external_id`)
			if err != nil {
				return err
			}
			defer rows.Close()
			facts, err = scanFacts(rows)
			return err
		case "watch-alerts":
			if !tableExists(r, "alert_episodes") {
				return nil
			}
			query := `SELECT COALESCE(alert_id,rule_id), opened_at FROM alert_episodes WHERE state <> 'resolved' ORDER BY opened_at, alert_id`
			rows, err := r.Query(query)
			if err != nil {
				return err
			}
			defer rows.Close()
			facts, err = scanFacts(rows)
			return err
		case "drain-health":
			if !tableExists(r, "items") || !tableExists(r, "runs") {
				return nil
			}
			rows, err := r.Query(`SELECT i.item_id, i.updated_at FROM items i
              WHERE i.state='in-queue'
                AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.item_id=i.item_id AND r.state IN ('running','starting','waiting'))
              ORDER BY i.updated_at, i.item_id LIMIT 100`)
			if err != nil {
				return err
			}
			defer rows.Close()
			facts, err = scanFacts(rows)
			return err
		case "trunk-roll", "trunk-proof":
			if !tableExists(r, "events") {
				return nil
			}
			rows, err := r.Query(`SELECT COALESCE(object_id,kind), ts FROM events WHERE kind IN ('drain.roll-failed','drain.roll-pending','drain.rolling-unknown','drain.heavy-fault') ORDER BY ts LIMIT 100`)
			if err != nil {
				return err
			}
			defer rows.Close()
			facts, err = scanFacts(rows)
			return err
		default:
			return nil
		}
	})
	if err != nil {
		return nil, fmt.Errorf("dutysched: read %s facts: %w", responsibility, err)
	}
	return facts, nil
}

func scanFacts(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]Fact, error) {
	var facts []Fact
	for rows.Next() {
		var subject string
		var at int64
		if err := rows.Scan(&subject, &at); err != nil {
			return nil, err
		}
		facts = append(facts, Fact{Subject: subject, ActionableAt: time.UnixMilli(at)})
	}
	return facts, rows.Err()
}

func readDutyState(ctx context.Context, s *store.Store, responsibility, responder string) (last time.Time, attached bool, err error) {
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if tableExists(r, "whale_duties") {
			var progress sql.NullInt64
			if err := r.QueryRow(`SELECT last_progress FROM whale_duties WHERE responsibility=?`, responsibility).Scan(&progress); err != nil && err != sql.ErrNoRows {
				return err
			}
			if progress.Valid && progress.Int64 > 0 {
				last = time.UnixMilli(progress.Int64)
			}
		}
		if responder == "" || !tableExists(r, "foreground_delivery") {
			return nil
		}
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM foreground_delivery WHERE owner_handle IN ('operator-session','whale','foreground') AND waiting_since IS NOT NULL AND waiting_since > 0)`).Scan(&attached)
	})
	return
}

func tableExists(r *store.Reader, name string) bool {
	var n int
	return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n) == nil && n > 0
}
