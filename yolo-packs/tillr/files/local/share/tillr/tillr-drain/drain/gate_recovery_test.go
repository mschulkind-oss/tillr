package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type gateRecoveryTestSteps struct {
	recordingSteps
	storePath        string
	gateFn           func(ctx context.Context, c Candidate) (GateOutcome, error)
	gateWithBinaryFn func(ctx context.Context, c Candidate, gateBin string) (GateOutcome, error)
	gateCalls        int
	recoveryCalls    int
	lastRecoveryBin  string
}

func (s *gateRecoveryTestSteps) ItemState(ctx context.Context, id, runID, state string, waiting ...item.WaitingOn) error {
	if s.storePath == "" {
		return nil
	}
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, state, time.Now().UTC(), waiting...)
		return err
	})
}

func (s *gateRecoveryTestSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gateCalls++
	if s.gateFn != nil {
		return s.gateFn(ctx, c)
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *gateRecoveryTestSteps) GateWithBinary(ctx context.Context, c Candidate, gateBin string) (GateOutcome, error) {
	s.recoveryCalls++
	s.lastRecoveryBin = gateBin
	if s.gateWithBinaryFn != nil {
		return s.gateWithBinaryFn(ctx, c, gateBin)
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func installFakeTillrGateEnv(t *testing.T, body string) (string, string, []string) {
	t.Helper()
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "tillr-gate")
	if err := os.WriteFile(binPath, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath, fileDigest(binPath), []string{"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

func writeMinimalGateModule(t *testing.T, dir string, tag string) {
	t.Helper()
	writeForkFile(t, filepath.Join(dir, "tools", "tillr-gate", "go.mod"), "module example.com/test-tillr-gate\n\ngo 1.22\n")
	writeForkFile(t, filepath.Join(dir, "tools", "tillr-gate", "main.go"), "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println("+`"`+tag+`"`+") }\n")
}

func writePassingDirectChecks(t *testing.T, dir string) {
	t.Helper()
	writeForkFile(t, filepath.Join(dir, "tools", "gate", "checks", "fast-ok.json"),
		`{"id":"fast-ok","label":"fast ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`)
	writeForkFile(t, filepath.Join(dir, "tools", "gate", "checks", "change-ok.json"),
		`{"id":"change-ok","label":"change ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["sh","-c","test -n \"$1\" && test -n \"$2\"","change-ok"]}`)
}

func writeRecoveryTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stageCandidateForRecoveryTest(t *testing.T, f refusalLoopFixture, l *Loop, itemID, laneID string, files map[string]string, fence []string) Candidate {
	t.Helper()
	if len(fence) > 0 {
		rawFence, err := json.Marshal(fence)
		if err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET allowed_paths=? WHERE item_id=?`, string(rawFence), itemID)
			return err
		})
	} else {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET allowed_paths='[]' WHERE item_id=?`, itemID)
			return err
		})
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	var planned *plannedApplication
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == itemID {
			cp := p
			planned = &cp
			break
		}
	}
	if planned == nil {
		t.Fatalf("no dispatch plan for %s", itemID)
	}
	if laneID != "" {
		planned.decision.LaneID = laneID
		if planned.decision.RunRequest != nil {
			planned.decision.RunRequest.LaneID = laneID
		}
	}
	if ok, _, err := l.applyPlan(context.Background(), *planned, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan %s: ok=%v err=%v", itemID, ok, err)
	}
	lane := planned.decision.LaneID
	lanePath := l.lanePath(lane)
	runGit(t, lanePath, "reset", "--hard", base)
	runGit(t, lanePath, "clean", "-fd")
	for rel, content := range files {
		writeRecoveryTestFile(t, filepath.Join(lanePath, rel), content)
	}
	runGit(t, lanePath, "add", "-A")
	runGit(t, lanePath, "commit", "-qm", "candidate for "+itemID)
	head := runGit(t, lanePath, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   itemID,
		LaneID:   lane,
		RunID:    planned.decision.RunRequest.RunID,
		Worktree: lanePath,
		BaseSHA:  base,
		HeadSHA:  head,
		Request:  planned.decision.RunRequest,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath(lane), c.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		rec := run.Record{
			RunID:        c.RunID,
			ItemID:       c.ItemID,
			LaneID:       c.LaneID,
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			FinishedAt:   l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"),
			ArtifactRefs: []run.ArtifactRef{},
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		return appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now())
	})
	return c
}

func runGitAllowError(dir string, args ...string) (string, error) {
	return runGitOutput(dir, args...)
}

func runGitOutput(dir string, args ...string) (string, error) {
	ctx := context.Background()
	l := &Loop{}
	return l.git(ctx, dir, args...)
}

func readGateRecoveryEvents(t *testing.T, storePath string) []gateRecoveryEvent {
	t.Helper()
	st, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out []gateRecoveryEvent
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, GateRecoveryKind)
		if err != nil {
			return err
		}
		for _, e := range evs {
			var ev gateRecoveryEvent
			if err := json.Unmarshal(e.Payload, &ev); err != nil {
				return err
			}
			out = append(out, ev)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDirectGateChecksRespectsChecksDirScopeAndReads(t *testing.T) {
	t.Parallel()
	dir := initDrainChecksDirRepo(t, "custom/checks", true)
	base := runGit(t, dir, "rev-parse", "HEAD")

	// Fast check that reads src/, change check that requires base/head args,
	// and an unrelated fast check that would fail if executed when its reads don't match.
	writeForkFile(t, filepath.Join(dir, "custom", "checks", "fast-src.json"),
		`{"id":"fast-src","label":"fast src","scope":"tree","tier":"fast","budget_ms":100,"reads":["src/"],"command":["true"]}`)
	writeForkFile(t, filepath.Join(dir, "custom", "checks", "change-args.json"),
		`{"id":"change-args","label":"change args","scope":"change","tier":"heavy","timeout_ms":1000,"reads":["src/"],"command":["sh","-c","test \"$1\" = \""+`+base+`+"\" && test -n \"$2\"","change-args"]}`)
	// Use a clean shell check verifying $1 and $2 are non-empty and distinct.
	writeForkFile(t, filepath.Join(dir, "custom", "checks", "change-args.json"),
		`{"id":"change-args","label":"change args","scope":"change","tier":"heavy","timeout_ms":1000,"reads":["src/"],"command":["sh","-c","test -n \"$1\" && test -n \"$2\" && test \"$1\" != \"$2\"","change-args"]}`)
	writeForkFile(t, filepath.Join(dir, "custom", "checks", "unrelated-fail.json"),
		`{"id":"unrelated-fail","label":"unrelated","scope":"tree","tier":"fast","budget_ms":100,"reads":["other/"],"command":["false"]}`)
	// Heavy tree check must NOT be executed by direct fast/landing verifier.
	writeForkFile(t, filepath.Join(dir, "custom", "checks", "heavy-tree.json"),
		`{"id":"heavy-tree","label":"heavy tree","scope":"tree","tier":"heavy","timeout_ms":1000,"reads":["."],"command":["false"]}`)
	writeForkFile(t, filepath.Join(dir, "src", "app.txt"), "changed\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-qm", "update src")
	head := runGit(t, dir, "rev-parse", "HEAD")

	ok, detail, err := runDirectGateChecks(context.Background(), dir, base, head, "")
	if err != nil || !ok {
		t.Fatalf("runDirectGateChecks = (%v, %q, %v), want (true, \"\", nil)", ok, detail, err)
	}

	// Now touch other/ so unrelated-fail is selected and fails.
	writeRecoveryTestFile(t, filepath.Join(dir, "other", "f.txt"), "boom\n")
	runGit(t, dir, "add", "other/f.txt")
	runGit(t, dir, "commit", "-qm", "touch other")
	head2 := runGit(t, dir, "rev-parse", "HEAD")

	ok, detail, err = runDirectGateChecks(context.Background(), dir, base, head2, "")
	if err != nil || ok || !strings.Contains(detail, "unrelated-fail") {
		t.Fatalf("runDirectGateChecks with failing check = (%v, %q, %v), want false naming unrelated-fail", ok, detail, err)
	}
}

func TestGateHealthyPathUsesInstalledBinaryWithoutRecovery(t *testing.T) {
	t.Parallel()
	_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\nexit 0\n")
	f, l := passFixture(t, "item-a")
	l.cfg.ChildEnv = gateEnv
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
		return err
	})
	steps := &gateRecoveryTestSteps{}
	l.cfg.Steps = steps

	c := stageCandidateForRecoveryTest(t, f, l, "item-a", "lane-1", map[string]string{
		"tools/tillr-gate/go.mod":             "module example.com/test-tillr-gate\n\ngo 1.22\n",
		"tools/tillr-gate/main.go":            "package main\nfunc main() {}\n",
		"tools/gate/checks/fast-ok.json":      `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/gate/checks/change-ok.json":    `{"id":"change-ok","label":"ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/tillr-gate/healthy_marker.txt": "ok\n",
	}, []string{"tools/tillr-gate/"})

	_, landed, err := l.verify(context.Background(), &c, &LoopResult{}, nil)
	if err != nil || !landed {
		t.Fatalf("healthy verify = (landed=%v, err=%v), want landed=true", landed, err)
	}
	if steps.gateCalls != 1 || steps.recoveryCalls != 0 {
		t.Fatalf("calls: gate=%d recovery=%d, want 1 and 0", steps.gateCalls, steps.recoveryCalls)
	}
	if evs := readGateRecoveryEvents(t, f.storePath); len(evs) != 0 {
		t.Fatalf("healthy path emitted recovery events: %+v", evs)
	}
}

func TestGateRecoveryPathBindsCandidateBuildAndEmitsBothDigests(t *testing.T) {
	t.Parallel()
	installedPath, installedDigest, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# installed-v1\nexit 6\n")
	f, l := passFixture(t, "item-gate-fix")
	l.cfg.ChildEnv = gateEnv
	steps := &gateRecoveryTestSteps{
		gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateStalled,
				StalledChecks: []StallObservation{{CheckID: "documents", CPUTimeMS: 1, SilentSamples: 60}},
			}, nil
		},
	}
	l.cfg.Steps = steps

	c := stageCandidateForRecoveryTest(t, f, l, "item-gate-fix", "lane-1", map[string]string{
		"tools/tillr-gate/go.mod":          "module example.com/test-tillr-gate\n\ngo 1.22\n",
		"tools/tillr-gate/main.go":         "package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"candidate-v2\") }\n",
		"tools/gate/checks/fast-ok.json":   `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/gate/checks/change-ok.json": `{"id":"change-ok","label":"ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["sh","-c","test -n \"$1\" && test -n \"$2\"","change-ok"]}`,
	}, []string{"tools/tillr-gate/"})

	_, landed, err := l.verify(context.Background(), &c, &LoopResult{}, nil)
	if err != nil || !landed {
		t.Fatalf("recovery verify = (landed=%v, err=%v), want landed=true", landed, err)
	}
	if steps.recoveryCalls != 1 || steps.lastRecoveryBin == "" {
		t.Fatalf("expected 1 recovery gate call with candidate binary, got calls=%d bin=%q", steps.recoveryCalls, steps.lastRecoveryBin)
	}
	// Installed binary on PATH must remain untouched.
	if got := fileDigest(installedPath); got != installedDigest {
		t.Fatalf("installed binary digest changed: got %s, want %s", got, installedDigest)
	}
	wantCandDigest := fileDigest(steps.lastRecoveryBin)
	if wantCandDigest == "" || wantCandDigest == installedDigest {
		t.Fatalf("candidate binary digest invalid or equal to installed: %q", wantCandDigest)
	}
	evs := readGateRecoveryEvents(t, f.storePath)
	if len(evs) != 1 {
		t.Fatalf("gate recovery events = %d, want 1", len(evs))
	}
	ev := evs[0]
	if ev.ItemID != c.ItemID || ev.RunID != c.RunID || ev.LaneID != c.LaneID || ev.HeadSHA != c.HeadSHA ||
		ev.Trigger != GateStalled || ev.InstalledDigest != installedDigest || ev.CandidateDigest != wantCandDigest {
		t.Fatalf("unexpected recovery event: %+v (want installed=%s candidate=%s)", ev, installedDigest, wantCandDigest)
	}
}

func TestGateRecoveryRefusesWhenDirectChecksOrCandidateGateFails(t *testing.T) {
	t.Parallel()
	t.Run("direct check fails", func(t *testing.T) {
		_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\nexit 4\n")
		f, l := passFixture(t, "item-direct-fail")
		l.cfg.ChildEnv = gateEnv
		steps := &gateRecoveryTestSteps{
			gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
				return GateOutcome{Outcome: GateErrored, ErrorDetail: "flag provided but not defined: -bad"}, nil
			},
		}
		l.cfg.Steps = steps
		c := stageCandidateForRecoveryTest(t, f, l, "item-direct-fail", "lane-1", map[string]string{
			"tools/tillr-gate/go.mod":          "module example.com/test-tillr-gate\n\ngo 1.22\n",
			"tools/tillr-gate/main.go":         "package main\nfunc main() {}\n",
			"tools/gate/checks/fast-fail.json": `{"id":"fast-fail","label":"fail","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["false"]}`,
		}, []string{"tools/tillr-gate/"})

		_, landed, err := l.verify(context.Background(), &c, &LoopResult{}, nil)
		if landed || err == nil {
			t.Fatalf("expected failure when direct check fails, got landed=%v err=%v", landed, err)
		}
		if steps.recoveryCalls != 0 {
			t.Fatalf("candidate gate should not run when direct checks fail, got %d calls", steps.recoveryCalls)
		}
		if evs := readGateRecoveryEvents(t, f.storePath); len(evs) != 0 {
			t.Fatalf("no recovery event should be emitted when direct checks fail: %+v", evs)
		}
	})

	t.Run("candidate gate fails", func(t *testing.T) {
		_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\nexit 6\n")
		f, l := passFixture(t, "item-cand-fail")
		l.cfg.ChildEnv = gateEnv
		steps := &gateRecoveryTestSteps{
			gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
				return GateOutcome{
					Outcome:       GateStalled,
					StalledChecks: []StallObservation{{CheckID: "documents", CPUTimeMS: 1, SilentSamples: 60}},
				}, nil
			},
			gateWithBinaryFn: func(ctx context.Context, c Candidate, gateBin string) (GateOutcome, error) {
				return GateOutcome{Outcome: GateFailed}, nil
			},
		}
		l.cfg.Steps = steps
		c := stageCandidateForRecoveryTest(t, f, l, "item-cand-fail", "lane-1", map[string]string{
			"tools/tillr-gate/go.mod":        "module example.com/test-tillr-gate\n\ngo 1.22\n",
			"tools/tillr-gate/main.go":       "package main\nfunc main() {}\n",
			"tools/gate/checks/fast-ok.json": `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		}, []string{"tools/tillr-gate/"})

		_, landed, err := l.verify(context.Background(), &c, &LoopResult{}, nil)
		if landed || err == nil {
			t.Fatalf("expected hold when candidate gate fails, got landed=%v err=%v", landed, err)
		}
		if steps.recoveryCalls != 1 {
			t.Fatalf("expected 1 candidate gate attempt, got %d", steps.recoveryCalls)
		}
		if evs := readGateRecoveryEvents(t, f.storePath); len(evs) != 0 {
			t.Fatalf("no recovery event should be emitted when candidate gate fails: %+v", evs)
		}
	})
}

func TestGateNonGateAcquittalDeduplicatesDefectAndReleasesOnLanding(t *testing.T) {
	t.Parallel()
	_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# broken-installed-v1\nexit 6\n")
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.ChildEnv = gateEnv
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMinimalGateModule(t, f.root, "installed")
	runGit(t, f.root, "add", "tools/tillr-gate")
	runGit(t, f.root, "commit", "-qm", "chore: add tillr-gate source")
	steps := &gateRecoveryTestSteps{
		storePath: f.storePath,
		gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			if c.ItemID == "item-a" {
				return GateOutcome{
					Outcome:       GateStalled,
					StalledChecks: []StallObservation{{CheckID: "documents", CPUTimeMS: 1, SilentSamples: 60}},
				}, nil
			}
			return GateOutcome{Outcome: GateErrored, ErrorDetail: "flag provided but not defined: -bad"}, nil
		},
	}
	l.cfg.Steps = steps

	// Non-gate item-a hits two stalls; direct checks pass -> acquitted behind defect item.
	ca := stageCandidateForRecoveryTest(t, f, l, "item-a", "lane-1", map[string]string{
		"docs/a.md":                        "hello a\n",
		"tools/gate/checks/fast-ok.json":   `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/gate/checks/change-ok.json": `{"id":"change-ok","label":"ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["sh","-c","test -n \"$1\" && test -n \"$2\"","change-ok"]}`,
	}, []string{"docs/"})

	// First stall -> held for rerun (ReasonGateStallRerun).
	_, landed, err := l.verify(context.Background(), &ca, &LoopResult{}, nil)
	if landed || err != errGateStallHeld {
		t.Fatalf("first stall = (landed=%v, err=%v), want errGateStallHeld", landed, err)
	}
	// Second stall -> direct execution passes -> acquitted behind gate defect item.
	_, landed, err = l.verify(context.Background(), &ca, &LoopResult{}, nil)
	if landed || err != nil {
		t.Fatalf("second stall acquittal = (landed=%v, err=%v), want (false, nil)", landed, err)
	}

	// Non-gate item-b hits deterministic gate error; direct checks pass -> attaches to SAME defect item.
	cb := stageCandidateForRecoveryTest(t, f, l, "item-b", "", map[string]string{
		"docs/b.md":                        "hello b\n",
		"tools/gate/checks/fast-ok.json":   `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/gate/checks/change-ok.json": `{"id":"change-ok","label":"ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["sh","-c","test -n \"$1\" && test -n \"$2\"","change-ok"]}`,
	}, []string{"docs/"})
	_, landed, err = l.verify(context.Background(), &cb, &LoopResult{}, nil)
	if landed || err != nil {
		t.Fatalf("item-b deterministic error acquittal = (landed=%v, err=%v), want (false, nil)", landed, err)
	}

	// Verify both items are blocked waiting on ONE deduplicated defect item fenced to tillr-gate.
	defectID := l.gateBinaryDefectID()
	if !IsDefectItem(defectID) {
		t.Fatalf("defectID %q is not IsDefectItem", defectID)
	}
	st, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	var defectFenceRaw string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, id := range []string{"item-a", "item-b"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				return err
			}
			if state != StateBlocked {
				t.Fatalf("%s state = %q, want %q", id, state, StateBlocked)
			}
			wait, _, err := item.ReadWaitingOn(r, id)
			if err != nil || wait == nil || wait.Waiter != "item:"+defectID {
				t.Fatalf("%s waiting_on = %+v (err=%v), want item:%s", id, wait, err, defectID)
			}
		}
		var defectCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defectCount); err != nil {
			return err
		}
		if defectCount != 1 {
			t.Fatalf("defect item count = %d, want 1", defectCount)
		}
		return r.QueryRow(`SELECT COALESCE(allowed_paths, '[]') FROM items WHERE item_id=?`, defectID).Scan(&defectFenceRaw)
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	var defectFence []string
	if err := json.Unmarshal([]byte(defectFenceRaw), &defectFence); err != nil {
		t.Fatal(err)
	}
	if !fencePermitsGateSource(defectFence) || !insideFence("yolo-packs/tillr/files/local/share/tillr/tillr-gate/main.go", defectFence) {
		t.Fatalf("defect fence %v does not cover tools/tillr-gate/ and pack mirror", defectFence)
	}

	// Record a real landed trunk commit and green proof for the defect; a state-only
	// mutation is not enough evidence to release items waiting on a landed blocker.
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "land gate defect")
	landedSHA := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateLanded, defectID); err != nil {
			return err
		}
		var eventSeq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(event_seq), 0) + 1 FROM landings`).Scan(&eventSeq); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES('landing-defect-repair', ?, 'run-defect-repair', 'verdict-defect-repair', 'landed', ?, ?, ?, ?, ?)`, defectID, base, landedSHA, base, landedSHA, eventSeq)
		return err
	})
	writeGreenProof(t, l, landedSHA, time.Now().UTC(), []string{"gate-defect-repair"})
	if err := l.releaseTrunkAcquittals(context.Background()); err != nil {
		t.Fatalf("releaseTrunkAcquittals: %v", err)
	}
	st, err = store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, id := range []string{"item-a", "item-b"} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				return err
			}
			if state != StateInQueue {
				t.Fatalf("after defect landed, %s state = %q, want %q", id, state, StateInQueue)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGateDigestAdvanceClearsStallAndHarnessErrorHolds(t *testing.T) {
	t.Parallel()
	binPath, digestV1, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# v1\nexit 0\n")
	f, l := passFixture(t, "item-stalled", "item-errored", "item-other")
	l.cfg.ChildEnv = gateEnv

	cStalled := Candidate{ItemID: "item-stalled", LaneID: "lane-1", RunID: "run-1", HeadSHA: "aaa"}
	cErrored := Candidate{ItemID: "item-errored", LaneID: "lane-2", RunID: "run-2", HeadSHA: "bbb"}
	cOther := Candidate{ItemID: "item-other", LaneID: "lane-3", RunID: "run-3", HeadSHA: "ccc"}

	if err := l.holdItemFault(context.Background(), cStalled, ReasonGateStalled, "stalled twice"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(context.Background(), cErrored, StopGateHarnessError, "usage error"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(context.Background(), cOther, ReasonLandHarnessError, "land error"); err != nil {
		t.Fatal(err)
	}

	// Verify GateDigest is recorded on ReasonGateStalled and StopGateHarnessError only.
	readFaults := func() map[string]ItemFault {
		st, err := store.OpenRead(context.Background(), f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var out map[string]ItemFault
		if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			out, err = ReadItemFaults(r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	faults := readFaults()
	if faults["item-stalled"].GateDigest != digestV1 {
		t.Fatalf("stalled GateDigest = %q, want %q", faults["item-stalled"].GateDigest, digestV1)
	}
	if faults["item-errored"].GateDigest != digestV1 {
		t.Fatalf("errored GateDigest = %q, want %q", faults["item-errored"].GateDigest, digestV1)
	}
	if faults["item-other"].GateDigest != "" {
		t.Fatalf("other fault GateDigest = %q, want empty", faults["item-other"].GateDigest)
	}

	// Same installed digest: holds must remain active.
	if err := l.releaseAdvancedGateDigestFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	faults = readFaults()
	if _, ok := faults["item-stalled"]; !ok {
		t.Fatalf("item-stalled cleared while digest unchanged")
	}
	if _, ok := faults["item-errored"]; !ok {
		t.Fatalf("item-errored cleared while digest unchanged")
	}

	// Advance installed tillr-gate binary on PATH -> both gate holds clear, unrelated hold stays.
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n# v2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseAdvancedGateDigestFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	faults = readFaults()
	if _, ok := faults["item-stalled"]; ok {
		t.Fatalf("item-stalled still held after installed tillr-gate digest advanced")
	}
	if _, ok := faults["item-errored"]; ok {
		t.Fatalf("item-errored still held after installed tillr-gate digest advanced")
	}
	if _, ok := faults["item-other"]; !ok {
		t.Fatalf("unrelated land-harness-error hold was unexpectedly cleared")
	}
}

func TestGateRecoveryUnrestrictedFenceRequiresGateTouch(t *testing.T) {
	t.Parallel()
	_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\nexit 6\n")
	f, l := passFixture(t, "item-touches-gate", "item-no-gate")
	l.cfg.ChildEnv = gateEnv
	steps := &gateRecoveryTestSteps{
		gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateStalled,
				StalledChecks: []StallObservation{{CheckID: "documents", CPUTimeMS: 1, SilentSamples: 60}},
			}, nil
		},
	}
	l.cfg.Steps = steps

	cTouch := stageCandidateForRecoveryTest(t, f, l, "item-touches-gate", "lane-1", map[string]string{
		"tools/tillr-gate/go.mod":        "module example.com/test-tillr-gate\n\ngo 1.22\n",
		"tools/tillr-gate/main.go":       "package main\nfunc main() {}\n",
		"tools/gate/checks/fast-ok.json": `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
	}, nil)
	_, landed, err := l.verify(context.Background(), &cTouch, &LoopResult{}, nil)
	if err != nil || !landed {
		t.Fatalf("unrestricted candidate touching tools/tillr-gate/ should recover, got landed=%v err=%v", landed, err)
	}
	if steps.recoveryCalls != 1 {
		t.Fatalf("expected 1 recovery call, got %d", steps.recoveryCalls)
	}

	cNoTouch := stageCandidateForRecoveryTest(t, f, l, "item-no-gate", "lane-2", map[string]string{
		"docs/note.md":                   "unrelated\n",
		"tools/gate/checks/fast-ok.json": `{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
	}, nil)
	_, landed, err = l.verify(context.Background(), &cNoTouch, &LoopResult{}, nil)
	if landed || err != errGateStallHeld {
		t.Fatalf("unrestricted candidate not touching tools/tillr-gate/ should not recover, got landed=%v err=%v", landed, err)
	}
	if steps.recoveryCalls != 1 {
		t.Fatalf("recovery calls should still be 1, got %d", steps.recoveryCalls)
	}
}

func TestProcessStepsGateWithBinaryPrependsPath(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	candDir := t.TempDir()
	candBin := filepath.Join(candDir, "tillr-gate")
	if err := os.WriteFile(candBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gotPathFile := filepath.Join(t.TempDir(), "path.txt")
	prog := executable(t, `printf '%s' "$PATH" > `+gotPathFile+`; exit 0`)
	ps := &ProcessSteps{
		Root:        f.root,
		LaneRoot:    f.laneRoot,
		Store:       f.storePath,
		GateProgram: prog,
		Now:         l.cfg.Now,
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	c := Candidate{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-a",
		Worktree: f.root,
		BaseSHA:  base,
		HeadSHA:  base,
	}
	out, err := ps.GateWithBinary(context.Background(), c, candBin)
	if err != nil || out.Outcome != GatePassed {
		t.Fatalf("GateWithBinary = (%+v, %v), want GatePassed", out, err)
	}
	rawPath, err := os.ReadFile(gotPathFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(rawPath), candDir+string(os.PathListSeparator)) {
		t.Fatalf("PATH %q does not start with candidate bin dir %q", string(rawPath), candDir)
	}
}

func TestGateNonGateDirectCheckFailureHoldsInsteadOfAcquitting(t *testing.T) {
	t.Parallel()
	_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# broken-installed-v1\nexit 6\n")

	t.Run("second stall", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		l.cfg.ChildEnv = gateEnv
		steps := &gateRecoveryTestSteps{
			storePath: f.storePath,
			gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
				return GateOutcome{
					Outcome:       GateStalled,
					StalledChecks: []StallObservation{{CheckID: "documents", CPUTimeMS: 1, SilentSamples: 60}},
				}, nil
			},
		}
		l.cfg.Steps = steps

		ca := stageCandidateForRecoveryTest(t, f, l, "item-a", "lane-1", map[string]string{
			"docs/a.md":                        "hello a\n",
			"tools/gate/checks/fast-fail.json": `{"id":"fast-fail","label":"fail","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["false"]}`,
		}, []string{"docs/"})

		// First stall -> held for rerun.
		_, landed, err := l.verify(context.Background(), &ca, &LoopResult{}, nil)
		if landed || err != errGateStallHeld {
			t.Fatalf("first stall = (landed=%v, err=%v), want errGateStallHeld", landed, err)
		}
		// Second stall with failing direct check -> held normally, NOT acquitted.
		_, landed, err = l.verify(context.Background(), &ca, &LoopResult{}, nil)
		if landed || err != errItemFaultHeld {
			t.Fatalf("second stall with direct failure = (landed=%v, err=%v), want errItemFaultHeld", landed, err)
		}
		if steps.recoveryCalls != 0 {
			t.Fatalf("non-gate item should not trigger candidate recovery, got %d calls", steps.recoveryCalls)
		}

		st, err := store.OpenRead(context.Background(), f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
			var defectCount int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defectCount); err != nil {
				return err
			}
			if defectCount != 0 {
				t.Fatalf("defect item count = %d, want 0", defectCount)
			}
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			flt, ok := faults["item-a"]
			if !ok || flt.Reason != ReasonGateStalled {
				t.Fatalf("item-a fault = %+v (ok=%v), want %q", flt, ok, ReasonGateStalled)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("deterministic error", func(t *testing.T) {
		f, l := passFixture(t, "item-b")
		l.cfg.ChildEnv = gateEnv
		steps := &gateRecoveryTestSteps{
			storePath: f.storePath,
			gateFn: func(ctx context.Context, c Candidate) (GateOutcome, error) {
				return GateOutcome{Outcome: GateErrored, ErrorDetail: "flag provided but not defined: -bad"}, nil
			},
		}
		l.cfg.Steps = steps

		cb := stageCandidateForRecoveryTest(t, f, l, "item-b", "lane-1", map[string]string{
			"docs/b.md":                        "hello b\n",
			"tools/gate/checks/fast-fail.json": `{"id":"fast-fail","label":"fail","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["false"]}`,
		}, []string{"docs/"})

		_, landed, err := l.verify(context.Background(), &cb, &LoopResult{}, nil)
		if landed || err == nil {
			t.Fatalf("deterministic error with direct failure = (landed=%v, err=%v), want landed=false and non-nil err", landed, err)
		}
		if steps.recoveryCalls != 0 {
			t.Fatalf("non-gate item should not trigger candidate recovery, got %d calls", steps.recoveryCalls)
		}

		st, err := store.OpenRead(context.Background(), f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
			var defectCount int
			if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defectCount); err != nil {
				return err
			}
			if defectCount != 0 {
				t.Fatalf("defect item count = %d, want 0", defectCount)
			}
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			flt, ok := faults["item-b"]
			if !ok || flt.Reason != StopGateHarnessError {
				t.Fatalf("item-b fault = %+v (ok=%v), want %q", flt, ok, StopGateHarnessError)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// A finished candidate held behind a gate defect item after reaching no verdict is
// rebased onto the repaired trunk and gated again with no worker run when the fix
// lands through another commit and the defect item is closed.
func TestNoVerdictDefectClosedAfterTrunkFixReGatesWithoutWorkerRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "fast-ok.json"),
		`{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`)
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "tillr-gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMinimalGateModule(t, f.root, "installed")
	runGit(t, f.root, "add", "tools/gate/checks/fast-ok.json", "tools/tillr-gate")
	runGit(t, f.root, "commit", "-qm", "chore: add fast-ok check and tillr-gate source")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, false)
	var candGates []Candidate
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
	}
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		candGates = append(candGates, c)
		if c.BaseSHA == base {
			return GateOutcome{Outcome: GateErrored, ErrorDetail: "check declaration fault on base"}, nil
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}
	l.cfg.Steps = steps

	// Pass 1: candID runs, hits GateErrored, direct checks pass, and it is held behind defect-*.
	res1 := &LoopResult{}
	if stop, err := l.pass(ctx, res1); err != nil || stop == StopFault {
		t.Fatalf("pass 1 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res1)

	if got := fixerState(t, f, candID); got != StateBlocked {
		t.Fatalf("after pass 1: candID state = %s, want %s", got, StateBlocked)
	}
	defectID := l.gateBinaryDefectID()
	var wait *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		wait, _, err = item.ReadWaitingOn(r, candID)
		return err
	})
	if wait == nil || wait.Waiter != "item:"+defectID {
		t.Fatalf("after pass 1: waiting_on = %+v, want item:%s", wait, defectID)
	}

	// Fix lands on trunk through another commit and the defect item is closed.
	repairedTip := ownerCommit(t, f.root, "gate-fix.txt")
	runGit(t, f.root, "update-ref", GreenRef, repairedTip)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, defectID, "fixed on trunk", "operator", l.cfg.Now())
		return err
	})

	// Pass 2: candID is released, rebased onto repairedTip, and gated again with no worker run.
	res2 := &LoopResult{}
	if stop, err := l.pass(ctx, res2); err != nil || stop == StopFault {
		t.Fatalf("pass 2 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res2)

	candRuns := steps.workerRunsFor(candID)
	if candRuns != 1 {
		t.Fatalf("candID worker runs = %d, want 1 (no new worker run)", candRuns)
	}
	if len(candGates) != 2 {
		t.Fatalf("candID gate calls = %d, want 2", len(candGates))
	}
	if candGates[1].RunID != candGates[0].RunID {
		t.Fatalf("re-gated run = %s, want same run %s", candGates[1].RunID, candGates[0].RunID)
	}
	if candGates[1].BaseSHA != repairedTip {
		t.Fatalf("re-gated base = %s, want %s", candGates[1].BaseSHA, repairedTip)
	}
	if got := fixerState(t, f, candID); got != StateLanded {
		t.Fatalf("after pass 2: candID state = %s, want %s", got, StateLanded)
	}
}

func TestConsumerInstalledGateFaultAlertsAndHoldsWithoutDefectOrWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, digestV1, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# broken-installed-v1\nexit 6\n")
	f, l, _ := workflowLoopFixture(t, "")
	makeConsumerRepoFixture(t, f)
	l.cfg.ChildEnv = gateEnv
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "fast-ok.json"),
		`{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`)
	runGit(t, f.root, "add", "tools/gate/checks/fast-ok.json")
	runGit(t, f.root, "commit", "-qm", "chore: add fast-ok check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Consumer feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, false)
	var candGates []Candidate
	var gateHealthy bool
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
	}
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		candGates = append(candGates, c)
		if !gateHealthy {
			return GateOutcome{Outcome: GateErrored, ErrorDetail: "flag provided but not defined: -bad"}, nil
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}
	l.cfg.Steps = steps

	// Pass 1: candID runs, hits GateErrored, direct checks pass, and repository lacks tools/tillr-gate/.
	res1 := &LoopResult{}
	if stop, err := l.pass(ctx, res1); err != nil || stop == StopFault {
		t.Fatalf("pass 1 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res1)

	candRuns := steps.workerRunsFor(candID)
	if candRuns != 1 {
		t.Fatalf("after pass 1: candID worker runs = %d, want 1", candRuns)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var defectCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defectCount); err != nil {
			return err
		}
		if defectCount != 0 {
			t.Fatalf("defect item count = %d, want 0", defectCount)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		flt, ok := faults[candID]
		if !ok || flt.Reason != ReasonInstalledGateFault {
			t.Fatalf("candID fault = %+v (ok=%v), want %q", flt, ok, ReasonInstalledGateFault)
		}
		if flt.GateDigest != digestV1 {
			t.Fatalf("fault GateDigest = %q, want %q", flt.GateDigest, digestV1)
		}
		for _, want := range []string{StopGateHarnessError, digestV1, "flag provided but not defined: -bad"} {
			if !strings.Contains(flt.Detail, want) {
				t.Fatalf("fault Detail %q missing %q", flt.Detail, want)
			}
		}
		var movers []string
		rows, err := r.Query(`SELECT authorized_mover FROM holds WHERE item_id=? AND state=?`, candID, item.HoldStateActive)
		if err != nil {
			return err
		}
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				rows.Close()
				return err
			}
			movers = append(movers, m)
		}
		rows.Close()
		// Consumer repositories escalate this source-code fault to the operator rather
		// than filing an investigation item they cannot build.
		if len(movers) != 1 || movers[0] != "operator" || flt.ClearKind == "item" || flt.ClearItem != "" {
			t.Fatalf("active holds movers = %+v, fault = %+v, want a consumer escalation", movers, flt)
		}
		answer, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), StorePath: f.storePath}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		var foundRow bool
		for _, row := range answer.Rows {
			if row.ItemID == candID {
				foundRow = true
				for _, want := range []string{"operator", "consumer repositories do not file drain-hold code items"} {
					if !strings.Contains(row.Mover, want) {
						t.Fatalf("why mover %q missing %q", row.Mover, want)
					}
				}
			}
		}
		if !foundRow {
			t.Fatalf("why answer missing row for %s", candID)
		}
		evs, err := r.EventsOfKind(0, alarms.InstalledGateFaultKind)
		if err != nil {
			return err
		}
		if len(evs) != 1 {
			t.Fatalf("installed-gate-fault events = %d, want 1", len(evs))
		}
		var alertPayload map[string]any
		if err := json.Unmarshal(evs[0].Payload, &alertPayload); err != nil {
			return err
		}
		if alertPayload["trigger"] != StopGateHarnessError {
			t.Fatalf("alert trigger = %v, want %q", alertPayload["trigger"], StopGateHarnessError)
		}
		if alertPayload["installed_digest"] != digestV1 {
			t.Fatalf("alert installed_digest = %v, want %q", alertPayload["installed_digest"], digestV1)
		}
		if alertPayload["detail"] != "flag provided but not defined: -bad" {
			t.Fatalf("alert detail = %v, want failing output", alertPayload["detail"])
		}
		msg, _ := alertPayload["message"].(string)
		if !strings.Contains(msg, "installed tillr build") {
			t.Fatalf("alert message %q does not say fault is in the installed tillr build", msg)
		}
		activeAlarms, err := alarms.Read(r, l.cfg.Now(), nil)
		if err != nil {
			return err
		}
		var foundAlarm bool
		for _, a := range activeAlarms {
			if a.Kind == alarms.InstalledGateFault {
				foundAlarm = true
			}
		}
		if !foundAlarm {
			t.Fatalf("expected active %s alarm, got %+v", alarms.InstalledGateFault, activeAlarms)
		}
		return nil
	})

	// Install a repaired tillr-gate binary (digest advances) and pass the gate on Pass 2.
	_, _, gateEnv2 := installFakeTillrGateEnv(t, "#!/bin/sh\n# repaired-installed-v2\nexit 0\n")
	l.cfg.ChildEnv = gateEnv2
	gateHealthy = true
	if err := l.releaseAdvancedGateDigestFaults(ctx); err != nil {
		t.Fatal(err)
	}
	res2 := &LoopResult{}
	if stop, err := l.pass(ctx, res2); err != nil || stop == StopFault {
		t.Fatalf("pass 2 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res2)

	candRuns = steps.workerRunsFor(candID)
	if candRuns != 1 {
		t.Fatalf("after pass 2: candID worker runs = %d, want 1 (no new worker run)", candRuns)
	}
	if len(candGates) != 2 || candGates[1].RunID != candGates[0].RunID {
		t.Fatalf("candGates = %+v, want 2 gate calls on same run", candGates)
	}
	if got := fixerState(t, f, candID); got != StateLanded {
		t.Fatalf("after pass 2: candID state = %s, want %s", got, StateLanded)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults[candID]; ok {
			t.Fatalf("expected fault on %s to be cleared, got %+v", candID, faults[candID])
		}
		activeAlarms, err := alarms.Read(r, l.cfg.Now(), nil)
		if err != nil {
			return err
		}
		for _, a := range activeAlarms {
			if a.Kind == alarms.InstalledGateFault {
				t.Fatalf("expected %s alarm to clear, got %+v", alarms.InstalledGateFault, activeAlarms)
			}
		}
		return nil
	})
}

func TestConsumerInstalledGateFaultReleasesOnLaterVerdictWithoutDigestAdvance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, _, gateEnv := installFakeTillrGateEnv(t, "#!/bin/sh\n# same-installed-v1\nexit 0\n")
	f, l, _ := workflowLoopFixture(t, "")
	makeConsumerRepoFixture(t, f)
	l.cfg.ChildEnv = gateEnv
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools", "gate", "checks", "fast-ok.json"),
		`{"id":"fast-ok","label":"ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`)
	runGit(t, f.root, "add", "tools/gate/checks/fast-ok.json")
	runGit(t, f.root, "commit", "-qm", "chore: add fast-ok check")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	candID := fileFixtureRequestWith(t, f, "Consumer feature work.\n", "build", item.SingleWorkerWorkflow, []string{"cand.txt"}, false)
	var candGates []Candidate
	var gateHealthy bool
	steps := &testFixSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
	}
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		candGates = append(candGates, c)
		if !gateHealthy {
			return GateOutcome{Outcome: GateErrored, ErrorDetail: "check declaration mismatch"}, nil
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}
	l.cfg.Steps = steps

	// Pass 1 holds candID with ReasonInstalledGateFault.
	res1 := &LoopResult{}
	if stop, err := l.pass(ctx, res1); err != nil || stop == StopFault {
		t.Fatalf("pass 1 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res1)

	if len(candGates) != 1 {
		t.Fatalf("gate calls = %d, want 1", len(candGates))
	}

	// Simulate a later gate on the same candidate reaching a verdict without changing the binary digest.
	gateHealthy = true
	runID := candGates[0].RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       GateVerdictKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{"result":"pass","checks":[]}`),
			At:         l.cfg.Now().UTC(),
		})
		return err
	})

	if err := l.releaseAdvancedGateDigestFaults(ctx); err != nil {
		t.Fatal(err)
	}
	res2 := &LoopResult{}
	if stop, err := l.pass(ctx, res2); err != nil || stop == StopFault {
		t.Fatalf("pass 2 = (%q, %v), want no fault", stop, err)
	}
	drainOwned(t, l, res2)

	candRuns := steps.workerRunsFor(candID)
	if candRuns != 1 {
		t.Fatalf("after pass 2: candID worker runs = %d, want 1 (no new worker run)", candRuns)
	}
	if got := fixerState(t, f, candID); got != StateLanded {
		t.Fatalf("after pass 2: candID state = %s, want %s", got, StateLanded)
	}
}

func TestRunDirectGateChecksRejectsInvalidFastTimeoutDeclaration(t *testing.T) {
	wt := t.TempDir()
	checksDir := filepath.Join(wt, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := `{"id":"bad","label":"bad","command":["true"],"scope":"tree","tier":"fast","budget_ms":1000,"timeout_ms":5000}`
	if err := os.WriteFile(filepath.Join(checksDir, "bad.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	passed, detail, err := runDirectGateChecks(context.Background(), wt, "", "", wt)
	if err != nil {
		t.Fatalf("runDirectGateChecks error: %v", err)
	}
	if passed {
		t.Fatalf("runDirectGateChecks unexpectedly passed on invalid fast timeout_ms declaration")
	}
	if !strings.Contains(detail, "timeout_ms is not allowed for tier fast") {
		t.Fatalf("expected timeout_ms validation error in detail, got %q", detail)
	}
}

func TestAttemptGateRecoveryRespectsMaxConcurrentGates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	f := newRefusalLoopFixture(t, "item-rec-sem")
	_, _, childEnv := installFakeTillrGateEnv(t, "#!/bin/sh\nexit 0\n")

	recoveryEntered := make(chan struct{}, 1)
	recoveryRelease := make(chan struct{})
	steps := &gateRecoveryTestSteps{
		storePath: f.storePath,
		gateWithBinaryFn: func(ctx context.Context, c Candidate, gateBin string) (GateOutcome, error) {
			select {
			case recoveryEntered <- struct{}{}:
			default:
			}
			<-recoveryRelease
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}

	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.ChildEnv = childEnv
	l.cfg.MaxConcurrentGates = 1
	l.gateLand.GateSem = NewGateSemaphore(1)

	c := stageCandidateForRecoveryTest(t, f, l, "item-rec-sem", "lane-1", map[string]string{
		"tools/tillr-gate/go.mod":                  "module example.com/test-tillr-gate\n\ngo 1.22\n",
		"tools/tillr-gate/main.go":                 "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"ok\") }\n",
		"tools/gate/checks/fast-ok.json":           `{"id":"fast-ok","label":"fast ok","scope":"tree","tier":"fast","budget_ms":100,"reads":["."],"command":["true"]}`,
		"tools/gate/checks/change-ok.json":         `{"id":"change-ok","label":"change ok","scope":"change","tier":"fast","budget_ms":100,"reads":["."],"command":["sh","-c","test -n \"$1\" && test -n \"$2\"","change-ok"]}`,
		"tools/tillr-drain/drain/gate_recovery.go": "// touch heavy path\n",
	}, []string{"tools/tillr-gate/", "tools/gate/checks/", "tools/tillr-drain/"})

	// Hold the single ordinary heavy gate slot with another active heavy gate.
	otherPermit, err := l.acquireGateSlot(ctx, Candidate{
		ItemID:                "item-other",
		LaneID:                "lane-2",
		CandidateChangedPaths: []string{"tools/tillr-drain/drain/loop.go"},
	}, false)
	if err != nil {
		t.Fatalf("acquireGateSlot(other): %v", err)
	}

	type recResult struct {
		out GateOutcome
		ok  bool
		err error
	}
	done := make(chan recResult, 1)
	go func() {
		out, ok, err := l.attemptGateRecovery(ctx, c, "gate-external-error")
		done <- recResult{out: out, ok: ok, err: err}
	}()

	// GateWithBinary must not start while the other heavy gate holds the slot;
	// wait until attemptGateRecovery actually queues on the semaphore.
	queueDeadline := time.Now().Add(hangGuard)
	for {
		if l.gateLand.GateSem.Snapshot().HeavyQueued >= 1 {
			break
		}
		if time.Now().After(queueDeadline) {
			otherPermit.Release()
			close(recoveryRelease)
			t.Fatal("timed out waiting for attemptGateRecovery to queue on gate semaphore")
		}
		select {
		case <-recoveryEntered:
			otherPermit.Release()
			close(recoveryRelease)
			t.Fatal("attemptGateRecovery started GateWithBinary while --max-concurrent-gates 1 slot was held")
		case res := <-done:
			otherPermit.Release()
			close(recoveryRelease)
			t.Fatalf("attemptGateRecovery returned early without waiting for gate slot: %+v", res)
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case <-recoveryEntered:
		otherPermit.Release()
		close(recoveryRelease)
		t.Fatal("attemptGateRecovery started GateWithBinary while --max-concurrent-gates 1 slot was held")
	default:
	}

	// Releasing the other gate's permit unblocks GateWithBinary.
	otherPermit.Release()
	select {
	case <-recoveryEntered:
	case <-time.After(hangGuard):
		close(recoveryRelease)
		t.Fatal("timed out waiting for GateWithBinary after releasing active gate permit")
	}

	// While GateWithBinary is running, a second heavy gate must block on the semaphore.
	secondAcquired := make(chan struct{}, 1)
	secondCtx, secondCancel := context.WithCancel(ctx)
	defer secondCancel()
	go func() {
		p, err := l.acquireGateSlot(secondCtx, Candidate{
			ItemID:                "item-second",
			LaneID:                "lane-2",
			CandidateChangedPaths: []string{"tools/tillr-drain/drain/loop.go"},
		}, false)
		if err == nil {
			p.Release()
			secondAcquired <- struct{}{}
		}
	}()

	select {
	case <-secondAcquired:
		close(recoveryRelease)
		t.Fatal("second heavy gate acquired slot while attemptGateRecovery GateWithBinary was running")
	case <-time.After(150 * time.Millisecond):
	}

	close(recoveryRelease)
	res := <-done
	if res.err != nil || !res.ok || res.out.Outcome != GatePassed {
		t.Fatalf("attemptGateRecovery = (%+v, %v, %v), want (GatePassed, true, nil)", res.out, res.ok, res.err)
	}

	select {
	case <-secondAcquired:
	case <-time.After(hangGuard):
		t.Fatal("second heavy gate did not acquire slot after attemptGateRecovery finished")
	}

	if snap := l.gateLand.GateSem.Snapshot(); snap != (GateSemaphoreSnapshot{}) {
		t.Fatalf("final semaphore snapshot = %+v, want all zero", snap)
	}
}
