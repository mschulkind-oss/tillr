package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestInterruptedDesignerCompactionReconcilesCheckpoint(t *testing.T) {
	for _, mode := range []string{"before-checkpoint", "after-checkpoint", "after-receipt", "new-dispatch"} {
		t.Run(mode, func(t *testing.T) {
			f, l, _ := commentFixture(t, "")
			number := 1
			server := stubReview(t, &number)
			defer server.Close()
			id := takeFixtureComment(t, f, server.URL)
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session")
			marker := filepath.Join(dir, "invoked")
			writeForkFile(t, transcript, "{\"type\":\"session\"}\n")
			size, _ := os.Stat(transcript)
			journal := compactionJournal{SessionID: "11111111-1111-4111-8111-111111111111", Checkpoint: "previous-run", Transcript: transcript, Offset: size.Size(), RunID: "first-compacting-run", ItemID: id}
			putDesigner(t, f, lastDesigner{Document: "docs/design/example.md", SessionID: journal.SessionID, RunID: journal.Checkpoint, Transcript: transcript})
			req := run.Request{RunID: journal.RunID, ItemID: id, LaneID: "desk-example", Command: []string{filepath.Join(dir, "adapter")}}
			if mode == "new-dispatch" {
				req.RunID = "second-compacting-run"
			}
			decision := Decision{ItemID: req.ItemID, LaneID: req.LaneID, DesignerSessionID: journal.SessionID, DesignerReason: "resumed-compacted", RunRequest: &req}
			if err := os.MkdirAll(RunDir(f.root, req.RunID), 0755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(dir, "compact"), "#!/bin/sh\ntouch '"+marker+"'\n")
			os.Chmod(filepath.Join(dir, "compact"), 0755)
			if mode != "before-checkpoint" {
				file, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0644)
				if err != nil {
					t.Fatal(err)
				}
				file.WriteString("{\"type\":\"compaction\",\"tokensBefore\":50000,\"contextTokenFacts\":{\"after\":{\"tokens\":20000}},\"usage\":{\"totalTokens\":1200,\"cost\":{\"total\":0.12}}}\n")
				file.Close()
			}
			if mode == "after-receipt" {
				before, after, tokens, cost := 50000, 20000, int64(1200), 0.12
				journal.Receipt = &designerCompaction{TokensBefore: &before, TokensAfter: &after, Tokens: &tokens, CostUSD: &cost}
			}
			path := designerCompactionFile(l, journal.SessionID, journal.Checkpoint)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(journal)
			if err := os.WriteFile(path, raw, 0644); err != nil {
				t.Fatal(err)
			}
			err := l.compactDesigner(context.Background(), decision)
			if mode == "before-checkpoint" {
				if err == nil || !strings.Contains(err.Error(), "ambiguous") {
					t.Fatalf("expected ambiguous completion, got %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(filepath.Join(RunDir(f.root, req.RunID), "compaction.json"))
				if err != nil || !strings.Contains(string(raw), "0.12") {
					t.Fatalf("receipt %s %v", raw, err)
				}
			}
			if mode == "new-dispatch" {
				req.RunID = "third-compacting-run"
				if err := os.MkdirAll(RunDir(f.root, req.RunID), 0755); err != nil {
					t.Fatal(err)
				}
				if err := l.compactDesigner(context.Background(), decision); err != nil {
					t.Fatal(err)
				}
				st, err := store.OpenRead(context.Background(), f.storePath)
				if err != nil {
					t.Fatal(err)
				}
				err = st.ReadTx(context.Background(), func(r *store.Reader) error {
					var count int
					if err := r.QueryRow("SELECT count(*) FROM events WHERE kind=?", designerCompactedKind).Scan(&count); err != nil {
						return err
					}
					if count != 1 {
						t.Fatalf("charged compaction %d times", count)
					}
					return nil
				})
				st.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("repeated interrupted compaction")
			}
		})
	}
}

func TestEnsureDesignerCompactionResolvesCommentAndNonCommentItems(t *testing.T) {
	const doc = "docs/design/example.md"
	const session = "11111111-1111-4111-8111-111111111111"

	cases := []struct {
		name  string
		setup func(t *testing.T, f refusalLoopFixture, serverURL string) (itemID, deskDoc string)
	}{
		{
			name: "comment batch item",
			setup: func(t *testing.T, f refusalLoopFixture, serverURL string) (string, string) {
				return takeFixtureComment(t, f, serverURL), ""
			},
		},
		{
			name: "non-comment design item with DeskDocument",
			setup: func(t *testing.T, f refusalLoopFixture, _ string) (string, string) {
				return "item-design-example", doc
			},
		},
		{
			name: "non-comment graduate item resolved from item metadata",
			setup: func(t *testing.T, f refusalLoopFixture, _ string) (string, string) {
				const id = "item-graduate-example"
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(
						`INSERT INTO items(item_id, title, kind, state, rank, design_doc, seat, updated_at, event_seq) VALUES(?, ?, 'work', 'in-queue', '001', ?, 'design', 1, 1)`,
						id, "Graduate example", doc,
					)
					return err
				})
				return id, ""
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := commentFixture(t, "")
			number := 1
			server := stubReview(t, &number)
			defer server.Close()

			id, deskDoc := tc.setup(t, f, server.URL)
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session")
			marker := filepath.Join(dir, "invoked")
			writeForkFile(t, transcript, "{\"type\":\"session\"}\n")
			putDesigner(t, f, lastDesigner{
				Document:   doc,
				SessionID:  session,
				RunID:      "previous-run",
				Transcript: transcript,
			})
			writeForkFile(t, filepath.Join(dir, "compact"), fmt.Sprintf("#!/bin/sh\ntouch '%s'\necho '{\"tokens_before\":50,\"tokens_after\":10}'\n", marker))
			if err := os.Chmod(filepath.Join(dir, "compact"), 0755); err != nil {
				t.Fatal(err)
			}

			runID := fmt.Sprintf("compacting-run-%d", i)
			if err := os.MkdirAll(RunDir(f.root, runID), 0755); err != nil {
				t.Fatal(err)
			}
			req := run.Request{
				RunID:   runID,
				ItemID:  id,
				LaneID:  "desk-example",
				Command: []string{filepath.Join(dir, "adapter")},
			}
			if err := os.MkdirAll(l.laneTarget(req.LaneID), 0755); err != nil {
				t.Fatal(err)
			}
			decision := Decision{
				ItemID:            id,
				LaneID:            req.LaneID,
				DeskDocument:      deskDoc,
				DesignerSessionID: session,
				DesignerReason:    "resumed-compacted",
				RunRequest:        &req,
			}

			j, err := l.ensureDesignerCompaction(context.Background(), decision)
			if err != nil {
				t.Fatalf("ensureDesignerCompaction(%s): %v", id, err)
			}
			if j == nil || j.Receipt == nil || *j.Receipt.TokensBefore != 50 || *j.Receipt.TokensAfter != 10 {
				t.Fatalf("unexpected compaction journal: %+v", j)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("expected compact command to run: %v", err)
			}
		})
	}
}

func TestCompactDesignerAcrossPooledWorktrees(t *testing.T) {
	const (
		doc     = "docs/design/example.md"
		session = "c7fc65d5-0ebc-4a35-8581-641cf9747625"
	)

	t.Run("cross-worktree session file resolves deterministically", func(t *testing.T) {
		f, l, _ := commentFixture(t, "")
		number := 1
		server := stubReview(t, &number)
		defer server.Close()
		id := takeFixtureComment(t, f, server.URL)

		dir := t.TempDir()
		runPi := filepath.Join(dir, "run-pi")
		writeForkFile(t, runPi, "#!/bin/sh\n")
		if err := os.Chmod(runPi, 0755); err != nil {
			t.Fatal(err)
		}

		// Simulate a transcript originally created under pool slot A, while the
		// current dispatch runs in a different worktree (desk-example / slot B).
		slotATranscript := filepath.Join(dir, "sessions", "--pool-lanes-slot-1-worktree--", "2026-01-01T00-00-00-000Z_"+session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(slotATranscript), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, slotATranscript, "{\"type\":\"session\",\"id\":\""+session+"\"}\n")
		putDesigner(t, f, lastDesigner{
			Document:   doc,
			SessionID:  session,
			RunID:      "previous-run-slot-1",
			Backend:    "pi-designer",
			Model:      "fixture-model",
			Transcript: slotATranscript,
		})

		// Stub tillr-run pi-compact that requires --session-file to point at
		// slot A's transcript (matching real Pi behavior where bare --session-id
		// from slot B aborts with a cross-project fork prompt).
		argvFile := filepath.Join(dir, "argv")
		runStub := filepath.Join(dir, "tillr-run")
		writeForkFile(t, runStub, `#!/bin/sh
printf '%s\n' "$@" > '`+argvFile+`'
session_file=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--session-file" ]; then
    session_file="$2"
    shift 2
    continue
  fi
  shift
done
if [ "$session_file" != "`+slotATranscript+`" ]; then
  echo "compact: Pi exited before answering get_state (missing --session-file)" >&2
  exit 1
fi
echo '{"tokens_before":50000,"tokens_after":20000,"tokens":1200,"cost_usd":0.12}'
`)
		if err := os.Chmod(runStub, 0755); err != nil {
			t.Fatal(err)
		}
		l.cfg.GetEnv = mapEnv(map[string]string{"TILLR_RUN_BIN": runStub})

		runID := "compacting-run-slot-2"
		if err := os.MkdirAll(RunDir(f.root, runID), 0755); err != nil {
			t.Fatal(err)
		}
		req := run.Request{
			RunID:   runID,
			ItemID:  id,
			LaneID:  "desk-example",
			Backend: "pi-designer",
			Command: []string{runPi, "--backend", "pi-designer", "--model", "fixture-model"},
		}
		if err := os.MkdirAll(l.laneTarget(req.LaneID), 0755); err != nil {
			t.Fatal(err)
		}
		decision := Decision{
			ItemID:            id,
			LaneID:            req.LaneID,
			DeskDocument:      doc,
			DesignerSessionID: session,
			DesignerReason:    "resumed-compacted",
			RunRequest:        &req,
		}

		j, err := l.ensureDesignerCompaction(context.Background(), decision)
		if err != nil {
			t.Fatalf("expected cross-worktree compaction to succeed, got: %v", err)
		}
		if j == nil || j.Receipt == nil || *j.Receipt.TokensBefore != 50000 || *j.Receipt.TokensAfter != 20000 {
			t.Fatalf("unexpected compaction journal: %+v", j)
		}
		argvRaw, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(argvRaw), "--session-file\n"+slotATranscript+"\n") {
			t.Fatalf("expected --session-file %q in pi-compact argv, got:\n%s", slotATranscript, argvRaw)
		}
	})

	t.Run("genuine failed compaction returns clear error and refuses unsafe retry", func(t *testing.T) {
		f, l, _ := commentFixture(t, "")
		number := 1
		server := stubReview(t, &number)
		defer server.Close()
		id := takeFixtureComment(t, f, server.URL)

		dir := t.TempDir()
		runPi := filepath.Join(dir, "run-pi")
		writeForkFile(t, runPi, "#!/bin/sh\n")
		if err := os.Chmod(runPi, 0755); err != nil {
			t.Fatal(err)
		}

		transcript := filepath.Join(dir, "sessions", "--pool-lanes-slot-1-worktree--", "2026-01-01T00-00-00-000Z_"+session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, transcript, "{\"type\":\"session\",\"id\":\""+session+"\"}\n")
		putDesigner(t, f, lastDesigner{
			Document:   doc,
			SessionID:  session,
			RunID:      "previous-run-failed",
			Backend:    "pi-designer",
			Model:      "fixture-model",
			Transcript: transcript,
		})

		runStub := filepath.Join(dir, "tillr-run")
		writeForkFile(t, runStub, "#!/bin/sh\necho 'compact: provider returned 500' >&2\nexit 1\n")
		if err := os.Chmod(runStub, 0755); err != nil {
			t.Fatal(err)
		}
		l.cfg.GetEnv = mapEnv(map[string]string{"TILLR_RUN_BIN": runStub})

		runID := "compacting-run-fail"
		if err := os.MkdirAll(RunDir(f.root, runID), 0755); err != nil {
			t.Fatal(err)
		}
		req := run.Request{
			RunID:   runID,
			ItemID:  id,
			LaneID:  "desk-example",
			Backend: "pi-designer",
			Command: []string{runPi, "--backend", "pi-designer", "--model", "fixture-model"},
		}
		if err := os.MkdirAll(l.laneTarget(req.LaneID), 0755); err != nil {
			t.Fatal(err)
		}
		decision := Decision{
			ItemID:            id,
			LaneID:            req.LaneID,
			DeskDocument:      doc,
			DesignerSessionID: session,
			DesignerReason:    "resumed-compacted",
			RunRequest:        &req,
		}

		_, err := l.ensureDesignerCompaction(context.Background(), decision)
		if err == nil || !strings.Contains(err.Error(), "provider returned 500") {
			t.Fatalf("expected clear failure error, got: %v", err)
		}

		// Re-dispatching after a genuine in-flight failure with no compaction
		// checkpoint in the transcript still refuses another paid compaction.
		_, err = l.ensureDesignerCompaction(context.Background(), decision)
		if err == nil || !strings.Contains(err.Error(), "ambiguous compaction completion") {
			t.Fatalf("expected ambiguous compaction completion guard on retry, got: %v", err)
		}
	})

	t.Run("nothing to compact is a clean no-op with no leftover journal", func(t *testing.T) {
		f, l, _ := commentFixture(t, "")
		number := 1
		server := stubReview(t, &number)
		defer server.Close()
		id := takeFixtureComment(t, f, server.URL)

		dir := t.TempDir()
		runPi := filepath.Join(dir, "run-pi")
		writeForkFile(t, runPi, "#!/bin/sh\n")
		if err := os.Chmod(runPi, 0755); err != nil {
			t.Fatal(err)
		}

		transcript := filepath.Join(dir, "sessions", "--pool-lanes-slot-1-worktree--", "2026-01-01T00-00-00-000Z_"+session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, transcript, "{\"type\":\"session\",\"id\":\""+session+"\"}\n")
		const checkpoint = "previous-run-too-small"
		putDesigner(t, f, lastDesigner{
			Document:   doc,
			SessionID:  session,
			RunID:      checkpoint,
			Backend:    "pi-designer",
			Model:      "fixture-model",
			Transcript: transcript,
		})

		// Stub tillr-run pi-compact returning a skipped no-op receipt (exit 0)
		// without removing TILLR_COMPACTION_JOURNAL itself, verifying drain also
		// cleans up the pre-created journal defensively.
		runStub := filepath.Join(dir, "tillr-run")
		writeForkFile(t, runStub, "#!/bin/sh\necho '{\"skipped\":true,\"reason\":\"Nothing to compact (session too small)\"}'\n")
		if err := os.Chmod(runStub, 0755); err != nil {
			t.Fatal(err)
		}
		l.cfg.GetEnv = mapEnv(map[string]string{"TILLR_RUN_BIN": runStub})

		runID := "compacting-run-too-small"
		if err := os.MkdirAll(RunDir(f.root, runID), 0755); err != nil {
			t.Fatal(err)
		}
		req := run.Request{
			RunID:   runID,
			ItemID:  id,
			LaneID:  "desk-example",
			Backend: "pi-designer",
			Command: []string{runPi, "--backend", "pi-designer", "--model", "fixture-model"},
		}
		if err := os.MkdirAll(l.laneTarget(req.LaneID), 0755); err != nil {
			t.Fatal(err)
		}
		decision := Decision{
			ItemID:            id,
			LaneID:            req.LaneID,
			DeskDocument:      doc,
			DesignerSessionID: session,
			DesignerReason:    "resumed-compacted",
			RunRequest:        &req,
		}

		if err := l.compactDesigner(context.Background(), decision); err != nil {
			t.Fatalf("expected nothing-to-compact to succeed as no-op, got: %v", err)
		}
		journalPath := designerCompactionFile(l, session, checkpoint)
		if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
			t.Fatalf("expected no unreceipted journal on disk after no-op, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(RunDir(f.root, runID), "compaction.json")); !os.IsNotExist(err) {
			t.Fatalf("expected no compaction.json after no-op, stat err=%v", err)
		}

		// Subsequent retry with the same checkpoint also succeeds cleanly.
		if err := l.compactDesigner(context.Background(), decision); err != nil {
			t.Fatalf("expected second compactDesigner call after no-op to succeed, got: %v", err)
		}
	})

	t.Run("missing transcript falls back to fresh desk session without error", func(t *testing.T) {
		f, l, _ := commentFixture(t, "")
		number := 1
		server := stubReview(t, &number)
		defer server.Close()
		id := takeFixtureComment(t, f, server.URL)

		dir := t.TempDir()
		runPi := filepath.Join(dir, "run-pi")
		writeForkFile(t, runPi, "#!/bin/sh\n")
		if err := os.Chmod(runPi, 0755); err != nil {
			t.Fatal(err)
		}

		missingTranscript := filepath.Join(dir, "sessions", "gone", "2026-01-01T00-00-00-000Z_"+session+".jsonl")
		putDesigner(t, f, lastDesigner{
			Document:   doc,
			SessionID:  session,
			RunID:      "previous-run-missing-transcript",
			Backend:    "pi-designer",
			Model:      "fixture-model",
			Transcript: missingTranscript,
		})

		runID := "compacting-run-missing-transcript"
		runDir := RunDir(f.root, runID)
		if err := os.MkdirAll(runDir, 0755); err != nil {
			t.Fatal(err)
		}
		laneDir := l.laneDirPath("desk-example")
		if err := os.MkdirAll(l.laneTarget("desk-example"), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), session+"\n")
		writeForkFile(t, filepath.Join(runDir, SessionIDFile), session+"\n")

		req := run.Request{
			RunID:        runID,
			ItemID:       id,
			LaneID:       "desk-example",
			Backend:      "pi-designer",
			Resume:       true,
			SessionTurn:  true,
			ResumePrompt: "continue",
			Command:      []string{runPi, "--backend", "pi-designer", "--model", "fixture-model"},
		}
		decision := Decision{
			ItemID:            id,
			LaneID:            req.LaneID,
			DeskDocument:      doc,
			DesignerSessionID: session,
			DesignerReason:    "resumed-compacted",
			RunRequest:        &req,
		}

		if err := l.compactDesignerForStage(context.Background(), &decision); err != nil {
			t.Fatalf("expected missing transcript to fall back cleanly, got: %v", err)
		}
		if decision.DesignerSessionID == "" || decision.DesignerSessionID == session {
			t.Fatalf("expected fresh session id, got %q", decision.DesignerSessionID)
		}
		if decision.DesignerReason != "resume-failed" {
			t.Fatalf("expected DesignerReason=resume-failed, got %q", decision.DesignerReason)
		}
		if decision.RunRequest.Resume || decision.RunRequest.SessionTurn || decision.RunRequest.ResumePrompt != "" {
			t.Fatalf("expected fresh non-resumed RunRequest, got %+v", decision.RunRequest)
		}
		if gotLane, err := ReadSessionID(laneDir); err != nil || gotLane != decision.DesignerSessionID {
			t.Fatalf("lane session-id = %q (%v), want %q", gotLane, err, decision.DesignerSessionID)
		}
		if gotRun, err := ReadSessionID(runDir); err != nil || gotRun != decision.DesignerSessionID {
			t.Fatalf("run session-id = %q (%v), want %q", gotRun, err, decision.DesignerSessionID)
		}
	})

	t.Run("pre-compact failure that removes journal falls back to fresh desk session", func(t *testing.T) {
		f, l, _ := commentFixture(t, "")
		number := 1
		server := stubReview(t, &number)
		defer server.Close()
		id := takeFixtureComment(t, f, server.URL)

		dir := t.TempDir()
		runPi := filepath.Join(dir, "run-pi")
		writeForkFile(t, runPi, "#!/bin/sh\n")
		if err := os.Chmod(runPi, 0755); err != nil {
			t.Fatal(err)
		}

		transcript := filepath.Join(dir, "sessions", "--pool-lanes-slot-1-worktree--", "2026-01-01T00-00-00-000Z_"+session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, transcript, "{\"type\":\"session\",\"id\":\""+session+"\"}\n")
		putDesigner(t, f, lastDesigner{
			Document:   doc,
			SessionID:  session,
			RunID:      "previous-run-precompact-abort",
			Backend:    "pi-designer",
			Model:      "fixture-model",
			Transcript: transcript,
		})

		// Simulate pi-compact aborting before request("compact") (e.g. interactive
		// cross-worktree prompt) and removing TILLR_COMPACTION_JOURNAL in its defer.
		runStub := filepath.Join(dir, "tillr-run")
		writeForkFile(t, runStub, `#!/bin/sh
rm -f "$TILLR_COMPACTION_JOURNAL"
echo 'compact: Pi exited before answering get_state' >&2
exit 1
`)
		if err := os.Chmod(runStub, 0755); err != nil {
			t.Fatal(err)
		}
		l.cfg.GetEnv = mapEnv(map[string]string{"TILLR_RUN_BIN": runStub})

		runID := "compacting-run-precompact-abort"
		runDir := RunDir(f.root, runID)
		if err := os.MkdirAll(runDir, 0755); err != nil {
			t.Fatal(err)
		}
		laneDir := l.laneDirPath("desk-example")
		if err := os.MkdirAll(l.laneTarget("desk-example"), 0755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), session+"\n")
		writeForkFile(t, filepath.Join(runDir, SessionIDFile), session+"\n")

		req := run.Request{
			RunID:       runID,
			ItemID:      id,
			LaneID:      "desk-example",
			Backend:     "pi-designer",
			Resume:      true,
			SessionTurn: true,
			Command:     []string{runPi, "--backend", "pi-designer", "--model", "fixture-model"},
		}
		decision := Decision{
			ItemID:            id,
			LaneID:            req.LaneID,
			DeskDocument:      doc,
			DesignerSessionID: session,
			DesignerReason:    "resumed-compacted",
			RunRequest:        &req,
		}

		if err := l.compactDesignerForStage(context.Background(), &decision); err != nil {
			t.Fatalf("expected pre-compact abort to fall back cleanly, got: %v", err)
		}
		if decision.DesignerSessionID == "" || decision.DesignerSessionID == session {
			t.Fatalf("expected fresh session id, got %q", decision.DesignerSessionID)
		}
		if decision.DesignerReason != "resume-failed" {
			t.Fatalf("expected DesignerReason=resume-failed, got %q", decision.DesignerReason)
		}
		if decision.RunRequest.Resume || decision.RunRequest.SessionTurn {
			t.Fatalf("expected fresh non-resumed RunRequest, got %+v", decision.RunRequest)
		}
	})
}
