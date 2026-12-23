package storelog

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

// RecordLaneCPU writes a measured CPU slice to the run's lane.cpu.jsonl trace artifact
// (when root and RunID are non-empty) and appends a drain.lane-cpu event to the store
// (when storePath is non-empty). Measurement errors are logged to stderr and never fail
// the caller's step.
func RecordLaneCPU(ctx context.Context, root, storePath string, fact drainmodel.LaneCPUFact) {
	if fact.Category == "" {
		fact.Category = drainmodel.StepCategory(fact.Step)
	}
	if !drainmodel.ValidCPUCategory(fact.Category) || fact.CPUSource == "" {
		return
	}
	if fact.CPUTimeMS < 0 {
		fact.CPUTimeMS = 0
	}
	if fact.WallMS == 0 && fact.FinishedAtMS > fact.StartedAtMS && fact.StartedAtMS > 0 {
		fact.WallMS = fact.FinishedAtMS - fact.StartedAtMS
	}
	if root != "" && fact.RunID != "" {
		if err := drainmodel.AppendRunLine(root, fact.RunID, drainmodel.LaneCPUFile, fact); err != nil {
			fmt.Fprintf(os.Stderr, "drain: could not record lane cpu trace for %s: %v\n", fact.RunID, err)
		}
	}
	if storePath == "" {
		return
	}
	if fact.LaneID == "" && fact.RunID == "" {
		fact.LaneID = "trunk"
	}
	objectType := "lane"
	objectID := fact.LaneID
	if objectID == "" {
		objectType = "run"
		objectID = fact.RunID
	}
	body, err := json.Marshal(fact)
	if err != nil {
		fmt.Fprintf(os.Stderr, "drain: could not encode lane cpu event: %v\n", err)
		return
	}
	at := time.Now().UTC()
	if fact.FinishedAtMS > 0 {
		at = time.UnixMilli(fact.FinishedAtMS).UTC()
	}
	if _, err := telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
		TS:         at.UnixMilli(),
		Kind:       drainmodel.LaneCPUKind,
		ObjectType: objectType,
		ObjectID:   objectID,
		SubjectKey: fact.Category,
		Payload:    body,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "drain: could not append lane cpu event (%s): %v\n", fact.Step, err)
	}
}

// ReadLaneCPUSummary reads drain.lane-cpu events at or after since and returns per-lane
// totals sorted by lane_id.
func ReadLaneCPUSummary(r *store.Reader, since time.Time) ([]drainmodel.LaneCPUSummary, error) {
	byLane := map[string]*drainmodel.LaneCPUSummary{}
	samplesSince := time.UnixMilli(0)
	if !since.IsZero() {
		samplesSince = since.UTC()
	}
	samples, err := telemetry.ReadTelemetryWindow(context.Background(), telemetrydb.SiblingPath(r.StorePath()), samplesSince, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), drainmodel.LaneCPUKind)
	if err != nil {
		return nil, err
	}
	if len(samples) > 0 {
		for _, sample := range samples {
			accumulateLaneCPU(byLane, []byte(sample.Payload))
		}
		return sortedLaneCPUSummaries(byLane), nil
	}

	var (
		rows interface {
			Next() bool
			Scan(...any) error
			Err() error
			Close() error
		}
	)
	if since.IsZero() {
		rows, err = r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, drainmodel.LaneCPUKind)
	} else {
		rows, err = r.Query(`SELECT payload FROM events WHERE kind = ? AND ts >= ? ORDER BY seq`, drainmodel.LaneCPUKind, since.UTC().UnixMilli())
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		accumulateLaneCPU(byLane, []byte(raw))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sortedLaneCPUSummaries(byLane), nil
}

func accumulateLaneCPU(byLane map[string]*drainmodel.LaneCPUSummary, raw []byte) {
	var fact drainmodel.LaneCPUFact
	if json.Unmarshal(raw, &fact) != nil {
		return
	}
	lane := fact.LaneID
	if lane == "" {
		lane = "unknown"
	}
	s, ok := byLane[lane]
	if !ok {
		s = &drainmodel.LaneCPUSummary{LaneID: lane}
		byLane[lane] = s
	}
	switch fact.Category {
	case drainmodel.CPUCategoryAgent:
		s.AgentMS += fact.CPUTimeMS
	case drainmodel.CPUCategoryBuild:
		s.BuildMS += fact.CPUTimeMS
	case drainmodel.CPUCategoryPreGate:
		s.PreGateMS += fact.CPUTimeMS
	case drainmodel.CPUCategoryPostGate:
		s.PostGateMS += fact.CPUTimeMS
	case drainmodel.CPUCategoryStagingGit:
		s.StagingGitMS += fact.CPUTimeMS
	}
	s.TotalMS += fact.CPUTimeMS
}

func sortedLaneCPUSummaries(byLane map[string]*drainmodel.LaneCPUSummary) []drainmodel.LaneCPUSummary {
	out := make([]drainmodel.LaneCPUSummary, 0, len(byLane))
	for _, s := range byLane {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LaneID < out[j].LaneID })
	return out
}
