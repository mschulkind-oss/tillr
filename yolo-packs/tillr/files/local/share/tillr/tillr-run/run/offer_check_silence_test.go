package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestHelperOfferCheckProcess is the quiet offer-check subprocess. It registers the marker the way
// `tillr-run offer-check` does, then stays silent on stdout and stderr until it is ended.
func TestHelperOfferCheckProcess(t *testing.T) {
	dir := os.Getenv("TILLR_OFFER_CHECK_DIR")
	if dir == "" {
		return
	}
	end := run.BeginOfferCheck(dir)
	defer end()
	// Stay silent until the parent ends this process; nothing here ever signals, so the
	// watchdog or the hard wall is what stops it.
	<-make(chan struct{})
}

// TestOfferCheckSubprocessOutlivesSilenceThreshold runs a real quiet subprocess that stays silent
// past the stream inactivity threshold. Without a live offer-check marker the silence watchdog ends
// it as stream-silence; with one the watchdog stays paused through the polling path, and only the
// hard wall ends the run.
func TestOfferCheckSubprocessOutlivesSilenceThreshold(t *testing.T) {
	const silence = time.Second

	runQuiet := func(t *testing.T, offerCheck bool, wall time.Duration) run.Record {
		t.Helper()
		dir := scratch(t)
		s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		// The adapter is the quiet subprocess. An offer check runs the test binary's helper, which
		// keeps the marker in the run's scratch directory, the one the offer-check gate uses.
		script := "#!/bin/sh\nsleep 300\n"
		if offerCheck {
			script = "#!/bin/sh\nTILLR_OFFER_CHECK_DIR=\"$(dirname \"$TILLR_PROGRESS_FILE\")\" exec '" +
				os.Args[0] + "' -test.run='^TestHelperOfferCheckProcess$'\n"
		}
		adapter := filepath.Join(dir, "run-stub")
		if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		req := run.Request{
			RunID:      "run-offer-check-quiet",
			LaneID:     "lane-offer-check",
			Backend:    "stub",
			Command:    []string{adapter},
			WorkingDir: ".",
			TimeoutMS:  int(wall / time.Millisecond),
		}
		opts := run.ExecOptions{
			LaneRoot:       filepath.Join(dir, "lanes"),
			Now:            time.Now().UTC(),
			SilenceTimeout: silence,
			PausePoll:      20 * time.Millisecond,
		}
		env, err := run.Exec(ctx, s, req, opts)
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		var rec run.Record
		if err := json.Unmarshal(env.Payload, &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}

	t.Run("control: quiet subprocess without an offer check is stream-silence", func(t *testing.T) {
		rec := runQuiet(t, false, 0)
		if rec.State != run.StateTimedOut || rec.EndCause != run.EndStreamSilence {
			t.Fatalf("state=%q end_cause=%q, want %q/%q", rec.State, rec.EndCause, run.StateTimedOut, run.EndStreamSilence)
		}
	})

	t.Run("live offer check past the threshold is not stream-silence, hard wall still ends it", func(t *testing.T) {
		// The wall is several silence thresholds long, so the quiet check outlives the threshold
		// repeatedly before the wall ends it.
		rec := runQuiet(t, true, 4*time.Second)
		if rec.EndCause == run.EndStreamSilence {
			t.Fatalf("live offer check was killed as stream-silence")
		}
		if rec.State != run.StateTimedOut || rec.EndCause != run.EndTimeLimit {
			t.Fatalf("state=%q end_cause=%q, want %q/%q", rec.State, rec.EndCause, run.StateTimedOut, run.EndTimeLimit)
		}
	})
}
