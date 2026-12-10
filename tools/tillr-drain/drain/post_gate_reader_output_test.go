package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
	"github.com/mschulkind-oss/tillr-run/run"
)

func TestPostGateReaderBriefIncludesResultDoneAndPassesPreflightWithSavedWords(t *testing.T) {
	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}

	verdictPath := filepath.Join(t.TempDir(), "verdict.json")
	savedWords := "Please keep {{LITERAL}} braces intact.\n"
	rawBrief := "Review instructions.\n\n## Files\n\n- Verdict file: " + postGateVerdictToken + "\n" +
		requestWordsSuffix([]byte(savedWords))

	formatted := formatPostGateReaderBrief(rawBrief, verdictPath)
	if !strings.Contains(formatted, "RESULT: done") {
		t.Fatalf("formatted brief missing RESULT: done ending contract:\n%s", formatted)
	}
	if !strings.Contains(formatted, verdictPath) {
		t.Fatalf("formatted brief missing verdict path %q:\n%s", verdictPath, formatted)
	}
	if strings.Contains(formatted, postGateVerdictToken) {
		t.Fatalf("formatted brief still contains unreplaced token %q", postGateVerdictToken)
	}
	suffix := requestWordsSuffix([]byte(savedWords))
	if !strings.HasSuffix(formatted, suffix) {
		t.Fatalf("formatted brief broke trailing saved-words suffix:\n%s", formatted)
	}

	stageDir := t.TempDir()
	briefPath := filepath.Join(stageDir, BriefFile)
	files := map[string]string{
		BriefFile:            formatted,
		braceLiteralsFile:    "1\n",
		"brief-kind":         "post-gate-reader\n",
		endingCapabilityFile: run.EndingFooter + "\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(stageDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-c", `. "$1"; PROG=run-pi; preflight_brief "$2"`, "test", preflight, briefPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief rejected formatted post-gate reader brief with saved words: %v: %s", err, out)
	}

	exit0 := 0
	ending := run.ResolveStatedEnding(run.StatedEndingInput{
		Backend:    "pi",
		Capability: run.EndingFooter,
		State:      run.StateExited,
		EndCause:   run.EndNormalExit,
		ExitCode:   &exit0,
		ReportBody: "Wrote verdict to " + verdictPath + ".\n\nRESULT: done\n",
	})
	if ending == nil || ending.Cause != "submitted" || ending.Source != "footer" {
		t.Fatalf("ResolveStatedEnding = %+v, want {Cause:submitted Source:footer}", ending)
	}
}

type pgrOutputSteps struct {
	leaseClaimingSteps
	onRun func(req run.Request) (verdictFile string, altVerdict string, reportBody string, statedEnding *run.StatedEnding)

	mu     sync.Mutex
	runIDs []string
	briefs map[string]string
}

func (s *pgrOutputSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	var briefPath string
	for i := 0; i+1 < len(req.Command); i++ {
		if req.Command[i] == "--brief" {
			briefPath = req.Command[i+1]
			break
		}
	}
	if briefPath != "" {
		if body, err := os.ReadFile(briefPath); err == nil {
			s.mu.Lock()
			if s.briefs == nil {
				s.briefs = map[string]string{}
			}
			s.briefs[req.RunID] = string(body)
			s.mu.Unlock()
		}
	}

	verdictFile, altVerdict, reportBody, statedEnding := s.onRun(req)
	outDir := nodeOutputsDir(s.root, req.RunID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return run.Record{}, "", err
	}
	if verdictFile != "" {
		if err := os.WriteFile(filepath.Join(outDir, postGateVerdictFile), []byte(verdictFile), 0o644); err != nil {
			return run.Record{}, "", err
		}
	}
	if altVerdict != "" {
		if err := os.WriteFile(filepath.Join(outDir, "verdict"), []byte(altVerdict), 0o644); err != nil {
			return run.Record{}, "", err
		}
	}

	// Delegate lease claim + run.Apply to leaseClaimingSteps (with no verdict write there).
	rec, logPath, err := s.leaseClaimingSteps.Run(ctx, req)
	if err != nil {
		return rec, logPath, err
	}
	if reportBody != "" {
		reportPath := filepath.Join(filepath.Dir(briefPath), req.RunID+".report.md")
		if err := os.WriteFile(reportPath, []byte(reportBody), 0o644); err != nil {
			return run.Record{}, "", err
		}
		rec.ArtifactRefs = append(rec.ArtifactRefs, run.ArtifactRef{Kind: "report", Ref: reportPath})
	}
	if statedEnding != nil {
		rec.StatedEnding = statedEnding
		durableDir := run.DurableDir(filepath.Join(s.root, ".tillr", "lanes", req.LaneID), req.RunID)
		if briefPath != "" {
			// Derive lane dir from staged node dir (<lane>/nodes/<runID>/brief.md).
			laneDir := filepath.Dir(filepath.Dir(filepath.Dir(briefPath)))
			durableDir = run.DurableDir(laneDir, req.RunID)
		}
		if err := os.MkdirAll(durableDir, 0o755); err == nil {
			_ = run.WriteStatedEnding(durableDir, statedEnding)
		}
	}
	s.mu.Lock()
	s.runIDs = append(s.runIDs, req.RunID)
	s.mu.Unlock()
	return rec, logPath, nil
}

func TestPostGateReaderOutputCaptureAndSettlement(t *testing.T) {
	ctx := context.Background()
	policy := &Policy{
		DefaultBackend: "fixture",
		Backends:       map[string]Backend{"fixture": {Adapter: "fixture"}},
		Seats: map[string]string{
			reviewcheck.ReaderCompliance: "fixture",
			reviewcheck.ReaderReview:     "fixture",
		},
	}

	readDurableEnding := func(t *testing.T, laneDir, runID string) run.StatedEnding {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(run.DurableDir(laneDir, runID), run.EndingRecordFile))
		if err != nil {
			t.Fatalf("read ending.json for %s: %v", runID, err)
		}
		var se run.StatedEnding
		if err := json.Unmarshal(raw, &se); err != nil {
			t.Fatalf("unmarshal ending.json for %s: %v", runID, err)
		}
		return se
	}

	t.Run("direct verdict file settles missing-output run to submitted and brief carries RESULT done", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-direct", p.base, head)

		steps := &pgrOutputSteps{
			leaseClaimingSteps: leaseClaimingSteps{
				storePath: p.l.cfg.Store,
				root:      p.l.cfg.Root,
				now:       p.l.cfg.Now,
			},
			onRun: func(req run.Request) (string, string, string, *run.StatedEnding) {
				se := &run.StatedEnding{Cause: "missing-output", Source: "silent-exit"}
				if req.Seat == reviewcheck.ReaderCompliance {
					return pgCompliancePass, "", "", se
				}
				return pgLandingPass("notes/a.txt"), "", "", se
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true")
		}
		if len(steps.runIDs) != 2 {
			t.Fatalf("expected 2 reader runs, got %d (%v)", len(steps.runIDs), steps.runIDs)
		}
		laneDir := p.l.laneDirPath(c.LaneID)
		for _, rid := range steps.runIDs {
			if !strings.Contains(steps.briefs[rid], "RESULT: done") {
				t.Fatalf("reader %s brief missing RESULT: done", rid)
			}
			se := readDurableEnding(t, laneDir, rid)
			if se.Cause != "submitted" || se.Source != "verdict-file" {
				t.Fatalf("reader %s ending = %+v, want {Cause:submitted Source:verdict-file}", rid, se)
			}
		}
	})

	t.Run("fenced JSON in verdict file is unwrapped and advances", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-fenced", p.base, head)

		steps := &pgrOutputSteps{
			leaseClaimingSteps: leaseClaimingSteps{
				storePath: p.l.cfg.Store,
				root:      p.l.cfg.Root,
				now:       p.l.cfg.Now,
			},
			onRun: func(req run.Request) (string, string, string, *run.StatedEnding) {
				body := pgLandingPass("notes/a.txt")
				if req.Seat == reviewcheck.ReaderCompliance {
					body = pgCompliancePass
				}
				return "```json\n" + body + "\n```\n", "", "", &run.StatedEnding{Cause: "submitted", Source: "footer"}
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true")
		}
		if len(steps.runIDs) != 2 {
			t.Fatalf("expected 2 reader runs (no retry), got %d", len(steps.runIDs))
		}
	})

	t.Run("missing verdict file falls back to report JSON, persists verdict.json, and settles submitted", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-report-fallback", p.base, head)

		steps := &pgrOutputSteps{
			leaseClaimingSteps: leaseClaimingSteps{
				storePath: p.l.cfg.Store,
				root:      p.l.cfg.Root,
				now:       p.l.cfg.Now,
			},
			onRun: func(req run.Request) (string, string, string, *run.StatedEnding) {
				body := pgLandingPass("notes/a.txt")
				if req.Seat == reviewcheck.ReaderCompliance {
					body = pgCompliancePass
				}
				report := "Reviewed the candidate.\n\n```json\n" + body + "\n```\n\nRESULT: done\n"
				return "", "", report, &run.StatedEnding{Cause: "missing-output", Source: "silent-exit"}
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true")
		}
		if len(steps.runIDs) != 2 {
			t.Fatalf("expected 2 reader runs (no retry), got %d", len(steps.runIDs))
		}
		laneDir := p.l.laneDirPath(c.LaneID)
		for _, rid := range steps.runIDs {
			persisted, err := os.ReadFile(filepath.Join(nodeOutputsDir(p.l.cfg.Root, rid), postGateVerdictFile))
			if err != nil || !json.Valid(persisted) {
				t.Fatalf("expected persisted valid verdict.json for %s, got (%q, %v)", rid, string(persisted), err)
			}
			se := readDurableEnding(t, laneDir, rid)
			if se.Cause != "submitted" || se.Source != "verdict-fallback" {
				t.Fatalf("reader %s ending = %+v, want {Cause:submitted Source:verdict-fallback}", rid, se)
			}
		}
	})

	t.Run("alternate outputs/verdict filename is captured and persisted", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-alt-verdict", p.base, head)

		steps := &pgrOutputSteps{
			leaseClaimingSteps: leaseClaimingSteps{
				storePath: p.l.cfg.Store,
				root:      p.l.cfg.Root,
				now:       p.l.cfg.Now,
			},
			onRun: func(req run.Request) (string, string, string, *run.StatedEnding) {
				body := pgLandingPass("notes/a.txt")
				if req.Seat == reviewcheck.ReaderCompliance {
					body = pgCompliancePass
				}
				return "", body, "", &run.StatedEnding{Cause: "missing-output", Source: "silent-exit"}
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if !advance {
			t.Fatalf("postGateReview advance = false, want true")
		}
	})

	t.Run("genuinely missing output still fails unreadable without faking submitted ending", func(t *testing.T) {
		p := newPGFixture(t, "item-a")
		head := p.commit(t, "add note", map[string]string{"notes/a.txt": "clean\n"})
		c := p.candidate("item-a", "run-item-a-truly-missing", p.base, head)

		steps := &pgrOutputSteps{
			leaseClaimingSteps: leaseClaimingSteps{
				storePath: p.l.cfg.Store,
				root:      p.l.cfg.Root,
				now:       p.l.cfg.Now,
			},
			onRun: func(req run.Request) (string, string, string, *run.StatedEnding) {
				return "", "", "No verdict produced here.\n", &run.StatedEnding{Cause: "missing-output", Source: "silent-exit"}
			},
		}
		p.l.cfg.Steps = steps
		p.l.cfg.Policy = policy
		p.l.cfg.PostGateReaders = nil
		leaseLaneForTest(t, p.l.cfg.Store, c.LaneID, c.RunID, p.l.cfg.Now().UTC())

		advance, err := p.l.postGateReview(ctx, c, &LoopResult{})
		if err != nil {
			t.Fatalf("postGateReview error: %v", err)
		}
		if advance {
			t.Fatalf("postGateReview advance = true, want false when no verdict is produced")
		}
		laneDir := p.l.laneDirPath(c.LaneID)
		for _, rid := range steps.runIDs {
			se := readDurableEnding(t, laneDir, rid)
			if se.Cause != "missing-output" {
				t.Fatalf("reader %s ending = %+v, want Cause=missing-output preserved", rid, se)
			}
		}
	})
}
