package watch

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// telemetrySeqOffset partitions telemetry.db sequence numbers above state.db's
// events.seq range so cross-tier observations remain strictly ordered and
// never collide with state.db baselines or alert_episodes.last_seq.
const telemetrySeqOffset int64 = 1 << 60

func telemetryDBPath(stateDBPath string) string {
	if stateDBPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(stateDBPath), "telemetry.db")
}

func telemetryDBExists(stateDBPath string) bool {
	p := telemetryDBPath(stateDBPath)
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func isTelemetryKind(kind string) bool {
	switch kind {
	case "drain.loop-pass", "drain.process-cpu", "drain.tmp-usage":
		return true
	default:
		return false
	}
}

func filterTelemetryKinds(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		if isTelemetryKind(k) {
			out = append(out, k)
		}
	}
	return out
}

func readTelemetryObservations(ctx context.Context, stateDBPath string, sinceMillis, untilMillis int64, kinds []string, allowedKeys map[string]struct{}) ([]Observation, error) {
	telKinds := filterTelemetryKinds(kinds)
	if len(telKinds) == 0 || !telemetryDBExists(stateDBPath) {
		return nil, nil
	}
	telPath := telemetryDBPath(stateDBPath)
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
		return nil, fmt.Errorf("watch: opening telemetry.db: %w", err)
	}
	defer db.Close()

	args := make([]any, 0, 2+len(telKinds))
	args = append(args, sinceMillis, untilMillis)
	for _, k := range telKinds {
		args = append(args, k)
	}
	query := `SELECT seq, ts, kind, object_type, object_id, payload FROM telemetry_samples
 WHERE ts >= ? AND ts <= ? AND kind IN (?` + strings.Repeat(",?", len(telKinds)-1) + `) ORDER BY seq ASC`
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingTableError(err, "telemetry_samples") || errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("watch: querying telemetry_samples: %w", err)
	}
	defer rows.Close()

	var out []Observation
	for rows.Next() {
		var (
			obs     Observation
			rawSeq  int64
			objType sql.NullString
			objID   sql.NullString
			raw     []byte
		)
		if err := rows.Scan(&rawSeq, &obs.TS, &obs.Kind, &objType, &objID, &raw); err != nil {
			return nil, fmt.Errorf("watch: scanning telemetry_samples: %w", err)
		}
		obs.Seq = telemetrySeqOffset + rawSeq
		if objType.String == "" {
			objType.Valid = false
		}
		if objID.String == "" {
			objID.Valid = false
		}
		if err := decodeTillrObservationPayload(&obs, sql.NullString{}, objType, objID, sql.NullInt64{}, raw, allowedKeys); err != nil {
			return nil, err
		}
		out = append(out, obs)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("watch: iterating telemetry_samples: %w", err)
	}
	return out, nil
}

func mergeObservationsByTime(primary, secondary []Observation) []Observation {
	if len(secondary) == 0 {
		return primary
	}
	if len(primary) == 0 {
		return secondary
	}
	merged := make([]Observation, 0, len(primary)+len(secondary))
	merged = append(merged, primary...)
	merged = append(merged, secondary...)
	slices.SortStableFunc(merged, func(a, b Observation) int {
		if c := cmp.Compare(a.TS, b.TS); c != 0 {
			return c
		}
		return cmp.Compare(a.Seq, b.Seq)
	})
	return merged
}

func sameObservationList(a, b []Observation) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Seq != b[i].Seq || a[i].TS != b[i].TS || a[i].Kind != b[i].Kind {
			return false
		}
	}
	return true
}
