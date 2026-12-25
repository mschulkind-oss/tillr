package conditionhold_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestKeysAndDetailNameEachConditionOnce(t *testing.T) {
	waits := []item.ConditionWait{{ItemID: "a", ConditionKey: "gpu driver loaded"}, {ItemID: "a", ConditionKey: "models present"}}
	if got := conditionhold.Keys(waits); !reflect.DeepEqual(got, []string{"gpu driver loaded", "models present"}) {
		t.Fatalf("keys = %v", got)
	}
	if got := conditionhold.Detail(waits); got != "gpu driver loaded, models present" {
		t.Fatalf("detail = %q", got)
	}
	if conditionhold.Held(map[string][]item.ConditionWait{"a": waits}, "b") || !conditionhold.Held(map[string][]item.ConditionWait{"a": waits}, "a") {
		t.Fatal("Held must be true only for an item with a wait")
	}
}

func TestLoadOnAStoreWithoutWaitsIsEmpty(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "board.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := conditionhold.Load(r)
		if err != nil || len(got) != 0 {
			t.Fatalf("Load = %v, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnswerRefusesAnIdleKeyAndWritesNothing(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "board.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = conditionhold.Answer(context.Background(), s, item.AnswerConditionRequest{Condition: "models present", By: "owner", Why: "x"})
	if err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("answer of an idle key = %v", err)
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

func TestAnswerClearsAllWaitersAndNotifiesQueueChanged(t *testing.T) {
	notifyRuntimeDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	storePath := filepath.Join(t.TempDir(), "board.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	at := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-a", "item-b"} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`, id, id, at.Unix()); err != nil {
				return err
			}
			if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: id, Condition: "models present", Source: item.ConditionSourceHand, By: "owner", At: at}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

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

	env, err := conditionhold.Answer(ctx, s, item.AnswerConditionRequest{Condition: "Models Present", By: "owner", Why: "placed weights", At: at.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Answer = %v", err)
	}
	if env.Kind != "condition.answer" {
		t.Fatalf("event kind = %q, want %q", env.Kind, "condition.answer")
	}

	readCtx, readCancel := context.WithTimeout(ctx, hangGuard)
	defer readCancel()
	frame, err := sub.Next(readCtx)
	if err != nil {
		t.Fatalf("sub.Next = %v", err)
	}
	if frame.Topic != notify.TopicQueueChanged {
		t.Fatalf("notify topic = %q, want %q", frame.Topic, notify.TopicQueueChanged)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := conditionhold.Load(r)
		if err != nil {
			return err
		}
		if len(got) != 0 {
			t.Fatalf("remaining condition waits = %v, want empty", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMetaReadsOutsideConditionsTable(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "board.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Before outside_conditions exists, LoadMeta returns an empty map without error.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := conditionhold.LoadMeta(r)
		if err != nil || len(got) != 0 {
			t.Fatalf("LoadMeta on empty store = %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('a', 'a', 'in-queue', ?)`, at.Unix()); err != nil {
			return err
		}
		if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: "a", Condition: "models present", Source: item.ConditionSourceHand, By: "owner", At: at}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE outside_conditions SET label = ?, probe_declared = 1, last_probe_status = ?, last_probe_at = ?, last_probe_detail = ? WHERE condition_key = ?`,
			"Models Present", "absent", "2026-12-08T12:01:00Z", "exit 1", "models present")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := conditionhold.LoadMeta(r)
		if err != nil {
			t.Fatal(err)
		}
		m, ok := got["models present"]
		if !ok {
			t.Fatalf("missing models present in LoadMeta: %+v", got)
		}
		if m.Label != "Models Present" || !m.ProbeDeclared || m.LastProbeStatus != "absent" || m.LastProbeAt != "2026-12-08T12:01:00Z" || m.LastProbeDetail != "exit 1" {
			t.Fatalf("LoadMeta = %+v", m)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHoldReasonPrecedence(t *testing.T) {
	probedCfg := map[string]settings.Condition{
		"probed": {Label: "Probed", Probe: []string{"/bin/true"}},
		"failed": {Label: "Failed", Probe: []string{"/bin/false"}},
	}
	meta := map[string]conditionhold.ConditionMeta{
		"probed":   {ConditionKey: "probed", LastProbeStatus: "absent"},
		"failed":   {ConditionKey: "failed", LastProbeStatus: "error"},
		"unprobed": {ConditionKey: "unprobed", LastProbeStatus: "error"},
	}

	cases := []struct {
		name  string
		waits []item.ConditionWait
		want  string
	}{
		{"empty", nil, ""},
		{"unprobed", []item.ConditionWait{{ConditionKey: "unprobed"}}, "condition-wait"},
		{"probed", []item.ConditionWait{{ConditionKey: "probed"}}, "condition-wait-probed"},
		{"failed", []item.ConditionWait{{ConditionKey: "failed"}}, "condition-probe-failed"},
		{"unprobed beats probed", []item.ConditionWait{{ConditionKey: "probed"}, {ConditionKey: "unprobed"}}, "condition-wait"},
		{"failed beats unprobed and probed", []item.ConditionWait{{ConditionKey: "probed"}, {ConditionKey: "unprobed"}, {ConditionKey: "failed"}}, "condition-probe-failed"},
	}
	for _, tc := range cases {
		if got := conditionhold.HoldReason(tc.waits, probedCfg, meta); got != tc.want {
			t.Errorf("%s: HoldReason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBuildGroupsWithMeta(t *testing.T) {
	rows := []conditionhold.RowInput{
		{
			ItemID: "item-1",
			Place:  1,
			Waits: []item.ConditionWait{
				{ItemID: "item-1", ConditionKey: "unprobed", Source: "hand", Reason: "manual"},
				{ItemID: "item-1", ConditionKey: "probed", Source: "request", Reason: "waiting"},
				{ItemID: "item-1", ConditionKey: "failed", Source: "hand", Reason: "broken"},
			},
		},
	}
	configs := map[string]settings.Condition{
		"probed": {Label: "Probed Config Label", Probe: []string{"/bin/true"}},
		"failed": {Label: "Failed Config Label", Probe: []string{"/bin/false"}},
	}
	meta := map[string]conditionhold.ConditionMeta{
		"probed": {ConditionKey: "probed", LastProbeStatus: "absent", LastProbeAt: "2026-12-08T12:00:00Z"},
		"failed": {ConditionKey: "failed", Label: "Failed Meta Label", LastProbeStatus: "error", LastProbeAt: "2026-12-08T12:01:00Z"},
	}

	groups := conditionhold.BuildGroupsWithMeta(rows, "/tmp/board.db", configs, meta)
	if len(groups) != 3 {
		t.Fatalf("groups len = %d, want 3: %+v", len(groups), groups)
	}
	byKey := map[string]conditionhold.ConditionHoldGroup{}
	for _, g := range groups {
		byKey[g.ConditionKey] = g
	}

	if g := byKey["unprobed"]; g.HoldReason != "condition-wait: unprobed" || g.Class != "needs you" || g.Mover != "owner" || g.ProbeConfigured || g.Label != "unprobed" {
		t.Fatalf("unprobed group = %+v", g)
	}
	if g := byKey["probed"]; g.HoldReason != "condition-wait-probed: probed" || g.Class != "waits on the loop" || g.Mover != "drain" || !g.ProbeConfigured || g.LastProbeStatus != "absent" || g.LastProbeAt != "2026-12-08T12:00:00Z" || g.Label != "Probed Config Label" {
		t.Fatalf("probed group = %+v", g)
	}
	if g := byKey["failed"]; g.HoldReason != "condition-probe-failed: failed" || g.Class != "needs a cause" || g.Mover != "triage" || !g.ProbeConfigured || g.LastProbeStatus != "error" || g.LastProbeAt != "2026-12-08T12:01:00Z" || g.Label != "Failed Meta Label" {
		t.Fatalf("failed group = %+v", g)
	}
}
