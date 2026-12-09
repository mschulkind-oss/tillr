package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type hookLandSteps struct {
	stubSteps
	tip string
}

func (s *hookLandSteps) Land(_ context.Context, _ Candidate) (LandOutcome, error) {
	return LandOutcome{Result: LandLanded, TrunkAfter: s.tip}, nil
}

func insertHookTestItem(t *testing.T, storePath, itemID, title, state string) {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC().UnixMilli()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO items (item_id, title, state, rank, updated_at) VALUES (?, ?, ?, 'a', ?)`,
			itemID, title, StateInQueue, now,
		); err != nil {
			return err
		}
		if state != StateInQueue {
			_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID)
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleHookOnLandEnvAndOrder(t *testing.T) {
	t.Parallel()
	l, _, commit := actionFixture(t)
	tip := commit("README.md")
	itemID := "item-request-3b4cb53a17"
	itemTitle := "TILLR-36: core state-change watcher"
	insertHookTestItem(t, l.cfg.Store, itemID, itemTitle, StateInQueue)

	outFile := filepath.Join(t.TempDir(), "hook-env.txt")
	orderFile := filepath.Join(t.TempDir(), "hook-order.txt")
	l.cfg.Steps = &hookLandSteps{tip: tip}
	l.cfg.PostLanding.Hooks = settings.Hooks{
		OnLand: []string{
			`printf 'EVENT=%s\nID=%s\nTITLE=%s\nSTATE=%s\nSHA=%s\nSTORE=%s\nROOT=%s\n' "$TILLR_HOOK_EVENT" "$TILLR_ITEM_ID" "$TILLR_ITEM_TITLE" "$TILLR_ITEM_STATE" "$TILLR_COMMIT_SHA" "$TILLR_STORE_PATH" "$TILLR_ROOT" > '` + outFile + `' && echo first >> '` + orderFile + `'`,
			`echo second >> '` + orderFile + `'`,
		},
		TimeoutSeconds: 10,
	}

	out, err := l.landWithActions(context.Background(), Candidate{ItemID: itemID, RunID: "run-1"})
	if err != nil {
		t.Fatalf("landWithActions error = %v, want nil", err)
	}
	if out.Result != LandLanded {
		t.Fatalf("landWithActions result = %q, want %q", out.Result, LandLanded)
	}

	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read hook output: %v", err)
	}
	got := string(raw)
	for _, want := range []string{
		"EVENT=land\n",
		"ID=" + itemID + "\n",
		"TITLE=" + itemTitle + "\n",
		"STATE=landed\n",
		"SHA=" + tip + "\n",
		"STORE=" + l.cfg.Store + "\n",
		"ROOT=" + l.cfg.Root + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("hook env output %q missing %q", got, want)
		}
	}

	orderRaw, err := os.ReadFile(orderFile)
	if err != nil {
		t.Fatalf("read order output: %v", err)
	}
	if string(orderRaw) != "first\nsecond\n" {
		t.Fatalf("hook execution order = %q, want %q", string(orderRaw), "first\nsecond\n")
	}
}

func TestLifecycleHookFailureAndTimeoutDoNotFailLanding(t *testing.T) {
	t.Parallel()

	t.Run("failing hook logs warning and does not fail landing", func(t *testing.T) {
		t.Parallel()
		l, _, commit := actionFixture(t)
		tip := commit("file.txt")
		itemID := "item-hook-fail"
		insertHookTestItem(t, l.cfg.Store, itemID, "Failing hook test", StateInQueue)

		marker := filepath.Join(t.TempDir(), "second.txt")
		report := &strings.Builder{}
		l.cfg.Report = report
		l.cfg.Steps = &hookLandSteps{tip: tip}
		l.cfg.PostLanding.Hooks = settings.Hooks{
			OnLand: []string{
				`echo "hook exploded" >&2; exit 42`,
				`echo continued > '` + marker + `'`,
			},
			TimeoutSeconds: 10,
		}

		out, err := l.landWithActions(context.Background(), Candidate{ItemID: itemID, RunID: "run-fail"})
		if err != nil {
			t.Fatalf("landWithActions error = %v, want nil", err)
		}
		if out.Result != LandLanded {
			t.Fatalf("landWithActions result = %q, want %q", out.Result, LandLanded)
		}
		if !strings.Contains(report.String(), "warning: lifecycle hook land[0]") || !strings.Contains(report.String(), "hook exploded") {
			t.Errorf("report = %q, want warning with hook output", report.String())
		}
		if b, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(b)) != "continued" {
			t.Fatalf("second hook after failure did not run: %q, %v", string(b), err)
		}
	})

	t.Run("timing out hook logs warning and does not fail landing", func(t *testing.T) {
		t.Parallel()
		l, _, commit := actionFixture(t)
		tip := commit("slow.txt")
		itemID := "item-hook-timeout"
		insertHookTestItem(t, l.cfg.Store, itemID, "Timeout hook test", StateInQueue)

		report := &strings.Builder{}
		l.cfg.Report = report
		l.cfg.Steps = &hookLandSteps{tip: tip}
		l.cfg.PostLanding.Hooks = settings.Hooks{
			OnLand:         []string{`sleep 10`},
			TimeoutSeconds: 1,
		}

		start := time.Now()
		out, err := l.landWithActions(context.Background(), Candidate{ItemID: itemID, RunID: "run-timeout"})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("landWithActions error = %v, want nil", err)
		}
		if out.Result != LandLanded {
			t.Fatalf("landWithActions result = %q, want %q", out.Result, LandLanded)
		}
		if elapsed >= 5*time.Second {
			t.Fatalf("hook timeout took %s, expected bounded ~1s timeout", elapsed)
		}
		if !strings.Contains(report.String(), "warning: lifecycle hook land[0]") || !strings.Contains(report.String(), "timed out") {
			t.Errorf("report = %q, want timeout warning", report.String())
		}
	})
}

func TestLifecycleHookOnCloseAndOnBlocked(t *testing.T) {
	t.Parallel()
	l, _, _ := actionFixture(t)
	closeItemID := "item-close-1"
	blockedItemID := "item-blocked-1"
	insertHookTestItem(t, l.cfg.Store, closeItemID, "Close hook title", "closed")
	insertHookTestItem(t, l.cfg.Store, blockedItemID, "Blocked hook title", StateBlocked)

	closeOut := filepath.Join(t.TempDir(), "close.txt")
	blockedOut := filepath.Join(t.TempDir(), "blocked.txt")
	l.cfg.PostLanding.Hooks = settings.Hooks{
		OnClose:        []string{`printf '%s|%s|%s|%s|%s\n' "$TILLR_HOOK_EVENT" "$TILLR_ITEM_ID" "$TILLR_ITEM_TITLE" "$TILLR_ITEM_STATE" "$TILLR_COMMIT_SHA" > '` + closeOut + `'`},
		OnBlocked:      []string{`printf '%s|%s|%s|%s|%s\n' "$TILLR_HOOK_EVENT" "$TILLR_ITEM_ID" "$TILLR_ITEM_TITLE" "$TILLR_ITEM_STATE" "$TILLR_COMMIT_SHA" > '` + blockedOut + `'`},
		TimeoutSeconds: 10,
	}

	l.runLifecycleHooks(context.Background(), LifecycleHookClose, closeItemID, "closed", "")
	l.runLifecycleHooks(context.Background(), LifecycleHookBlocked, blockedItemID, StateBlocked, "")

	gotClose, err := os.ReadFile(closeOut)
	if err != nil {
		t.Fatalf("read close output: %v", err)
	}
	if string(gotClose) != "close|item-close-1|Close hook title|closed|\n" {
		t.Errorf("close hook output = %q", string(gotClose))
	}

	gotBlocked, err := os.ReadFile(blockedOut)
	if err != nil {
		t.Fatalf("read blocked output: %v", err)
	}
	if string(gotBlocked) != "blocked|item-blocked-1|Blocked hook title|blocked|\n" {
		t.Errorf("blocked hook output = %q", string(gotBlocked))
	}
}
