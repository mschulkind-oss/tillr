package telemetry

import (
	"context"
	"database/sql"
	_ "modernc.org/sqlite"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// BenchmarkReadHandleVsAttach compares an isolated read-only handle on telemetry.db
// with reading it through ATTACH DATABASE from a state.db handle, while another
// goroutine appends samples to telemetry.db (OQ-TS1).
func BenchmarkReadHandleVsAttach(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	telPath := filepath.Join(dir, "telemetry.db")
	writer, err := Open(ctx, telPath)
	if err != nil {
		b.Fatalf("Open telemetry: %v", err)
	}
	defer func() { _ = writer.Close() }()
	now := time.Now().UTC()
	seed := make([]Sample, 0, 5000)
	for i := 0; i < 5000; i++ {
		seed = append(seed, Sample{Kind: "drain.process-cpu", SubjectKey: "lane", TSMillis: now.Add(-time.Duration(i) * time.Second).UnixMilli(), Value: float64(i)})
	}
	if err := Append(ctx, writer, seed); err != nil {
		b.Fatalf("seed: %v", err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = Append(ctx, writer, []Sample{{Kind: "drain.heartbeat", TSMillis: time.Now().UnixMilli(), Value: 1}})
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	since, until := now.Add(-time.Hour), now.Add(time.Minute)

	readDB, ok, err := OpenReadOnly(ctx, telPath)
	if err != nil || !ok {
		b.Fatalf("OpenReadOnly: ok=%v err=%v", ok, err)
	}
	defer func() { _ = readDB.Close() }()
	state, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "state.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		b.Fatalf("open state: %v", err)
	}
	defer func() { _ = state.Close() }()
	state.SetMaxOpenConns(1)
	if _, err := state.ExecContext(ctx, `ATTACH DATABASE ? AS tel`, "file:"+telPath+"?mode=ro"); err != nil {
		b.Fatalf("attach: %v", err)
	}
	b.Run("isolated-read-only-handle", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := readAllBenchmarkSamples(ctx, readDB, since, until); err != nil {
				b.Fatalf("read: %v", err)
			}
		}
	})
	b.Run("attach-database", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			rows, err := state.QueryContext(ctx, `SELECT kind, subject_key, ts_ms, value, is_error, payload FROM tel.telemetry_samples WHERE ts_ms >= ? AND ts_ms < ? AND kind = ? ORDER BY ts_ms, id`, since.UnixMilli(), until.UnixMilli(), "drain.process-cpu")
			if err != nil {
				b.Fatalf("attach query: %v", err)
			}
			var samples []Sample
			for rows.Next() {
				var s Sample
				var isErr int
				if err := rows.Scan(&s.Kind, &s.SubjectKey, &s.TSMillis, &s.Value, &isErr, &s.Payload); err != nil {
					b.Fatalf("attach scan: %v", err)
				}
				s.IsError = isErr != 0
				samples = append(samples, s)
			}
			if err := rows.Err(); err != nil {
				b.Fatalf("attach iterate: %v", err)
			}
			_ = rows.Close()
		}
	})
}

func readAllBenchmarkSamples(ctx context.Context, db *sql.DB, since, until time.Time) ([]Sample, error) {
	rows, err := db.QueryContext(ctx, `SELECT kind, subject_key, ts_ms, value, is_error, payload FROM telemetry_samples WHERE ts_ms >= ? AND ts_ms < ? AND kind = ? ORDER BY ts_ms, id`, since.UnixMilli(), until.UnixMilli(), "drain.process-cpu")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var samples []Sample
	for rows.Next() {
		var s Sample
		var isErr int
		if err := rows.Scan(&s.Kind, &s.SubjectKey, &s.TSMillis, &s.Value, &isErr, &s.Payload); err != nil {
			return nil, err
		}
		s.IsError = isErr != 0
		samples = append(samples, s)
	}
	return samples, rows.Err()
}
