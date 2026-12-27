package drain

import (
	"context"
	"os"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/store"
)

// barrierFree reports whether restartMechanical is free: no reader or admitted start holds it.
// TryLock succeeds only when a replacement could take the barrier at this instant.
func barrierFree(l *Loop) bool {
	if !l.restartMechanical.TryLock() {
		return false
	}
	l.restartMechanical.Unlock()
	return true
}

// heavyAdmissionFixture is a detached-proof loop with restart configured and an
// initialised store, so admission checks run their real store reads.
func heavyAdmissionFixture(t *testing.T) (*Loop, string) {
	t.Helper()
	root, _ := heavyRepo(t)
	work := scratchUnderDurable(t)
	s, err := store.InitFixture(context.Background(), work+"/store.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	gate := executable(t, "exit 0")
	binPath := work + "/tillr-drain.bin"
	if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	restartCfg := fixtureRestartConfig(t, binPath, nil, nil)
	restartCfg.Argv = []string{"tillr-drain"}
	return newDetachedProofLoopFixture(t, root, work, s.Path(), gate, restartCfg), root
}

// TestPendingRestartWinsBeforeDetachedHeavyProofStart: a restart the replacer has armed
// before detached cmd.Start admission refuses the start, and no supervisor face is written.
func TestPendingRestartWinsBeforeDetachedHeavyProofStart(t *testing.T) {
	t.Parallel()
	l, _ := heavyAdmissionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	l.markRestartPending()
	defer l.clearRestartPending()
	steps := &ProcessSteps{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store}
	_, _, err := l.startOrAttachDetachedHeavyProof(ctx, steps, "tip", nil)
	if err != errRestartPending {
		t.Fatalf("startOrAttachDetachedHeavyProof with an armed restart = %v, want errRestartPending", err)
	}
	dir, err := heavyrun.HeavyDirectory(ctx, l.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := heavyrun.ReadHeavyProofFace(dir); ok {
		t.Fatalf("a supervisor published face %+v after a refused start", f)
	}
}

// TestAdmittedHeavyProofStartCompletesBeforeReplacement: while an admitted detached start
// holds the barrier, replacement cannot take it; once released, replacement can proceed.
func TestAdmittedHeavyProofStartCompletesBeforeReplacement(t *testing.T) {
	t.Parallel()
	l, _ := heavyAdmissionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	unlock, err := l.admitHeavyProofStart(ctx)
	if err != nil {
		t.Fatalf("admitHeavyProofStart with no pending restart = %v, want admitted", err)
	}
	if barrierFree(l) {
		t.Fatal("replacement could take the barrier while an admitted heavy start was in progress")
	}
	unlock()
	if !barrierFree(l) {
		t.Fatal("barrier still held after the admitted heavy start released it")
	}
}

// TestPendingRestartWinsHeavyProofAdmissionRace: an armed restart or an already replaced
// loop refuses in-process proof admission at the final boundary, and clearing it admits.
func TestPendingRestartWinsHeavyProofAdmissionRace(t *testing.T) {
	t.Parallel()
	l, _ := heavyAdmissionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	if !l.admitHeavyProofNow(ctx) {
		t.Fatal("admitHeavyProofNow refused with no pending restart")
	}
	l.markRestartPending()
	if l.admitHeavyProofNow(ctx) {
		t.Fatal("admitHeavyProofNow admitted a proof while a restart was armed")
	}
	l.clearRestartPending()
	if !l.admitHeavyProofNow(ctx) {
		t.Fatal("admitHeavyProofNow refused after the armed restart was cleared")
	}
	l.restartReplaced.Store(true)
	if l.admitHeavyProofNow(ctx) {
		t.Fatal("admitHeavyProofNow admitted a proof in an already replaced loop")
	}
}

// TestPendingRestartAdmittedDuringHeavyProofPreparation: heavy-proof preparation holds no
// barrier, so a restart can take it while preparation's store check has finished.
func TestPendingRestartAdmittedDuringHeavyProofPreparation(t *testing.T) {
	t.Parallel()
	l, _ := heavyAdmissionFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	if !l.heavyProofMayStart(ctx) {
		t.Fatal("heavyProofMayStart refused with no pending restart and no exclusive work")
	}
	if !barrierFree(l) {
		t.Fatal("heavy-proof preparation left restartMechanical held before setup")
	}
}
