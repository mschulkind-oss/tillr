package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func faultOf(t *testing.T, path, itemID string) drain.ItemFault {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var fault drain.ItemFault
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := drain.ReadItemFaults(r)
		fault = faults[itemID]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return fault
}

func clearFault(t *testing.T, path, itemID string) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := drain.ReadItemFaults(r)
		seq = faults[itemID].Seq
		return err
	})
	s.Close()
	if err != nil || seq == 0 {
		t.Fatalf("reading fault for %s: %d/%v", itemID, seq, err)
	}
	if code, out := invoke(t, "clear-fault", "--store", path, "--item", itemID, "--fault", fmt.Sprint(seq)); code != 0 {
		t.Fatalf("clear fault %d: %s", code, out)
	}
}

func TestClearFaultRequiresTheCurrentEvidenceAndDoesNotEraseIt(t *testing.T) {
	t.Parallel()
	path := scratch(t, "fault-store") + "/state.db"
	fixtureAt(t, path, itemRecord("item_041", "in-queue"))
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		id := "item_041"
		for i := 0; i < 2; i++ {
			if _, err := tx.Append(event.Event{Kind: "drain.item-fault", ObjectType: "item", ObjectID: &id, Payload: []byte(fmt.Sprintf(`{"item_id":"item_041","reason":"gate-harness-error","detail":"fault %d"}`, i)), At: time.Now()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if code, out := invoke(t, "clear-fault", "--store", path, "--item", "item_041", "--fault", "1"); code != 2 || !strings.Contains(string(out), "inspect waiting again") {
		t.Fatalf("stale clear %d %s", code, out)
	}
	clearFault(t, path, "item_041")
	s, err = store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := drain.ReadItemFaults(r)
		if err != nil {
			return err
		}
		if len(faults) != 0 {
			t.Errorf("fault remains: %+v", faults)
		}
		var n int
		err = r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.item-fault'`).Scan(&n)
		if n != 2 {
			t.Errorf("diagnosis erased evidence: %d", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := invoke(t, "clear-fault", "--store", path, "--item", "item_041", "--fault", "1"); code != 2 {
		t.Fatalf("absent fault clear %d", code)
	}
}

func TestClearFaultPrintsClearedItemAndFault(t *testing.T) {
	t.Parallel()
	path := scratch(t, "fault-print-store") + "/state.db"
	fixtureAt(t, path, itemRecord("item_042", "in-queue"))
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		id := "item_042"
		var err error
		seq, err = tx.Append(event.Event{
			Kind:       "drain.item-fault",
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{"item_id":"item_042","reason":"stage-failed","detail":"worktree missing"}`),
			At:         time.Now(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "clear-fault", "--store", path, "--item", "item_042", "--fault", fmt.Sprint(seq))
	if code != 0 {
		t.Fatalf("clear-fault failed (%d): %s", code, out)
	}
	want := fmt.Sprintf("cleared fault %d (stage-failed) on item_042\n", seq)
	if string(out) != want {
		t.Fatalf("clear-fault output = %q, want %q", string(out), want)
	}
}

func TestClearFaultAllMatchingForItemClearsEveryActiveReason(t *testing.T) {
	t.Parallel()
	path := scratch(t, "fault-item-all-matching-store") + "/state.db"
	fixtureAt(t, path, itemRecord("item_many", "in-queue"), itemRecord("item_other", "in-queue"))
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, seed := range []struct{ item, reason string }{
			{"item_many", "stage-failed"},
			{"item_many", "gate-stalled"},
			{"item_other", "stage-failed"},
		} {
			id := seed.item
			if _, err := tx.Append(event.Event{Kind: "drain.item-fault", ObjectType: "item", ObjectID: &id, Payload: []byte(fmt.Sprintf(`{"item_id":%q,"reason":%q,"detail":"active"}`, seed.item, seed.reason)), At: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "clear-fault", "--store", path, "--item", "item_many", "--all-matching", "--json")
	if code != 0 {
		t.Fatalf("item-scoped --all-matching failed (%d): %s", code, out)
	}
	var report struct {
		ItemID  string `json:"item_id"`
		Count   int    `json:"count"`
		Cleared []struct {
			Reason string `json:"reason"`
		} `json:"cleared"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	if report.ItemID != "item_many" || report.Count != 2 || len(report.Cleared) != 2 {
		t.Fatalf("item-scoped report: %+v", report)
	}
	if report.Cleared[0].Reason != "gate-stalled" || report.Cleared[1].Reason != "stage-failed" {
		t.Fatalf("faults were not cleared newest-first: %+v", report.Cleared)
	}
	if f := faultOf(t, path, "item_many"); f.Seq != 0 {
		t.Fatalf("item_many still has a fault: %+v", f)
	}
	if f := faultOf(t, path, "item_other"); f.Seq == 0 {
		t.Fatal("item-scoped clear removed another item's fault")
	}
}

func TestClearFaultAllMatchingStopsAtNewerNonMatchingHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		itemArgs   []string
		patternArg string
	}{
		{name: "global", patternArg: "--all-matching"},
		{name: "item-scoped", itemArgs: []string{"--item", "item_interleaved"}, patternArg: "-all-matching"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := scratch(t, "fault-interleaved-"+tc.name) + "/state.db"
			fixtureAt(t, path, itemRecord("item_interleaved", "in-queue"))
			s, err := store.Open(context.Background(), path, true)
			if err != nil {
				t.Fatal(err)
			}
			var newest int64
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				id := "item_interleaved"
				for _, reason := range []string{"gate-stalled", "stage-failed", "gate-timed-out"} {
					seq, err := tx.Append(event.Event{Kind: "drain.item-fault", ObjectType: "item", ObjectID: &id, Payload: []byte(fmt.Sprintf(`{"item_id":%q,"reason":%q,"detail":"active"}`, id, reason)), At: time.Now().UTC()})
					if err != nil {
						return err
					}
					newest = seq
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()

			args := []string{"clear-fault", "--store", path}
			args = append(args, tc.itemArgs...)
			args = append(args, tc.patternArg, "gate-", "--dry-run", "--json")
			code, out := invoke(t, args...)
			if code != 0 {
				t.Fatalf("dry-run failed (%d): %s", code, out)
			}
			var dry struct {
				Cleared []struct {
					Fault  int64  `json:"fault"`
					Reason string `json:"reason"`
				} `json:"cleared"`
			}
			if err := json.Unmarshal(out, &dry); err != nil {
				t.Fatalf("decode dry-run: %v\n%s", err, out)
			}
			if len(dry.Cleared) != 1 || dry.Cleared[0].Fault != newest || dry.Cleared[0].Reason != "gate-timed-out" {
				t.Fatalf("dry-run crossed non-matching hold: %+v", dry.Cleared)
			}
			if f := faultOf(t, path, "item_interleaved"); f.Seq != newest {
				t.Fatalf("dry-run mutated the active hold: %+v", f)
			}

			args = []string{"clear-fault", "--store", path}
			args = append(args, tc.itemArgs...)
			args = append(args, tc.patternArg, "gate-", "--json")
			code, out = invoke(t, args...)
			if code != 0 {
				t.Fatalf("live clear failed (%d): %s", code, out)
			}
			var live struct {
				Cleared []struct {
					Reason string `json:"reason"`
				} `json:"cleared"`
			}
			if err := json.Unmarshal(out, &live); err != nil {
				t.Fatalf("decode live clear: %v\n%s", err, out)
			}
			if len(live.Cleared) != 1 || live.Cleared[0].Reason != "gate-timed-out" {
				t.Fatalf("live clear crossed non-matching hold: %+v", live.Cleared)
			}
			if f := faultOf(t, path, "item_interleaved"); f.Reason != "stage-failed" {
				t.Fatalf("newer non-matching hold was not left active: %+v", f)
			}
		})
	}
}

func TestClearFaultHelp(t *testing.T) {
	if code, out := invoke(t, "clear-fault", "--help"); code != 0 || !strings.Contains(string(out), "tillr-drain clear-fault --store PATH") {
		t.Fatalf("clear-fault --help: code=%d out=%q", code, out)
	}
}

func TestClearFaultAllMatchingAndDryRun(t *testing.T) {
	t.Parallel()
	path := scratch(t, "fault-all-matching-store") + "/state.db"
	fixtureAt(t, path,
		itemRecord("item_a", "in-queue"),
		itemRecord("item_b", "in-queue"),
		itemRecord("item_c", "in-queue"),
		itemRecord("item_d", "in-queue"),
	)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	seqs := map[string]int64{}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		seeds := []struct {
			id, reason, detail string
		}{
			{"item_a", "gate-harness-error", "missing runner"},
			{"item_b", "gate-stalled", "stalled twice"},
			{"item_c", "stage-failed", "worktree missing"},
			{"item_d", "verify-triage", "needs retry ack"},
		}
		for _, seed := range seeds {
			id := seed.id
			seq, err := tx.Append(event.Event{
				Kind:       "drain.item-fault",
				ObjectType: "item",
				ObjectID:   &id,
				Payload:    []byte(fmt.Sprintf(`{"item_id":%q,"reason":%q,"detail":%q}`, seed.id, seed.reason, seed.detail)),
				At:         time.Now().UTC(),
			})
			if err != nil {
				return err
			}
			seqs[seed.id] = seq
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// --all-matching still refuses a sequence, which would make the bulk form ambiguous.
	if code, _ := invoke(t, "clear-fault", "--store", path, "--all-matching", "gate-", "--item", "item_a", "--fault", "1"); code != 2 {
		t.Fatalf("expected exit 2 for --all-matching with --fault, got %d", code)
	}
	if code, out := invoke(t, "clear-fault", "--store", path, "--all-matching"); code != 2 || !strings.Contains(string(out), "without --item") {
		t.Fatalf("bare global --all-matching should refuse cleanly: code=%d out=%q", code, out)
	}

	// Single-fault --dry-run must not mutate state.db.
	code, out := invoke(t, "clear-fault", "--store", path, "--item", "item_c", "--fault", fmt.Sprint(seqs["item_c"]), "--dry-run")
	if code != 0 {
		t.Fatalf("single --dry-run failed (%d): %s", code, out)
	}
	if want := fmt.Sprintf("would clear fault %d (stage-failed) on item_c\n", seqs["item_c"]); string(out) != want {
		t.Fatalf("single --dry-run output = %q, want %q", string(out), want)
	}
	if f := faultOf(t, path, "item_c"); f.Seq != seqs["item_c"] {
		t.Fatalf("single --dry-run mutated state.db: fault=%+v", f)
	}

	// Bulk --all-matching --dry-run (human output) must report matches without mutating state.db.
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "gate-", "--dry-run")
	if code != 0 {
		t.Fatalf("bulk --dry-run failed (%d): %s", code, out)
	}
	gotHuman := string(out)
	if !strings.Contains(gotHuman, "would clear fault") || !strings.Contains(gotHuman, "item_a") || !strings.Contains(gotHuman, "item_b") {
		t.Fatalf("bulk --dry-run human output missing expected items: %q", gotHuman)
	}
	if strings.Contains(gotHuman, "item_c") || strings.Contains(gotHuman, "item_d") {
		t.Fatalf("bulk --dry-run human output included non-matching items: %q", gotHuman)
	}

	// Bulk --all-matching --dry-run --json must emit structured JSON and leave state.db untouched.
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "gate-", "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("bulk --dry-run --json failed (%d): %s", code, out)
	}
	var report struct {
		DryRun  bool   `json:"dry_run"`
		Match   string `json:"match"`
		Count   int    `json:"count"`
		Cleared []struct {
			ItemID string `json:"item_id"`
			Fault  int64  `json:"fault"`
			Reason string `json:"reason"`
		} `json:"cleared"`
		Skipped []struct {
			ItemID string `json:"item_id"`
			Reason string `json:"reason"`
			Skip   string `json:"skip"`
		} `json:"skipped"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decoding --dry-run --json output: %v\n%s", err, out)
	}
	if !report.DryRun || report.Match != "gate-" || report.Count != 2 || len(report.Cleared) != 2 {
		t.Fatalf("unexpected --dry-run --json report: %+v", report)
	}
	if report.Cleared[0].ItemID != "item_a" || report.Cleared[1].ItemID != "item_b" {
		t.Fatalf("unexpected cleared order/items: %+v", report.Cleared)
	}
	// Verify state.db still has zero clearing events after dry-runs.
	rs, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		var clearedCount int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.item-fault-cleared'`).Scan(&clearedCount); err != nil {
			return err
		}
		if clearedCount != 0 {
			t.Fatalf("--dry-run wrote %d clearing events", clearedCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rs.Close()

	// Bulk --all-matching --json (live mutation) clears item_a and item_b only.
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "gate-", "--json")
	if code != 0 {
		t.Fatalf("bulk --json failed (%d): %s", code, out)
	}
	report = struct {
		DryRun  bool   `json:"dry_run"`
		Match   string `json:"match"`
		Count   int    `json:"count"`
		Cleared []struct {
			ItemID string `json:"item_id"`
			Fault  int64  `json:"fault"`
			Reason string `json:"reason"`
		} `json:"cleared"`
		Skipped []struct {
			ItemID string `json:"item_id"`
			Reason string `json:"reason"`
			Skip   string `json:"skip"`
		} `json:"skipped"`
	}{}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decoding --json output: %v\n%s", err, out)
	}
	if report.DryRun || report.Count != 2 {
		t.Fatalf("unexpected live --json report: %+v", report)
	}
	if f := faultOf(t, path, "item_a"); f.Seq != 0 {
		t.Fatalf("item_a fault not cleared: %+v", f)
	}
	if f := faultOf(t, path, "item_b"); f.Seq != 0 {
		t.Fatalf("item_b fault not cleared: %+v", f)
	}
	if f := faultOf(t, path, "item_c"); f.Seq != seqs["item_c"] {
		t.Fatalf("non-matching item_c fault was cleared: %+v", f)
	}

	// Bulk --all-matching "*" clears stage-failed (item_c) and skips verify-triage (item_d).
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "*")
	if code != 0 {
		t.Fatalf("bulk wildcard failed (%d): %s", code, out)
	}
	if !strings.Contains(string(out), "cleared fault") || !strings.Contains(string(out), "item_c") || !strings.Contains(string(out), "skipped fault") || !strings.Contains(string(out), "item_d") {
		t.Fatalf("bulk wildcard output unexpected: %q", string(out))
	}
	if f := faultOf(t, path, "item_c"); f.Seq != 0 {
		t.Fatalf("item_c fault not cleared by wildcard: %+v", f)
	}
	if f := faultOf(t, path, "item_d"); f.Seq != seqs["item_d"] {
		t.Fatalf("verify-triage item_d should have been skipped: %+v", f)
	}

	// Non-matching pattern exits 0 cleanly in human and JSON modes.
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "no-such-fault")
	if code != 0 || !strings.Contains(string(out), `no active faults matching "no-such-fault"`) {
		t.Fatalf("no-match human output (%d): %q", code, string(out))
	}
	code, out = invoke(t, "clear-fault", "--store", path, "--all-matching", "no-such-fault", "--json")
	if code != 0 {
		t.Fatalf("no-match --json failed (%d): %s", code, out)
	}
	var emptyReport struct {
		Count   int   `json:"count"`
		Cleared []any `json:"cleared"`
	}
	if err := json.Unmarshal(out, &emptyReport); err != nil {
		t.Fatalf("decoding no-match --json: %v\n%s", err, out)
	}
	if emptyReport.Count != 0 || emptyReport.Cleared == nil || len(emptyReport.Cleared) != 0 {
		t.Fatalf("unexpected no-match --json report: %+v", emptyReport)
	}
}
