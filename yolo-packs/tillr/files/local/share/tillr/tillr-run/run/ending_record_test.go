package run

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveStatedEndingRecognizesQuotaReport(t *testing.T) {
	t.Parallel()
	exit := 1
	report := "# run report\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 1798178400\n---\nYou've hit your 5-hour limit · resets 11am (America/New_York)\n"
	got := ResolveStatedEnding(StatedEndingInput{
		Backend: "claude-build", State: StateExited, ExitCode: &exit, ReportBody: report,
	})
	if got == nil || got.Cause != "backend-closed" || got.Source != "quota:report" || got.ReopenAt == "" {
		t.Fatalf("ResolveStatedEnding = %+v, want structured quota ending", got)
	}
}

func TestResolveStatedEnding(t *testing.T) {
	exit0 := 0
	exit1 := 1
	exit2 := 2

	t.Run("exceptions produce no ending", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			state    string
			endCause string
		}{
			{"signal", StateExited, EndSignal},
			{"interrupted", StateInterrupted, EndInterrupted},
			{"lease-reclaimed", StateExited, EndLeaseReclaimed},
			{"restart", StateExited, EndRestart},
			{"time-limit", StateTimedOut, EndTimeLimit},
			{"stream-silence", StateTimedOut, EndStreamSilence},
			{"settled-idle", StateExited, EndSettledIdle},
			{"repeating-call", StateExited, EndRepeatingCall},
			{"paused", StatePaused, ""},
		} {
			if got := ResolveStatedEnding(StatedEndingInput{
				State:    tc.state,
				EndCause: tc.endCause,
				ExitCode: &exit1,
			}); got != nil {
				t.Errorf("%s: got %+v, want nil", tc.name, got)
			}
		}
	})

	t.Run("call-suspends landing offer", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(`{"tool":"land","call_id":"c1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallSuspends,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
		})
		if got == nil || got.Cause != "submitted" || got.Source != "tool:land" {
			t.Fatalf("got %+v, want submitted from tool:land", got)
		}
	})

	t.Run("call-suspends obstacle with next actor and evidence", func(t *testing.T) {
		dir := t.TempDir()
		offer := `{"tool":"obstacle","call_id":"c2","obstacle":{"kind":"owner","fields":{"QUESTION":"docs/d.md#OQ-1"}}}`
		if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(offer), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallSuspends,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
		})
		if got == nil || got.Cause != "objection" || got.NextActor != "owner" || got.Evidence != "docs/d.md#OQ-1" {
			t.Fatalf("got %+v, want objection(owner, docs/d.md#OQ-1)", got)
		}
	})

	t.Run("incomplete obstacle maps to missing-output", func(t *testing.T) {
		dir := t.TempDir()
		offer := `{"tool":"obstacle","call_id":"c3","obstacle":{"kind":"owner","fields":{}}}`
		if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(offer), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallSuspends,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
		})
		if got == nil || got.Cause != "missing-output" {
			t.Fatalf("got %+v, want missing-output", got)
		}
	})

	t.Run("footer capability", func(t *testing.T) {
		got := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingFooter,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: "Summary\nRESULT: done\n",
		})
		if got == nil || got.Cause != "submitted" || got.Source != "footer" {
			t.Fatalf("done footer: got %+v", got)
		}

		obs := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingFooter,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: contradicts D-1\nRESULT: blocked\n",
		})
		if obs == nil || obs.Cause != "objection" || obs.NextActor != "design" || obs.Evidence == "" {
			t.Fatalf("obstacle footer: got %+v", obs)
		}

		silent := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingFooter,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: "no footer at all\n",
		})
		if silent == nil || silent.Cause != "missing-output" {
			t.Fatalf("silent footer: got %+v", silent)
		}
	})

	t.Run("call-blocks and call-suspends footer without landing offer", func(t *testing.T) {
		for _, capability := range []string{EndingCallSuspends, EndingCallBlocks} {
			done := ResolveStatedEnding(StatedEndingInput{
				Capability: capability,
				DurableDir: t.TempDir(),
				State:      StateExited,
				EndCause:   EndNormalExit,
				ExitCode:   &exit0,
				ReportBody: "Amendment statement written.\nRESULT: done\n",
			})
			if done == nil || done.Cause != "submitted" || done.Source != "footer" {
				t.Fatalf("%s done footer: got %+v, want submitted from footer", capability, done)
			}

			silent := ResolveStatedEnding(StatedEndingInput{
				Capability: capability,
				DurableDir: t.TempDir(),
				State:      StateExited,
				EndCause:   EndNormalExit,
				ExitCode:   &exit0,
				ReportBody: "no footer at all\n",
			})
			if silent == nil || silent.Cause != "missing-output" || silent.Source != "silent-exit" {
				t.Fatalf("%s silent footer: got %+v, want missing-output from silent-exit", capability, silent)
			}
		}

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(`{"tool":"obstacle","call_id":"c4","obstacle":{"kind":"owner","fields":{"QUESTION":"docs/d.md#OQ-2"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		offer := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallBlocks,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: "RESULT: done\n",
		})
		if offer == nil || offer.Cause != "objection" || offer.NextActor != "owner" {
			t.Fatalf("landing offer precedence: got %+v, want objection(owner)", offer)
		}
	})

	t.Run("non-passing verdict overrides landing offer", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "landing-offer.json"), []byte(`{"tool":"land","call_id":"judge-fail"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallSuspends,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
			ReportBody: "Verdict: FAIL\nRESULT: done\n",
		})
		if got == nil || got.Cause != "fail" {
			t.Fatalf("got %+v, want judge failure before landing submission", got)
		}
	})

	t.Run("backend-closed and refused-by-check and silent exit", func(t *testing.T) {
		bc := ResolveStatedEnding(StatedEndingInput{
			State:         StateExited,
			EndCause:      EndProviderError,
			ProviderError: "rate limit",
			ExitCode:      &exit1,
		})
		if bc == nil || bc.Cause != "backend-closed" {
			t.Fatalf("backend-closed: got %+v", bc)
		}

		ref := ResolveStatedEnding(StatedEndingInput{
			State:    StateExited,
			EndCause: EndNormalExit,
			ExitCode: &exit2,
		})
		if ref == nil || ref.Cause != "refused-by-check" {
			t.Fatalf("refused-by-check: got %+v", ref)
		}

		sil := ResolveStatedEnding(StatedEndingInput{
			State:    StateExited,
			EndCause: EndNormalExit,
			ExitCode: &exit0,
		})
		if sil == nil || sil.Cause != "missing-output" {
			t.Fatalf("silent-exit: got %+v", sil)
		}
	})

	t.Run("command backend", func(t *testing.T) {
		p := ResolveStatedEnding(StatedEndingInput{Backend: "command", State: StateExited, ExitCode: &exit0})
		f := ResolveStatedEnding(StatedEndingInput{Backend: "command", State: StateExited, ExitCode: &exit1})
		if p == nil || p.Cause != "pass" || f == nil || f.Cause != "fail" {
			t.Fatalf("command: pass=%+v fail=%+v", p, f)
		}
	})

	t.Run("changes requested verdict contradicts RESULT done", func(t *testing.T) {
		for _, body := range []string{
			"**Verdict: CHANGES REQUESTED — 1 blocker**\n\n- Missing test.\n\nRESULT: done\n",
			"## Verdict: CHANGES REQUESTED\n\nBlocker 1\nRESULT: done\n",
			"- **Verdict:** changes requested (fix X)\nRESULT: done\n",
			"**Verdict: CHANGES_REQUESTED**\n\nRESULT: done\n",
			"**Verdict: FAIL**\n\nMissing test.\nRESULT: done\n",
			"Verdict: failed\nRESULT: done\n",
			"Verdict: cannot-judge\nRESULT: no_change\n",
		} {
			got := ResolveStatedEnding(StatedEndingInput{
				Capability: EndingFooter,
				State:      StateExited,
				EndCause:   EndNormalExit,
				ExitCode:   &exit0,
				ReportBody: body,
			})
			if got == nil || got.Cause != "fail" || got.Source != "footer" {
				t.Fatalf("got %+v for %q, want fail from footer", got, body)
			}
		}

		for _, body := range []string{
			"**Verdict: APPROVE**\n\nLooks good.\n\nRESULT: done\n",
			"**Verdict: PASS**\n\nLooks good.\n\nRESULT: done\n",
			"VERDICT: pass. Conflict resolved; git diff --check passed.\nRESULT: done\n",
			"Implemented detection for `CHANGES REQUESTED` verdict contradicting `RESULT: done`.\nRESULT: done\n",
		} {
			got := ResolveStatedEnding(StatedEndingInput{
				Capability: EndingFooter,
				State:      StateExited,
				EndCause:   EndNormalExit,
				ExitCode:   &exit0,
				ReportBody: body,
			})
			if got == nil || got.Cause != "submitted" || got.Source != "footer" {
				t.Fatalf("got %+v for %q, want submitted from footer", got, body)
			}
		}
	})
}

// TestStatedEndingAnsweredOfferIsNotSubmitted tells an exit after a refused land apart from
// a successful retry: a refusal written to landing-answer.json for the same call_id leaves
// the offer on disk, and an exit that never corrects it must not read as submitted.
func TestStatedEndingAnsweredOfferIsNotSubmitted(t *testing.T) {
	exit0 := 0
	resolve := func(dir string) *StatedEnding {
		return ResolveStatedEnding(StatedEndingInput{
			Capability: EndingCallBlocks,
			DurableDir: dir,
			State:      StateExited,
			EndCause:   EndNormalExit,
			ExitCode:   &exit0,
		})
	}
	write := func(t *testing.T, dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("exit after refusal is not submitted", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "landing-offer.json", `{"tool":"land","call_id":"c1","commit":"abc"}`)
		write(t, dir, "landing-answer.json", `{"call_id":"c1","text":"refused: base is not an ancestor"}`)
		got := resolve(dir)
		if got != nil && got.Cause == "submitted" {
			t.Fatalf("got %+v, want no submitted ending after a refused land", got)
		}
	})

	t.Run("successful retry after refusal is submitted", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "landing-answer.json", `{"call_id":"c1","text":"refused: base is not an ancestor"}`)
		write(t, dir, "landing-offer.json", `{"tool":"land","call_id":"c2","commit":"abc"}`)
		got := resolve(dir)
		if got == nil || got.Cause != "submitted" || got.Source != "tool:land" {
			t.Fatalf("got %+v, want submitted from tool:land", got)
		}
	})

	t.Run("commit-only offer is a land", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "landing-offer.json", `{"call_id":"c3","commit":"abc","base":"def"}`)
		got := resolve(dir)
		if got == nil || got.Cause != "submitted" || got.Source != "tool:land" {
			t.Fatalf("got %+v, want submitted from tool:land", got)
		}
	})

	t.Run("commit-less offer without a tool is no ending", func(t *testing.T) {
		got := statedEndingFromOffer(writeOffer(t, `{"call_id":"c4"}`))
		if got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
	})

	t.Run("no_change reads nested finding", func(t *testing.T) {
		got := statedEndingFromOffer(writeOffer(t, `{"tool":"no_change","call_id":"c5","finding":{"cause":"already on trunk"}}`))
		if got == nil || got.Cause != "submitted" || got.Evidence != "already on trunk" {
			t.Fatalf("got %+v, want submitted with nested evidence", got)
		}
	})
}

func writeOffer(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "landing-offer.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
