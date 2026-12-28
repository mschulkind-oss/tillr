package drain

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/tlog"
)

func namedAdmissionLogCounter(t *testing.T) (*[]map[string]any, func()) {
	t.Helper()
	records := []map[string]any{}
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: t.TempDir(), Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return &records, flush
}

func countNamedDispatch(records *[]map[string]any) int {
	count := 0
	for _, record := range *records {
		if record["msg"] == "heavy.dispatch" {
			count++
		}
	}
	return count
}

func namedAdmissionLoop(t *testing.T) (*Loop, string) {
	t.Helper()
	root, tip := heavyRepo(t)
	l := &Loop{cfg: LoopConfig{Root: root, Now: time.Now, Report: io.Discard}}
	return l, tip
}

func TestNamedSelectorRepeatedEmptyNoCloseAdmitsNothing(t *testing.T) {
	records, flush := namedAdmissionLogCounter(t)
	l, tip := namedAdmissionLoop(t)
	plan := heavyrun.RedReproof{NamedRecovery: true, CloseNamedParents: false}
	for i := 0; i < 5; i++ {
		l.startNamedSelectorRecovery(context.Background(), tip, plan, "NamedRecoveryRequired")
	}
	flush()
	l.heavyState.Mu.Lock()
	running := l.heavyState.Running
	l.heavyState.Mu.Unlock()
	if running {
		t.Fatal("empty !CloseNamedParents plan started heavy work")
	}
	if got := countNamedDispatch(records); got != 0 {
		t.Fatalf("heavy.dispatch count=%d, want 0", got)
	}
}

func TestNamedSelectorEmptyCloseAdmittedOnceWhileInFlight(t *testing.T) {
	records, flush := namedAdmissionLogCounter(t)
	l, tip := namedAdmissionLoop(t)
	plan := heavyrun.RedReproof{NamedRecovery: true, CloseNamedParents: true}
	l.startNamedSelectorRecovery(context.Background(), tip, plan, "NamedRecoveryRequired")
	l.startNamedSelectorRecovery(context.Background(), tip, plan, "NamedRecoveryRequired")
	flush()
	if got := countNamedDispatch(records); got != 1 {
		t.Fatalf("heavy.dispatch count=%d, want 1", got)
	}
	l.heavyState.WG.Wait()
}

func TestNamedSelectorBusyRunDoesNotDuplicateDispatch(t *testing.T) {
	records, flush := namedAdmissionLogCounter(t)
	l, tip := namedAdmissionLoop(t)
	l.heavyState.Mu.Lock()
	l.heavyState.Running = true
	l.heavyState.Mu.Unlock()
	plan := heavyrun.RedReproof{NamedRecovery: true, CloseNamedParents: true, Selectors: []string{"go-test:pkg.TestOne"}}
	l.startNamedSelectorRecovery(context.Background(), tip, plan, "NamedRecoveryRequired")
	flush()
	if got := countNamedDispatch(records); got != 0 {
		t.Fatalf("busy plan emitted heavy.dispatch count=%d, want 0", got)
	}
	l.heavyState.Mu.Lock()
	l.heavyState.Running = false
	l.heavyState.Mu.Unlock()
}

func TestNamedSelectorChangedActionableInputAdmitsAfterIdle(t *testing.T) {
	records, flush := namedAdmissionLogCounter(t)
	l, tip := namedAdmissionLoop(t)
	plan := heavyrun.RedReproof{NamedRecovery: true, CloseNamedParents: true}
	l.startNamedSelectorRecovery(context.Background(), tip, plan, "NamedRecoveryRequired")
	l.heavyState.WG.Wait()

	changedTip := heavyCommit(t, l.cfg.Root, "changed-input")
	l.startNamedSelectorRecovery(context.Background(), changedTip, plan, "NamedRecoveryRequired")
	l.heavyState.WG.Wait()
	flush()
	if got := countNamedDispatch(records); got != 2 {
		t.Fatalf("changed actionable input heavy.dispatch count=%d, want 2", got)
	}
}
