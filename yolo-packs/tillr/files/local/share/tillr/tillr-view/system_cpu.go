package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const systemCPUKind = "drain.system-cpu"

// systemCPUSummary is the latest host-level /proc/stat CPU utilization reading
// from sibling telemetry.db (kind = "drain.system-cpu").
type systemCPUSummary struct {
	CPUBusyPct   float64 `json:"cpu_busy_pct"`
	IdleGapPct   float64 `json:"idle_gap_pct"`
	WindowMS     int64   `json:"window_ms,omitempty"`
	RecordedAtMS int64   `json:"recorded_at_ms"`
}

func telemetryDBPath(stateDBPath string) string {
	if stateDBPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")
}

// readLatestSystemCPU reads the most recent drain.system-cpu sample from the
// sibling telemetry.db beside stateDBPath using a bounded indexed read-only query.
// When telemetry.db or its table does not exist, or no samples have been recorded,
// it returns (nil, nil) without creating any files.
func readLatestSystemCPU(ctx context.Context, stateDBPath string) (*systemCPUSummary, error) {
	telPath := telemetryDBPath(stateDBPath)
	if telPath == "" {
		return nil, nil
	}
	info, err := os.Stat(telPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, nil
	}
	if abs, err := filepath.Abs(telPath); err == nil {
		telPath = abs
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(telPath)}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("opening telemetry.db: %w", err)
	}
	defer db.Close()

	var (
		ts  int64
		raw string
	)
	err = db.QueryRowContext(ctx,
		`SELECT ts, payload FROM telemetry_samples WHERE kind = ? ORDER BY ts DESC, seq DESC LIMIT 1`,
		systemCPUKind,
	).Scan(&ts, &raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "no such table: telemetry_samples") {
			return nil, nil
		}
		return nil, fmt.Errorf("querying system cpu telemetry: %w", err)
	}

	var payload struct {
		CPUBusyPct *float64 `json:"cpu_busy_pct"`
		IdleGapPct *float64 `json:"idle_gap_pct"`
		WindowMS   int64    `json:"window_ms"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("decoding system cpu payload: %w", err)
	}
	if payload.CPUBusyPct == nil || payload.IdleGapPct == nil {
		return nil, nil
	}
	return &systemCPUSummary{
		CPUBusyPct:   *payload.CPUBusyPct,
		IdleGapPct:   *payload.IdleGapPct,
		WindowMS:     payload.WindowMS,
		RecordedAtMS: ts,
	}, nil
}
