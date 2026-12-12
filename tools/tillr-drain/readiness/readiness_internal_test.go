package readiness

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestARetryAcknowledgesTheGatesWordOverTheWalls pins judged-and-walled acknowledgment
// precedence: when a run is both judged and unjudged/walled, the gate's acknowledgment
// governs. Reading the unjudged branch unguarded would refuse both values, so the retry
// would never count as dispatchable.
func TestARetryAcknowledgesTheGatesWordOverTheWalls(t *testing.T) {
	const runID = "run-item_042-20261109T000000Z"
	history := &History{
		ran:      map[string]bool{"item_042": true},
		known:    map[string]bool{"item_042": true},
		latest:   map[string]string{"item_042": runID},
		judged:   map[string]bool{runID: true},
		unjudged: map[string]bool{runID: true},
		retries: map[string]retryAuthorization{
			"item_042": {supersedes: runID, acknowledge: retryAckGateFailed},
		},
	}
	item := Item{ItemID: "item_042", State: "in-queue"}
	if !history.Dispatchable(item, nil, nil, "", nil) {
		t.Fatalf("a judged-and-walled run acknowledged %q reads not dispatchable", retryAckGateFailed)
	}
	// The wall's own acknowledgment is refused, because the gate's word is the one that
	// governs a judged run.
	history.retries["item_042"] = retryAuthorization{supersedes: runID, acknowledge: retryAckUnjudged}
	if history.Dispatchable(item, nil, nil, "", nil) {
		t.Fatalf("a judged-and-walled run accepted %q, want the gate's acknowledgment", retryAckUnjudged)
	}
	// The control: a walled run the gate never saw still takes the wall's acknowledgment,
	// so the guard did not simply stop reading `unjudged`.
	history.judged = map[string]bool{}
	if !history.Dispatchable(item, nil, nil, "", nil) {
		t.Fatalf("an unjudged-only walled run refused %q", retryAckUnjudged)
	}
}

func TestARetryOnAPassedGateNeedsNoGateFailedAck(t *testing.T) {
	const runID = "run-item_042-20261109T000000Z"
	history := &History{
		ran:        map[string]bool{"item_042": true},
		known:      map[string]bool{"item_042": true},
		latest:     map[string]string{"item_042": runID},
		judged:     map[string]bool{runID: true},
		gatePassed: map[string]bool{runID: true},
		retries: map[string]retryAuthorization{
			"item_042": {supersedes: runID},
		},
	}
	item := Item{ItemID: "item_042", State: "in-queue"}
	if !history.Dispatchable(item, nil, nil, "", nil) {
		t.Fatalf("a bare retry on a run whose gate passed reads not dispatchable")
	}
}

// TestItemHistoryReadsStatesFromPayloads pins payload `state` parsing in readItemHistory:
// what counts as a state is a non-empty string in a payload that is valid JSON.
func TestItemHistoryReadsStatesFromPayloads(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(w *store.Tx) error {
		// idx_events_payload_run_id evaluates json_extract(payload, '$.run_id') on insert;
		// drop it here to simulate a pre-index corrupted row and exercise readItemHistory's guard.
		if _, err := w.Exec(`DROP INDEX IF EXISTS idx_events_payload_run_id`); err != nil {
			return err
		}
		for i, payload := range []string{
			`{"state":"in-progress"}`,
			`{"state":"open"}`,
			`{"state":""}`,
			`{"state":7}`,
			`{"other":"x"}`,
			`not json`,
			`["state"]`,
		} {
			if _, err := w.Exec(
				`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item',?,?,?)`,
				"hist-"+string(rune('a'+i)), payload, 2000+i,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hist := &History{known: map[string]bool{}, inProgress: map[string]bool{}}
	if err := db.ReadTx(ctx, func(r *store.Reader) error { return readItemHistory(r, hist) }); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][2]bool{
		"hist-a": {true, true},
		"hist-b": {true, false},
		"hist-c": {false, false},
		"hist-d": {false, false},
		"hist-e": {false, false},
		"hist-f": {false, false},
		"hist-g": {false, false},
	} {
		if hist.known[id] != want[0] || hist.inProgress[id] != want[1] {
			t.Errorf("%s: known=%v inProgress=%v, want %v", id, hist.known[id], hist.inProgress[id], want)
		}
	}
}

func TestReadGateVerdictsDualMatchesLegacyAndDrainKinds(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(w *store.Tx) error {
		for i, row := range []struct {
			kind    string
			runID   string
			payload string
		}{
			{"gate.verdict", "run-legacy", `{"result":"fail"}`},
			{"drain.gate-verdict", "run-drain", `{"result":"pass"}`},
		} {
			if _, err := w.Exec(
				`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES (?,?,?,?,?)`,
				row.kind, "run", row.runID, row.payload, 3000+i,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got map[string]string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = readGateVerdicts(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got["run-legacy"] != "fail" {
		t.Errorf("run-legacy = %q, want fail", got["run-legacy"])
	}
	if got["run-drain"] != "pass" {
		t.Errorf("run-drain = %q, want pass", got["run-drain"])
	}
}
