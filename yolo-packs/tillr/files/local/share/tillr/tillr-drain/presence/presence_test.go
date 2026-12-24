package presence

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	for _, kind := range []string{"drain.started", "run.resume"} {
		_ = event.Register(kind, "presence-test")
	}
}

func TestSameBoot(t *testing.T) {
	if !SameBoot("boot-a:pid:[1]", "boot-a:pid:[2]") {
		t.Fatal("same boot prefix returned false")
	}
	if SameBoot("boot-a:pid:[1]", "boot-b:pid:[1]") {
		t.Fatal("different boot prefix returned true")
	}
	if !SameBoot("unknown", "boot-b:pid:[1]") {
		t.Fatal("missing colon treated as reboot")
	}
	if !SameBoot(":pid:[1]", "boot-b:pid:[1]") {
		t.Fatal("empty boot prefix treated as reboot")
	}
}

func openPresenceTestStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS lanes (
			lane_id TEXT PRIMARY KEY,
			state TEXT NOT NULL,
			run_id TEXT,
			leased_until INTEGER
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (
			session_id TEXT PRIMARY KEY,
			started_at INTEGER NOT NULL,
			refreshed_at INTEGER NOT NULL,
			next_pass_at INTEGER NOT NULL,
			loop_owner TEXT,
			ended_at INTEGER
		)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return path, s
}

func TestEndedSessionOwnersLatestWins(t *testing.T) {
	path, s := openPresenceTestStore(t)
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	foreign := *here
	boot, ns, _ := cutDomain(here.Domain)
	foreign.Domain = boot + ":" + ns + "-old"
	foreign.PID = 99999
	raw, err := json.Marshal(foreign)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES('s1', 100, 100, 100, ?, NULL)`, string(raw)); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES('s2', 200, 200, 200, ?, 250)`, string(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		ended, err := EndedSessionOwners(r)
		if err != nil {
			return err
		}
		if !ended[foreign] {
			t.Fatalf("EndedSessionOwners[%+v] = false, want true when latest session ended", foreign)
		}
		if !SessionOwnerGone(r, path, foreign) {
			t.Fatalf("SessionOwnerGone = false, want true when latest session ended")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestForeignOwnerGoneAndForeignRunLiveAcrossReboot(t *testing.T) {
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rebooted := *here
	rebooted.Domain = "different-boot:pid:[1]"
	if !ForeignOwnerGone("/tmp/nonexistent", rebooted, *here, map[Owner]bool{}) {
		t.Fatal("ForeignOwnerGone returned false after reboot")
	}
	if ForeignRunLive(nil, false, rebooted.Domain, here.Domain) {
		t.Fatal("ForeignRunLive returned true after reboot even without locator")
	}
	if !ForeignRunLive(nil, false, here.Domain+"-other", here.Domain) {
		t.Fatal("ForeignRunLive returned false on same boot without locator")
	}
}

func TestOpenForWritingTreatsENAMETOOLONGAsAbsent(t *testing.T) {
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	boot, _, _ := cutDomain(here.Domain)
	otherDomain := boot + ":pid:[1]"
	oversizedRunID := "run-item-" + strings.Repeat("failover-", 28) + "restart"
	if len(oversizedRunID) <= 255 {
		t.Fatalf("oversizedRunID len = %d, want > 255", len(oversizedRunID))
	}
	path := filepath.Join(t.TempDir(), oversizedRunID, "run.record.json")
	state, err := OpenForWriting(path)
	if err != nil || state != StreamAbsent {
		t.Fatalf("OpenForWriting(ENAMETOOLONG) = (%v, %v), want (%v, nil)", state, err, StreamAbsent)
	}
	if ForeignRunLive([]string{path}, true, otherDomain, here.Domain) {
		t.Fatal("ForeignRunLive returned true for a stream path that cannot exist (ENAMETOOLONG)")
	}
}

func TestDeadRunsReplayAndProtection(t *testing.T) {
	path, s := openPresenceTestStore(t)
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rebooted := *here
	rebooted.Domain = "old-boot:pid:[1]"
	rebooted.PID = 4242

	now := time.Now().UTC()
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		// 1. Rebooted owner's run -> dead.
		p1, _ := json.Marshal(map[string]any{
			"loop_owner": rebooted,
			"decision": map[string]any{
				"item_id":     "item-1",
				"lane_id":     "lane-1",
				"run_request": map[string]any{"run_id": "run-1", "item_id": "item-1", "lane_id": "lane-1", "backend": "fixture"},
			},
		})
		id1 := "run-1"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id1, Payload: p1, At: now}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-1', NULL)`); err != nil {
			return err
		}

		// 2. Resumed run whose owner was rebooted -> run.resume carries owner -> dead.
		p2, _ := json.Marshal(map[string]any{
			"loop_owner": rebooted,
			"decision": map[string]any{
				"item_id":     "item-2",
				"lane_id":     "lane-2",
				"run_request": map[string]any{"run_id": "run-2", "item_id": "item-2", "lane_id": "lane-2", "backend": "fixture"},
			},
		})
		id2 := "run-2"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id2, Payload: p2, At: now}); err != nil {
			return err
		}
		resPayload, _ := json.Marshal(map[string]any{
			"run_id":     "run-2",
			"item_id":    "item-2",
			"lane_id":    "lane-2",
			"backend":    "fixture",
			"session_id": "33b5f2d2-0cd4-4a49-b293-c58f5635561f",
			"resumed_at": now.Format(time.RFC3339),
		})
		if _, err := tx.Append(event.Event{Kind: "run.resume", ObjectType: "run", ObjectID: &id2, Payload: resPayload, At: now}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-2', 'leased', 'run-2', NULL)`); err != nil {
			return err
		}

		// 3. Unowned lease -> protected (not dead).
		p3, _ := json.Marshal(map[string]any{
			"decision": map[string]any{
				"item_id":     "item-3",
				"lane_id":     "lane-3",
				"run_request": map[string]any{"run_id": "run-3", "item_id": "item-3", "lane_id": "lane-3", "backend": "fixture"},
			},
		})
		id3 := "run-3"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id3, Payload: p3, At: now}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-3', 'leased', 'run-3', NULL)`); err != nil {
			return err
		}

		// 4. Live owner -> protected (not dead).
		p4, _ := json.Marshal(map[string]any{
			"loop_owner": here,
			"decision": map[string]any{
				"item_id":     "item-4",
				"lane_id":     "lane-4",
				"run_request": map[string]any{"run_id": "run-4", "item_id": "item-4", "lane_id": "lane-4", "backend": "fixture"},
			},
		})
		id4 := "run-4"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id4, Payload: p4, At: now}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-4', 'leased', 'run-4', NULL)`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		dead, err := DeadRuns(r, path, "")
		if err != nil {
			return err
		}
		if !dead["run-1"] {
			t.Fatalf("run-1 (rebooted owner) not marked dead: %v", dead)
		}
		if !dead["run-2"] {
			t.Fatalf("run-2 (resumed, rebooted owner) not marked dead: %v", dead)
		}
		if dead["run-3"] {
			t.Fatalf("run-3 (unowned) should be protected, got dead: %v", dead)
		}
		if dead["run-4"] {
			t.Fatalf("run-4 (live owner) should be protected, got dead: %v", dead)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func cutDomain(d string) (string, string, bool) {
	for i := 0; i < len(d); i++ {
		if d[i] == ':' {
			return d[:i], d[i+1:], true
		}
	}
	return d, "", false
}

// A verdict ends a run's examination: replay drops the examiner, so a run whose own loop
// is gone is dead once judged. DeadRuns reads the verdict event under the name the drain
// used to write and under the drain's own kind; the unjudged run keeps its live examiner.
func TestDeadRunsTreatsAVerdictUnderEitherNameAsJudged(t *testing.T) {
	path, s := openPresenceTestStore(t)
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rebooted := *here
	rebooted.Domain = "old-boot:pid:[1]"
	rebooted.PID = 4242
	now := time.Now().UTC()
	kinds := map[string]string{"run-legacy": "gate.verdict", "run-drain": "drain.gate-verdict", "run-unjudged": ""}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for runID, verdictKind := range kinds {
			lane := "lane-" + runID
			payload, _ := json.Marshal(map[string]any{
				"loop_owner": rebooted,
				"decision": map[string]any{
					"item_id": "item-" + runID, "lane_id": lane,
					"run_request": map[string]any{"run_id": runID, "item_id": "item-" + runID, "lane_id": lane, "backend": "fixture"},
				},
			})
			id := runID
			if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id, Payload: payload, At: now}); err != nil {
				return err
			}
			examiner, _ := json.Marshal(here)
			if _, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,'drain.examination.owner','run',?,?)`, id, string(examiner)); err != nil {
				return err
			}
			if verdictKind != "" {
				// Raw rows: drain.gate-verdict is not yet registered in storelog during this phase.
				if _, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,?,'run',?,'{"result":"pass"}')`, verdictKind, id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?, 'leased', ?, NULL)`, lane, runID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		dead, err := DeadRuns(r, path, "")
		if err != nil {
			return err
		}
		if dead["run-unjudged"] {
			t.Fatalf("the unjudged run keeps its live examiner but is marked dead: %v", dead)
		}
		for _, runID := range []string{"run-legacy", "run-drain"} {
			if !dead[runID] {
				t.Fatalf("%s was judged under its verdict kind, so its examiner is gone and it is dead: %v", runID, dead)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeadRunsIncludesUnleasedDeadRunningRow(t *testing.T) {
	path, s := openPresenceTestStore(t)
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rebooted := *here
	rebooted.Domain = "old-boot:pid:[1]"
	rebooted.PID = 4242
	now := time.Now().UTC()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		payload, _ := json.Marshal(map[string]any{
			"loop_owner": rebooted,
			"decision": map[string]any{
				"item_id": "item-unleased", "lane_id": "lane-1",
				"run_request": map[string]any{"run_id": "run-unleased-dead", "item_id": "item-unleased", "lane_id": "lane-1", "backend": "fixture"},
			},
		})
		id := "run-unleased-dead"
		if _, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &id, Payload: payload, At: now}); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs(run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, backend TEXT, state TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'idle', NULL, NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES('run-unleased-dead', 'item-unleased', 'lane-1', 'fixture', 'running', ?, 0)`, now.UnixMilli()); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		dead, err := DeadRuns(r, path, "")
		if err != nil {
			return err
		}
		if !dead["run-unleased-dead"] {
			t.Fatalf("unleased dead running row was not marked dead: %v", dead)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDeadRunsDetectsDeadPIDInCurrentLiveLoopAndProtectsLivePID(t *testing.T) {
	path, s := openPresenceTestStore(t)
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	selfPID := os.Getpid()
	selfStart, err := ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}
	now := time.Now().UTC()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS runs(run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, backend TEXT, state TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0, runner_pid INTEGER, runner_start TEXT)`); err != nil {
			return err
		}
		appendStart := func(runID, itemID, laneID string) error {
			payload, _ := json.Marshal(map[string]any{
				"loop_owner": *here,
				"decision": map[string]any{
					"item_id": itemID, "lane_id": laneID,
					"run_request": map[string]any{"run_id": runID, "item_id": itemID, "lane_id": laneID, "backend": "fixture"},
				},
			})
			_, err := tx.Append(event.Event{Kind: "drain.started", ObjectType: "run", ObjectID: &runID, Payload: payload, At: now})
			return err
		}
		if err := appendStart("run-dead-pid", "item-dead-pid", "lane-1"); err != nil {
			return err
		}
		if err := appendStart("run-live-pid", "item-live-pid", "lane-2"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-dead-pid', NULL), ('lane-2', 'leased', 'run-live-pid', NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
			('run-dead-pid', 'item-dead-pid', 'lane-1', 'fixture', 'running', ?, 0, ?, '999999999-recycled'),
			('run-live-pid', 'item-live-pid', 'lane-2', 'fixture', 'running', ?, 0, ?, ?),
			('run-unowned-dead-pid', 'item-unowned', 'lane-3', 'fixture', 'running', ?, 0, ?, '888888888-recycled')`,
			now.UnixMilli(), selfPID,
			now.UnixMilli(), selfPID, selfStart,
			now.UnixMilli(), selfPID,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		dead, err := DeadRuns(r, path, "")
		if err != nil {
			return err
		}
		if !dead["run-dead-pid"] {
			t.Fatalf("dead-PID running row under live loop was not marked dead: %v", dead)
		}
		if !dead["run-unowned-dead-pid"] {
			t.Fatalf("unowned dead-PID running row was not marked dead: %v", dead)
		}
		if dead["run-live-pid"] {
			t.Fatalf("genuinely live-PID running row was wrongly marked dead: %v", dead)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSweepStaleLoopPresence(t *testing.T) {
	path, s := openPresenceTestStore(t)
	identity, err := StoreIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	boot, ns, _ := cutDomain(here.Domain)

	// 1. Dead same-domain PID (closed, unwritten) -> must be swept.
	deadSameDomain := *here
	deadSameDomain.PID = 999998
	deadSameDomain.Start = "1"
	f, err := OpenLoopPresence(identity, deadSameDomain)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	deadSamePath := LoopPresencePath(identity, deadSameDomain)

	// 2. Prior-boot owner (closed, unwritten) -> must be swept.
	priorBoot := *here
	priorBoot.Domain = "prior-boot-id:" + ns
	priorBoot.PID = 42
	f, err = OpenLoopPresence(identity, priorBoot)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	priorBootPath := LoopPresencePath(identity, priorBoot)

	// 3. Live open-for-writing presence file -> must NOT be swept.
	liveOwner := *here
	liveOwner.PID = 999997
	liveOwner.Start = "2"
	liveFile, err := OpenLoopPresence(identity, liveOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer liveFile.Close()
	livePath := LoopPresencePath(identity, liveOwner)

	// 4. Same-boot foreign-domain owner with un-ended session -> must NOT be swept.
	foreignUnended := *here
	foreignUnended.Domain = boot + ":" + ns + "-other-live"
	foreignUnended.PID = 101
	f, err = OpenLoopPresence(identity, foreignUnended)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	foreignUnendedPath := LoopPresencePath(identity, foreignUnended)

	// 5. Same-boot foreign-domain owner with ended session -> must be swept.
	foreignEnded := *here
	foreignEnded.Domain = boot + ":" + ns + "-other-ended"
	foreignEnded.PID = 102
	f, err = OpenLoopPresence(identity, foreignEnded)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	foreignEndedPath := LoopPresencePath(identity, foreignEnded)

	// Record sessions in drain_sessions for #4 (un-ended) and #5 (ended).
	now := time.Now().UTC()
	unendedRaw, _ := json.Marshal(foreignUnended)
	endedRaw, _ := json.Marshal(foreignEnded)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES('sess-unended', ?, ?, ?, ?, NULL)`,
			now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), string(unendedRaw)); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES('sess-ended', ?, ?, ?, ?, ?)`,
			now.UnixMilli(), now.UnixMilli(), now.UnixMilli(), string(endedRaw), now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	removed, err := SweepStaleLoopPresenceWithStore(context.Background(), path, now)
	if err != nil {
		t.Fatalf("SweepStaleLoopPresenceWithStore: %v", err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3 (deadSameDomain, priorBoot, foreignEnded)", removed)
	}
	for _, gone := range []string{deadSamePath, priorBootPath, foreignEndedPath} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected stale presence file %s to be removed, stat err = %v", gone, err)
		}
	}
	for _, kept := range []string{livePath, foreignUnendedPath} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected active/needed presence file %s to remain, stat err = %v", kept, err)
		}
	}
}

func TestOwnerDeadAndSessionOwnerGone(t *testing.T) {
	path, s := openPresenceTestStore(t)
	identity, err := StoreIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	here, err := CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}

	if dead, err := OwnerDead(here, here); err != nil || dead {
		t.Fatalf("OwnerDead(live) = (%v, %v), want (false, nil)", dead, err)
	}

	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	deadOwner := *here
	deadOwner.PID = cmd.Process.Pid
	if dead, err := OwnerDead(&deadOwner, here); err != nil || !dead {
		t.Fatalf("OwnerDead(dead) = (%v, %v), want (true, nil)", dead, err)
	}

	reusedOwner := *here
	reusedOwner.Start = here.Start + "-reused"
	if dead, err := OwnerDead(&reusedOwner, here); err != nil || !dead {
		t.Fatalf("OwnerDead(reused) = (%v, %v), want (true, nil)", dead, err)
	}

	zeroPID := *here
	zeroPID.PID = 0
	if dead, err := OwnerDead(&zeroPID, here); err != nil || dead {
		t.Fatalf("OwnerDead(zero PID) = (%v, %v), want (false, nil)", dead, err)
	}

	emptyStart := *here
	emptyStart.Start = ""
	if dead, err := OwnerDead(&emptyStart, here); err != nil || dead {
		t.Fatalf("OwnerDead(empty Start) = (%v, %v), want (false, nil)", dead, err)
	}

	foreignSameBoot := *here
	boot, ns, _ := cutDomain(here.Domain)
	foreignSameBoot.Domain = boot + ":" + ns + "-other"
	if dead, err := OwnerDead(&foreignSameBoot, here); err != nil || dead {
		t.Fatalf("OwnerDead(foreign) = (%v, %v), want (false, nil)", dead, err)
	}

	foreignDiffBoot := *here
	foreignDiffBoot.Domain = "other-boot:" + ns
	foreignUIDRelaunch := *here
	foreignUIDRelaunch.Domain = boot + ":" + ns + "-relaunched"
	foreignUIDRelaunch.UID++
	foreignUIDPresence, err := OpenLoopPresence(identity, foreignUIDRelaunch)
	if err != nil {
		t.Fatal(err)
	}
	if err := foreignUIDPresence.Close(); err != nil {
		t.Fatal(err)
	}
	foreignZeroPID := foreignDiffBoot
	foreignZeroPID.PID = 0

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if SessionOwnerGone(r, path, *here) {
			t.Fatal("SessionOwnerGone(live) = true, want false")
		}
		if !SessionOwnerGone(r, path, deadOwner) {
			t.Fatal("SessionOwnerGone(dead) = false, want true")
		}
		if !SessionOwnerGone(r, path, reusedOwner) {
			t.Fatal("SessionOwnerGone(reused) = false, want true")
		}
		if SessionOwnerGone(r, path, zeroPID) {
			t.Fatal("SessionOwnerGone(zero PID) = true, want false")
		}
		if SessionOwnerGone(r, path, emptyStart) {
			t.Fatal("SessionOwnerGone(empty Start) = true, want false")
		}
		if SessionOwnerGone(r, path, foreignSameBoot) {
			t.Fatal("SessionOwnerGone(foreign same boot without presence file) = true, want false")
		}
		if !SessionOwnerGone(r, path, foreignUIDRelaunch) {
			t.Fatal("SessionOwnerGone(unheld presence after UID-changing relaunch) = false, want true")
		}
		if !SessionOwnerGone(r, path, foreignDiffBoot) {
			t.Fatal("SessionOwnerGone(foreign different boot) = false, want true")
		}
		if SessionOwnerGone(r, path, foreignZeroPID) {
			t.Fatal("SessionOwnerGone(foreign zero PID) = true, want false")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
