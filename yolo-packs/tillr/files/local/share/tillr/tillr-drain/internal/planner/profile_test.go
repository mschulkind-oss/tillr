package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanProfileSeparatesQuestionChildWait(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "doc.md"), []byte("# doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := &PlanProfile{}
	profile.begin()
	questions := profile.wrapQuestions(&docintake.VantageQuestions{
		Root: root, Command: []string{"sh", "-c", "sleep 0.03; printf '{}'"},
	})
	_, _ = questions.Document("doc.md")
	profile.finish()
	child := profile.Seams["child_wait_questions"]
	if child.Operations != 1 || child.WorkUnits != 1 || child.ElapsedNS < 20_000_000 {
		t.Fatalf("child seam=%+v", child)
	}
	if profile.Counters.QuestionReads != 1 {
		t.Fatalf("question reads=%d", profile.Counters.QuestionReads)
	}
}

func TestPlanProfileAttributionBoundaries(t *testing.T) {
	t.Parallel()
	st, pol, root, now := setupPerfStore(t, 250, 350, 200)
	profile := &PlanProfile{}
	var def definition.Definition
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		d, err := definition.ForReader(r)
		if err == nil {
			def = d.Parsed
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	readTx := func(fn func(*store.Reader) error) error { return st.ReadTx(context.Background(), fn) }
	envs, err := planDefinitionWith(context.Background(), readTx, nil, Pass{
		Now: now.Format("2006-01-02T15:04:05Z07:00"), Root: root, Profile: profile,
	}, pol, staticPerfQuestions{}, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(envs) != 600 {
		t.Fatalf("decisions=%d want 600 active items", len(envs))
	}

	if profile.WallNS <= 0 {
		t.Fatalf("wall_ns=%d", profile.WallNS)
	}
	if profile.ProcessCPUNS <= 0 {
		t.Fatalf("process_cpu_ns=%d (CPU attribution unsupported on this host)", profile.ProcessCPUNS)
	}
	storeSeam, ok := profile.Seams["sqlite_store"]
	if !ok || storeSeam.Operations == 0 || storeSeam.ElapsedNS <= 0 {
		t.Fatalf("store seam=%+v", storeSeam)
	}
	if profile.Counters.StoreReadBoundaries == 0 || profile.Counters.StoreReadBoundaries != storeSeam.Operations {
		t.Fatalf("store counters reads=%d seam=%d", profile.Counters.StoreReadBoundaries, storeSeam.Operations)
	}
	if profile.Counters.Items != 600 || profile.Counters.OpenItems != 600 || profile.Counters.Decisions != 600 {
		t.Fatalf("work counters=%+v", profile.Counters)
	}
	if profile.Counters.PendingEvents != 0 {
		t.Fatalf("pending events=%d want 0 for terminal + newly queued fixture", profile.Counters.PendingEvents)
	}
	if profile.CT1IncidentResponse == "" || profile.CT1DesignAuthority == "" {
		t.Fatalf("ct1 attribution missing: response=%q authority=%q", profile.CT1IncidentResponse, profile.CT1DesignAuthority)
	}
	git, ok := profile.Seams["git"]
	if !ok || git.Operations != profile.Counters.GitBoundaries {
		t.Fatalf("git seam=%+v counter=%d", git, profile.Counters.GitBoundaries)
	}
	if git.Operations > 0 && git.ElapsedNS <= 0 {
		t.Fatalf("git seam has operations without elapsed time: %+v", git)
	}
	if child := profile.Seams["child_wait_questions"]; child.Operations != 0 {
		t.Fatalf("in-process questions unexpectedly counted as child wait: %+v", child)
	}
	serial := profile.Seams["serialization_copying"]
	if serial.Note == "" || len(profile.Unsupported) == 0 {
		t.Fatalf("unsupported boundaries were not labelled: seam=%+v unsupported=%v", serial, profile.Unsupported)
	}
	if _, err := json.Marshal(profile); err != nil {
		t.Fatal(err)
	}
	t.Logf("profile: wall=%dns cpu=%dns tx=%d items=%d open=%d pending_events=%d store=%dns ct1=%s",
		profile.WallNS, profile.ProcessCPUNS, profile.Counters.StoreReadBoundaries,
		profile.Counters.Items, profile.Counters.OpenItems, profile.Counters.PendingEvents,
		storeSeam.ElapsedNS, profile.CT1IncidentResponse)
}
