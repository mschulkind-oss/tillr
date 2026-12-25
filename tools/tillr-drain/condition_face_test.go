package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func runAnswerConditionFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := answerConditionFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func TestAnswerConditionFaceUsageAndIdleRefusal(t *testing.T) {
	root, storePath := configFixture(t)
	if code, _ := runAnswerConditionFace(t, "--root", root, "--store", storePath); code != record.ExitUsage {
		t.Fatalf("missing flags exit = %d, want %d", code, record.ExitUsage)
	}
	if code, _ := runAnswerConditionFace(t, "--root", root, "--store", storePath, "--condition", "models present", "--by", "owner", "--why", "ok", "--now", "not-rfc3339"); code != record.ExitUsage {
		t.Fatalf("invalid --now exit = %d, want %d", code, record.ExitUsage)
	}
	if code, _ := runAnswerConditionFace(t, "--root", root, "--store", filepath.Join(root, "missing.db"), "--condition", "models present", "--by", "owner", "--why", "ok"); code != record.ExitIncompatible {
		t.Fatalf("missing store exit = %d, want %d", code, record.ExitIncompatible)
	}
	if code, _ := runAnswerConditionFace(t, "--root", root, "--store", storePath, "--condition", "models present", "--by", "owner", "--why", "ok"); code != record.ExitUsage {
		t.Fatalf("idle condition exit = %d, want %d", code, record.ExitUsage)
	}
}

// notifyRuntimeDir isolates notify sockets from the /tmp fallback, which
// Landlock denies for detached proofs rooted under /tmp.
func notifyRuntimeDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if len(filepath.Join(dir, strings.Repeat("0", 21))) > 108 {
		t.Chdir(dir)
		dir = "."
	}
	t.Setenv("TILLR_NOTIFY_DIR", dir)
}

func TestAnswerConditionFaceClearsWaitersAndWakesLoop(t *testing.T) {
	notifyRuntimeDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root, storePath := configFixture(t)
	at := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-1", "item-2"} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`, id, id, at.Unix()); err != nil {
				return err
			}
			if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: id, Condition: "models present", Source: item.ConditionSourceHand, By: "owner", At: at}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	const hangGuard = 5 * time.Minute
	ready := make(chan string, 1)
	go func() {
		_ = notify.Serve(ctx, notify.ServeConfig{StorePath: storePath, IdleExit: hangGuard, Ready: ready})
	}()
	select {
	case <-ready:
	case <-time.After(hangGuard):
		t.Fatal("notify relay did not become ready")
	}
	sub, err := notify.Subscribe(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	var frame notify.Frame
	const maxNotifyAttempts = 10
	for attempt := 1; ; attempt++ {
		code, out := runAnswerConditionFace(t, "--root", root, "--store", storePath, "--condition", "Models Present", "--by", "owner", "--why", "placed weights", "--now", "2026-11-28T02:05:00Z")
		if code != record.ExitOK {
			t.Fatalf("answer-condition exit %d: %s", code, out)
		}
		var env record.Envelope
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("answer-condition output is not JSON: %v: %q", err, out)
		}
		if env.Kind != "condition.answer" {
			t.Fatalf("event kind = %q, want %q", env.Kind, "condition.answer")
		}

		// PublishToSocket uses a best-effort 5 ms deadline (D-SN5/D-SN7), which
		// can drop under heavy parallel load; retry if no wake arrives promptly.
		readCtx, readCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		var nextErr error
		frame, nextErr = sub.Next(readCtx)
		readCancel()
		if nextErr == nil {
			break
		}
		if !errors.Is(nextErr, context.DeadlineExceeded) || attempt >= maxNotifyAttempts {
			t.Fatalf("sub.Next (attempt %d/%d) = %v", attempt, maxNotifyAttempts, nextErr)
		}

		rearm, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		err = rearm.WriteTx(ctx, func(tx *store.Tx) error {
			tx.SuppressNotify()
			_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "item-1", Condition: "models present", Source: item.ConditionSourceHand, By: "owner", At: at})
			return err
		})
		rearm.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if frame.Topic != notify.TopicQueueChanged {
		t.Fatalf("notify topic = %q, want %q", frame.Topic, notify.TopicQueueChanged)
	}

	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		waits, err := item.ReadConditionWaits(rd)
		if err != nil {
			return err
		}
		if len(waits) != 0 {
			t.Fatalf("remaining waits = %v, want empty", waits)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func runProbeConditionsFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := probeConditionsFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func TestProbeConditionsFaceAndWhyDisplay(t *testing.T) {
	ctx := context.Background()
	root, storePath := configFixture(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	flagFile := filepath.Join(root, "models-ready")
	scriptPath := filepath.Join(root, "check-models.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\ntest -f \""+flagFile+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tomlCfg := "[conditions.\"models present\"]\nprobe = [\"" + scriptPath + "\"]\ninterval = \"15s\"\ntimeout = \"5s\"\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-p1', 'item-p1', 'in-queue', ?)`, at.Unix()); err != nil {
			return err
		}
		_, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "item-p1", Condition: "models present", Source: item.ConditionSourceRequest, By: "owner", At: at})
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Unconfigured condition fails with usage exit.
	if code, _ := runProbeConditionsFace(t, "--root", root, "--store", storePath, "--condition", "unknown"); code != record.ExitUsage {
		t.Fatalf("unknown condition exit = %d, want %d", code, record.ExitUsage)
	}

	// Probe returns exit 1 -> absent; why shows condition-wait-probed and probe status.
	code, out := runProbeConditionsFace(t, "--root", root, "--store", storePath, "--now", "2026-12-08T12:01:00Z")
	if code != record.ExitOK || !strings.Contains(out, `"status":"absent"`) {
		t.Fatalf("probe-conditions(absent): code=%d out=%s", code, out)
	}

	rd, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	var ans drain.WhyAnswer
	err = rd.ReadTx(ctx, func(r *store.Reader) error {
		var wErr error
		ans, wErr = drain.Why(r, drain.Pass{Root: root, StorePath: storePath, Now: "2026-12-08T12:01:05Z"}, nil, nil)
		return wErr
	})
	rd.Close()
	if err != nil {
		t.Fatalf("drain.Why: %v", err)
	}
	if len(ans.Conditions) != 1 || !ans.Conditions[0].ProbeConfigured || ans.Conditions[0].LastProbeStatus != "absent" || ans.Conditions[0].Mover != "drain" || ans.Conditions[0].HoldReason != "condition-wait-probed: models present" {
		t.Fatalf("unexpected WhyAnswer.Conditions: %+v", ans.Conditions)
	}

	// Create flag file -> probe returns exit 0 and releases item-p1.
	if err := os.WriteFile(flagFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = runProbeConditionsFace(t, "--root", root, "--store", storePath, "--condition", "models present", "--now", "2026-12-08T12:02:00Z")
	if code != record.ExitOK || !strings.Contains(out, `"status":"ok"`) {
		t.Fatalf("probe-conditions(ok): code=%d out=%s", code, out)
	}
}
