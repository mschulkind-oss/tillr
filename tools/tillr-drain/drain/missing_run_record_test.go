package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A run face that leaves no run.record.json ends that run as interrupted, naming the path;
// it is not an error the loop stops on.
func TestMissingRunRecordIsAnInterruptedRunNotAnError(t *testing.T) {
	dir := t.TempDir()
	// The face removes the record file the loop opened for it, as a cleanup does.
	bin := filepath.Join(dir, "face")
	script := "#!/bin/sh\nrm -f \"" + filepath.Join(dir, "lanes", ".runs", "run-x") + "/" + RunRecordFile + "\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{RunBin: bin, Store: filepath.Join(dir, "store.db"), LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now}
	rec, log, err := steps.Run(context.Background(), run.Request{RunID: "run-x", ItemID: "item-a", LaneID: "lane-1", Backend: "claude-build"})
	if err != nil {
		t.Fatalf("a missing run record must not be an error: %v", err)
	}
	want := filepath.Join(dir, "lanes", ".runs", "run-x", RunRecordFile)
	if ClassifyAttempt(rec, log) != AttemptInterrupted || rec.RunID != "run-x" || !strings.Contains(rec.StderrTail, want) || !strings.Contains(log, want) {
		t.Fatalf("not an interrupted run naming %s: %+v log=%q", want, rec, log)
	}
}

// missingRecordSteps closes the item between the run's allocation and its record, then
// answers as ProcessSteps does when the record file is not there.
type missingRecordSteps struct {
	recordingSteps
	t *testing.T
	f refusalLoopFixture
	l *Loop
}

func (s *missingRecordSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, req.ItemID, "refile with corrected words", "operator", s.l.cfg.Now())
		return err
	})
	rec, log := missingRunRecord(req, filepath.Join(os.TempDir(), "run.record.json"), 0)
	return rec, log, nil
}

func TestClosingAnItemBeforeItsRunRecordLeavesTheLoopRunningAndTheItemClosed(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	steps := &missingRecordSteps{t: t, f: f}
	l := f.loop(t, steps, &itemContentStager{})
	steps.l = l
	base := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	result := &LoopResult{}
	d := f.decisions()[0]
	l.active[d.RunRequest.RunID] = true
	l.launchRun(context.Background(), d, l.cfg.Now(), nil, result)
	c := receiveHandoffCompletion(t, l)
	stop, err := l.takeCompletion(c, result)
	if err != nil || result.StopItemID != "" {
		t.Fatalf("a missing run record stopped the loop: stop=%q err=%v result=%+v", stop, err, result)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil || state != "closed" {
			t.Fatalf("the item did not stay closed: %q %v", state, err)
		}
		return nil
	})
}

func TestZeroByteRunRecordIsRemovedOnFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "face")
	script := "#!/bin/sh\necho 'boom' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{RunBin: bin, Store: filepath.Join(dir, "store.db"), LaneRoot: filepath.Join(dir, "lanes"), Now: time.Now}
	rec, log, err := steps.Run(context.Background(), run.Request{RunID: "run-zero", ItemID: "item-a", LaneID: "lane-1", Backend: "claude-build"})
	if err == nil && ClassifyAttempt(rec, log) != AttemptInterrupted {
		t.Fatalf("expected runStartError or AttemptInterrupted when face exits with empty stdout; got rec=%+v log=%q", rec, log)
	}
	recordPath := filepath.Join(dir, "lanes", ".runs", "run-zero", RunRecordFile)
	if _, statErr := os.Stat(recordPath); !os.IsNotExist(statErr) {
		t.Fatalf("zero-byte %s still exists after failure (stat err=%v)", recordPath, statErr)
	}
}
