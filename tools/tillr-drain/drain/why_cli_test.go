package drain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyUsesPlannerAndWritesNothing(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"), itemRecordRanked("blocked", "in-queue", "b", "ready"), itemRecord("landed", "landed"), itemRecord("closed", "in-queue"), itemRecord("resolved", "resolved-elsewhere"))
	// An item is closed through the lifecycle face, not by applying a record that says so:
	// the store has refused that since closing gained a required reason and author.
	closeFixtureItem(t, path, "closed")
	ref := policy(t, "true")
	// The store's content, not its file: a commit stays in the write-ahead log, so the
	// database file's bytes do not move when a face writes (store.Fingerprint).
	before, err := store.Fingerprint(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T00:00:00Z", "--json")
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Rows) != 2 || answer.Rows[0].ItemID != "ready" || answer.Rows[1].ItemID != "blocked" || answer.Rows[1].Reason != drain.ReasonBlocked || answer.Rows[1].Mover != "drain; ready" {
		t.Fatalf("rows: %+v", answer.Rows)
	}
	total := answer.Summary.Running + answer.Summary.CouldRun
	for _, n := range answer.Summary.Held {
		total += n
	}
	if total != len(answer.Rows) || answer.Summary.LanesOffered != 1 || answer.Summary.LanesBusy != 0 {
		t.Fatalf("summary: %+v", answer.Summary)
	}
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		p, err := readPolicyForWhyTest(ref)
		if err != nil {
			return err
		}
		lanes := []string{"lane-1"}
		envs, err := drain.Plan(r, drain.Pass{Now: "2026-11-16T00:00:00Z", AvailableLanes: &lanes, ItemWorktrees: true, ClassifyUnanchored: true}, p, nil)
		if err != nil {
			return err
		}
		if len(envs) != len(answer.Rows) {
			t.Fatalf("Plan returned %d decisions, want %d (one per open item)", len(envs), len(answer.Rows))
		}
		byItem := make(map[string]drain.Decision, len(envs))
		for _, env := range envs {
			var d drain.Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			byItem[d.ItemID] = d
		}
		for i := range answer.Rows {
			d, ok := byItem[answer.Rows[i].ItemID]
			if !ok {
				t.Fatalf("Plan missing decision for %q", answer.Rows[i].ItemID)
			}
			d.Inputs = nil
			reported := answer.Rows[i].Decision
			reported.Inputs = nil
			if !reflect.DeepEqual(d, reported) {
				t.Errorf("why diverged from Plan: %+v != %+v", reported, d)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Change the planner's hold input, not an explanation rule: no policy now holds readiness.
	code, out = invoke(t, "why", "--store", path, "--lanes", "lane-1", "--json")
	if code != 0 {
		t.Fatalf("why without policy: %d %s", code, out)
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Rows[0].Reason != drain.ReasonNoPolicy {
		t.Fatalf("planner hold did not reach why: %s", out)
	}
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "blocked")
	if code != 0 || !strings.Contains(string(out), "\"decision\"") || strings.Contains(string(out), "\"item_id\": \"ready\"") {
		t.Fatalf("detail: %d %s", code, out)
	}
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "closed")
	if code != 0 || !strings.Contains(string(out), "\"item_id\": \"closed\"") {
		t.Fatalf("named finished detail: %d %s", code, out)
	}
	after, err := store.Fingerprint(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("why wrote the store")
	}
}

func readPolicyForWhyTest(path string) (*drain.Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var p drain.Policy
	err = json.Unmarshal(raw, &p)
	return &p, err
}

func TestWhyNamesQuestionsAndCapacity(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t, "docs/design/open.md")
	path := fixture(t, itemRecordWithDoc("question", "in-queue", "docs/design/open.md"), itemRecordRanked("first", "in-queue", "a"), itemRecordRanked("second", "in-queue", "b"))
	setPlannerDefinition(t, path, questionGatedDefinition(t))
	index := indexStub(t, map[string]any{"path": "docs/design/open.md", "questions": []map[string]any{{"id": "OQ-1", "state": "open"}}})
	code, out := invoke(t, "why", "--store", path, "--root", root, "--questions-cmd", index, "--policy", policy(t, "true"), "--lanes", "lane-1", "--json")
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Rows[1].Reason != drain.ReasonAgentLimit || answer.Rows[1].Mover != "drain; run-first-a1-n1" || answer.Rows[2].Reason != drain.ReasonQuestionOpen || answer.Rows[2].Mover != "owner; answer docs/design/open.md#OQ-1" {
		t.Fatalf("references: %+v", answer.Rows)
	}
	code, out = invoke(t, "why", "missing", "--store", path)
	if code != 2 || !strings.Contains(string(out), `item "missing" is not in the drain's report`) {
		t.Fatalf("missing item: %d %s", code, out)
	}
}

func closeFixtureItem(t *testing.T, path, id string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, id, "not wanted", "owner", time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The why answer names the build that planned it. `tillr-view` runs this face as a separate
// program, and a planner of another vintage than the server reads the same store and
// answers with different rules: the server can only refuse that mismatch if the answer
// says which build it came from (tools/tillr-view/siblings.go).
func TestWhyJSONNamesThePlannersBuild(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"))
	code, out := invoke(t, "why", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	var answer struct {
		Rows  []drain.WhyRow    `json:"rows"`
		Build *drain.BuildStamp `json:"build"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Rows) != 1 {
		t.Fatalf("rows: %s", out)
	}
	if answer.Build == nil || answer.Build.Executable != drainBin(t) || answer.Build.Digest == "" {
		t.Fatalf("the why answer must name its own build (executable %s): %s", drainBin(t), out)
	}
}

// `--questions-index` answers exactly what `--questions-cmd` would, from a document the caller
// already holds: the observatory walks the tree once and hands that walk to every planner it
// asks, so a planner must read it the same way it reads its own command's output — from a
// file or from stdin — and refuse being given both.
func TestWhyReadsAPreloadedQuestionsIndex(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t, "docs/design/open.md")
	path := fixture(t, itemRecordWithDoc("question", "in-queue", "docs/design/open.md"), itemRecordRanked("first", "in-queue", "a"), itemRecordRanked("second", "in-queue", "b"))
	setPlannerDefinition(t, path, questionGatedDefinition(t))
	command := indexStub(t, map[string]any{"path": "docs/design/open.md", "questions": []map[string]any{{"id": "OQ-1", "state": "open"}}})
	file := strings.TrimPrefix(command, "cat ")
	common := []string{"--store", path, "--root", root, "--policy", policy(t, "true"), "--lanes", "lane-1", "--json"}
	_, viaCommand := invoke(t, append([]string{"why", "--questions-cmd", command}, common...)...)
	code, viaFile := invoke(t, append([]string{"why", "--questions-index", file}, common...)...)
	if code != 0 {
		t.Fatalf("why --questions-index: %d %s", code, viaFile)
	}
	rows := func(raw []byte) []drain.WhyRow {
		var answer drain.WhyAnswer
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		return answer.Rows
	}
	if got, want := rows(viaFile), rows(viaCommand); len(got) != len(want) || got[2].Reason != drain.ReasonQuestionOpen || got[2].Mover != "owner; answer docs/design/open.md#OQ-1" {
		t.Fatalf("preloaded index rows %+v, command rows %+v", got, want)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(drainBin(t), append([]string{"why", "--questions-index", "-"}, common...)...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state"))
	cmd.Stdin = bytes.NewReader(raw)
	viaStdin, err := cmd.Output()
	if err != nil {
		t.Fatalf("why --questions-index -: %v %s", err, viaStdin)
	}
	if got := rows(viaStdin); got[2].Mover != "owner; answer docs/design/open.md#OQ-1" {
		t.Fatalf("stdin index rows %+v", got)
	}
	code, out := invoke(t, append([]string{"why", "--questions-index", file, "--questions-cmd", command}, common...)...)
	if code != 2 || !strings.Contains(string(out), "not both") {
		t.Fatalf("both flags: %d %s", code, out)
	}
	// A document that is not an index is the same `questions-unknown` hold a failing command
	// produces, never "no questions".
	bad := filepath.Join(scratch(t, "bad-index"), "index.json")
	if err := os.WriteFile(bad, []byte(`{"index":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = invoke(t, append([]string{"why", "--questions-index", bad}, common...)...)
	if code != 0 {
		t.Fatalf("bad index: %d %s", code, out)
	}
	if got := rows(out); got[2].Reason == drain.ReasonQuestionOpen || got[2].Reason == "" {
		t.Fatalf("an unreadable index answered %+v", got[2])
	}
}

func TestWhyDefaultsToLiveLoopLanesAndReportsLaneSet(t *testing.T) {
	t.Parallel()
	path := fixture(t,
		itemRecordRanked("first", "in-queue", "a"),
		itemRecordRanked("second", "in-queue", "b"),
		itemRecordRanked("third", "in-queue", "c"),
	)
	ref := policy(t, "true")

	// Seed the store with 4 historical lanes and a live loop session that only offers
	// lane-1 and express-1.
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	statRaw, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	rp := strings.LastIndexByte(string(statRaw), ')')
	fields := strings.Fields(string(statRaw)[rp+1:])
	owner := drain.LoopOwner{
		PID:    os.Getpid(),
		Start:  fields[19],
		Domain: strings.TrimSpace(string(boot)) + ":" + ns,
		UID:    uint32(os.Geteuid()),
	}
	ownerRaw, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	lanesRaw, err := json.Marshal([]string{"lane-1", "express-1"})
	if err != nil {
		t.Fatal(err)
	}
	prioJSON, err := json.Marshal(drain.ProcessPrioritySummary{
		Mechanism:         "nice",
		UnavailableReason: "/sys/fs/cgroup: read-only file system",
		Classes:           map[string]int{"repair": 0, "proof": 5, "gate": 10, "worker": 15},
	})
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"lane-1", "lane-2", "lane-3", "express-1"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES (?, 'idle') ON CONFLICT(lane_id) DO NOTHING`, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, lanes, process_priority) VALUES ('live-1', 1, ?, ?, ?, ?, ?)`,
			time.Now().UnixMilli(), future, string(ownerRaw), string(lanesRaw), string(prioJSON))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Without --lanes, why defaults to the live loop's lane set (lane-1, express-1).
	// Ordinary items only take ordinary lanes, so second and third are no-lane behind lane-1.
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--json")
	if code != 0 {
		t.Fatalf("why json: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(answer.Lanes, []string{"lane-1", "express-1"}) || answer.LanesSource != "live loop" {
		t.Fatalf("lanes=%v source=%q, want [lane-1 express-1] live loop", answer.Lanes, answer.LanesSource)
	}
	if answer.Summary.LanesOffered != 2 || answer.Rows[0].Reason != drain.ReasonReady || answer.Rows[1].Reason != drain.ReasonAgentLimit || answer.Rows[1].Mover != "drain; run-first-a1-n1" {
		t.Fatalf("unexpected plan with live loop lanes: summary=%+v rows=%+v", answer.Summary, answer.Rows)
	}
	if answer.ProcessPriority == nil || answer.ProcessPriority.Mechanism != "nice" || answer.ProcessPriority.Classes["worker"] != 15 {
		t.Fatalf("process_priority = %+v, want nice with worker=15", answer.ProcessPriority)
	}

	// Text output also states which lane set and priority policy were used.
	code, out = invoke(t, "why", "--store", path, "--policy", ref)
	if code != 0 {
		t.Fatalf("why text: %d %s", code, out)
	}
	if !strings.Contains(string(out), "lanes (live loop): lane-1, express-1\n") {
		t.Fatalf("text output did not name live loop lane set:\n%s", out)
	}
	if !strings.Contains(string(out), "priority: nice (repair=0 proof=5 gate=10 worker=15; cgroup unavailable: /sys/fs/cgroup: read-only file system)\n") {
		t.Fatalf("text output did not include live loop priority line:\n%s", out)
	}

	// Explicit --lanes overrides the live loop's lane set and says so.
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why --lanes: %d %s", code, out)
	}
	if !strings.Contains(string(out), "lanes (flag): lane-1, lane-2\n") {
		t.Fatalf("text output did not name flag lane set:\n%s", out)
	}

	// Once the loop session ends, why falls back to all store lanes.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = 'live-1'`, time.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--json")
	if code != 0 {
		t.Fatalf("why after end: %d %s", code, out)
	}
	var endedAnswer drain.WhyAnswer
	if err := json.Unmarshal(out, &endedAnswer); err != nil {
		t.Fatal(err)
	}
	if endedAnswer.LanesSource != "store" || endedAnswer.Summary.LanesOffered != 4 {
		t.Fatalf("after loop ended: source=%q offered=%d, want store / 4", endedAnswer.LanesSource, endedAnswer.Summary.LanesOffered)
	}
	if endedAnswer.ProcessPriority != nil {
		t.Fatalf("after loop ended: process_priority = %+v, want omitted", endedAnswer.ProcessPriority)
	}
}

func TestWhyReusesFreshSavedQuestionsIndex(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t, "docs/design/open.md")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("add", ".")
	git("commit", "-m", "initial")
	sha1 := git("rev-parse", "main")

	path := fixture(t, itemRecordWithDoc("question", "in-queue", "docs/design/open.md"))
	setPlannerDefinition(t, path, questionGatedDefinition(t))
	ref := policy(t, "true")

	// Save a valid question index for sha1, as the loop does.
	rawIndex := []byte(`{"index":{"documents":[{"path":"docs/design/open.md","questions":[{"id":"OQ-1","state":"open"}]}]}}`)
	if err := drain.SaveQuestionsIndex(root, sha1, nil, rawIndex); err != nil {
		t.Fatalf("SaveQuestionsIndex: %v", err)
	}

	// Without --questions-cmd or --questions-index, why reuses the saved index when main == sha1.
	code, out := invoke(t, "why", "--store", path, "--root", root, "--policy", ref, "--lanes", "lane-1", "--json")
	if code != 0 {
		t.Fatalf("why with fresh saved index: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Rows) != 1 || answer.Rows[0].Reason != drain.ReasonQuestionOpen || answer.Rows[0].Mover != "owner; answer docs/design/open.md#OQ-1" {
		t.Fatalf("did not reuse fresh saved index: %+v", answer.Rows)
	}

	// Explicit --questions-cmd overrides the saved index.
	emptyCmd := indexStub(t)
	code, out = invoke(t, "why", "--store", path, "--root", root, "--policy", ref, "--lanes", "lane-1", "--questions-cmd", emptyCmd, "--json")
	if code != 0 {
		t.Fatalf("why with explicit --questions-cmd: %d %s", code, out)
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Rows[0].Reason != drain.ReasonReady {
		t.Fatalf("explicit --questions-cmd did not override saved index: %+v", answer.Rows)
	}

	// Advancing main makes the sha1 saved index stale, so LoadSavedQuestionsIndex rejects it.
	if err := os.WriteFile(filepath.Join(root, "docs/design/open.md"), []byte("# updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "advance trunk")
	sha2 := git("rev-parse", "main")
	if _, ok := drain.LoadSavedQuestionsIndex(root, sha2, nil, false); ok {
		t.Fatal("stale saved index was accepted for advanced trunk")
	}
}

func TestWhyIgnoresStaleSavedQuestionsIndex(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t, "docs/design/open.md")
	if err := os.WriteFile(filepath.Join(root, ".vantage.toml"), []byte("[planning.stages]\nDESIGN = \"design\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/open.md"), []byte("---\ntitle: Open\nstage: DESIGN\n---\n# Open\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/uncovered.md"), []byte("---\ntitle: Uncovered\nstage: DESIGN\n---\n# Uncovered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/roadmap.md"), []byte("# Roadmap\n\n- [Open](design/open.md)\n- [Uncovered](design/uncovered.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("add", ".")
	git("commit", "-m", "initial")
	sha1 := git("rev-parse", "main")

	path := fixture(t, itemRecordWithDoc("question", "in-queue", "docs/design/open.md"), itemRecordRanked("ready", "in-queue", "a"))
	setPlannerDefinition(t, path, questionGatedDefinition(t))
	ref := policy(t, "true")

	rawIndex := []byte(`{"index":{"documents":[{"path":"docs/design/open.md","questions":[{"id":"OQ-1","state":"open"}]}]}}`)
	if err := drain.SaveQuestionsIndex(root, sha1, nil, rawIndex); err != nil {
		t.Fatalf("SaveQuestionsIndex: %v", err)
	}

	// Advance main without changing the question-bearing document.
	if err := os.WriteFile(filepath.Join(root, "unrelated.md"), []byte("# Unrelated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "advance trunk")

	// Guard against any index subprocess being started by placing a trap `uvx` first on PATH.
	trapDir := scratch(t, "trap-bin")
	marker := filepath.Join(trapDir, "uvx-started")
	trap := filepath.Join(trapDir, "uvx")
	if err := os.WriteFile(trap, []byte("#!/bin/sh\ntouch "+marker+"\necho 'unexpected index subprocess' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runWhy := func(args ...string) (int, []byte) {
		t.Helper()
		cmd := exec.Command(drainBin(t), args...)
		cmd.Env = append(os.Environ(),
			"BOARD_DB=",
			"XDG_STATE_HOME="+scratch(t, "state"),
			"PATH="+trapDir+":"+os.Getenv("PATH"),
		)
		out, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), out
		}
		if err != nil {
			t.Fatalf("running %v failed: %v", args, err)
		}
		return 0, out
	}

	code, out := runWhy("why", "--store", path, "--root", root, "--policy", ref, "--lanes", "lane-1,lane-2", "--json")
	if code != 0 {
		t.Fatalf("why json with stale saved index: exit %d: %s", code, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("why started an index subprocess (%v)", err)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if len(answer.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %+v", answer.Rows)
	}
	if answer.Rows[0].Reason != drain.ReasonReady || answer.Rows[1].ItemID != "question" || answer.Rows[1].Reason != drain.ReasonReady {
		t.Fatalf("stale index should not hold the item: %+v", answer.Rows)
	}
	if answer.QuestionsIndex != nil || answer.QuestionsIndexLine != "" {
		t.Fatalf("unexpected status for an unused index: %+v %q", answer.QuestionsIndex, answer.QuestionsIndexLine)
	}

	code, textOut := runWhy("why", "--store", path, "--root", root, "--policy", ref, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why text with stale saved index: exit %d: %s", code, textOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("why text started an index subprocess (%v)", err)
	}
	text := string(textOut)
	if strings.Contains(text, sha1) || strings.Contains(text, "OQ-1") {
		t.Fatalf("text output included stale index data:\n%s", text)
	}

	code, detailOut := runWhy("why", "--store", path, "--root", root, "--policy", ref, "--lanes", "lane-1,lane-2", "question")
	if code != 0 {
		t.Fatalf("why detail text with stale saved index: exit %d: %s", code, detailOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("why detail text started an index subprocess (%v)", err)
	}
	if strings.Contains(string(detailOut), sha1) || strings.Contains(string(detailOut), "OQ-1") {
		t.Fatalf("detail output included stale index data:\n%s", detailOut)
	}
}

func TestWhyCLIPrintsRunAndRetryCommandOnRunLinkMissing(t *testing.T) {
	t.Parallel()
	runEnv := envelope("run.record", "run-rec-1", map[string]any{
		"run_id":        "run-item_041-a1-n1",
		"item_id":       "item_041",
		"lane_id":       "lane-1",
		"backend":       "fixture",
		"state":         "exited",
		"exit_code":     0,
		"end_cause":     "normal-exit",
		"started_at":    "2026-11-16T00:00:00Z",
		"finished_at":   "2026-11-16T00:01:00Z",
		"artifact_refs": []any{},
	})
	path := fixture(t, itemRecord("item_041", "in-queue"), runEnv)
	ref := policy(t, "true")
	wantCmd := "tillr drain retry --item item_041 --run run-item_041-a1-n1 --by <who> --why <reason>"
	wantRowCmd := "tillr drain retry --item item_041 --run run-item_041-a1-n1"

	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T01:00:00Z")
	if code != 0 {
		t.Fatalf("why table: %d %s", code, out)
	}
	table := string(out)
	if strings.Contains(table, "cause not recorded") || !strings.Contains(table, "run-item_041-a1-n1") || !strings.Contains(table, wantRowCmd) {
		t.Fatalf("why table output missing run or command:\n%s", table)
	}
	if !strings.Contains(table, "retry template: tillr drain retry --item <item> --run <run> --by <who> --why <reason>") {
		t.Fatalf("why table output missing the shared retry template line:\n%s", table)
	}

	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T01:00:00Z", "item_041")
	if code != 0 {
		t.Fatalf("why item detail: %d %s", code, out)
	}
	detail := string(out)
	if strings.Contains(detail, "cause not recorded") || !strings.Contains(detail, "run-item_041-a1-n1") || !strings.Contains(detail, wantCmd) {
		t.Fatalf("why item detail missing run or command:\n%s", detail)
	}
}

func TestWhyJSONAndTableCarryRequestTitleAndFiler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := fixture(t, itemRecordRanked("doc-item", "in-queue", "002"))
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	var reqID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Include title and filer on why rows."),
			Title:       "Add title and filer to why",
			Destination: item.Destination{To: "last"},
			FiledBy:     "tillr-triage",
			At:          time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC),
			By:          "tillr-triage",
			Via:         "cli",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		reqID = payload.ItemID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	ref := policy(t, "true")
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-27T08:05:00Z", "--json")
	if code != 0 {
		t.Fatalf("why --json: %d %s", code, out)
	}
	var raw struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatalf("unmarshal raw why: %v\n%s", err, out)
	}
	byID := map[string]map[string]any{}
	for _, r := range raw.Rows {
		id, _ := r["item_id"].(string)
		byID[id] = r
	}
	reqRow, ok := byID[reqID]
	if !ok {
		t.Fatalf("missing filed request %q in rows: %+v", reqID, raw.Rows)
	}
	if reqRow["title"] != "Add title and filer to why" {
		t.Errorf("request title = %v, want %q", reqRow["title"], "Add title and filer to why")
	}
	if reqRow["filed_by"] != "tillr-triage" {
		t.Errorf("request filed_by = %v, want %q", reqRow["filed_by"], "tillr-triage")
	}

	docRow, ok := byID["doc-item"]
	if !ok {
		t.Fatalf("missing doc-item in rows: %+v", raw.Rows)
	}
	if docRow["title"] != "the item doc-item" {
		t.Errorf("doc-item title = %v, want %q", docRow["title"], "the item doc-item")
	}
	if fb, hasFB := docRow["filed_by"]; hasFB && fb != "" {
		t.Errorf("doc-item with no recorded filer had filed_by=%v, want omitted or empty", fb)
	}

	code, tableOut := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-27T08:05:00Z")
	if code != 0 {
		t.Fatalf("why table: %d %s", code, tableOut)
	}
	table := string(tableOut)
	if !strings.Contains(table, reqID+" (Add title and filer to why)") {
		t.Errorf("human-readable table missing request title beside item id:\n%s", table)
	}
	if !strings.Contains(table, "doc-item (the item doc-item)") {
		t.Errorf("human-readable table missing doc-item title beside item id:\n%s", table)
	}
}

func TestDrainFacesRefuseOlderSchemaVersionWithBothVersions(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("item-a", "in-queue"))
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM schema_migrations`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (1, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	ref := policy(t, "true")
	tickFile := filepath.Join(t.TempDir(), "tick.json")
	passJSON := `{"record_version":1,"kind":"drain.pass","id":"pass-1","producer":{"system":"tillr","utility":"tillr-drain","version":"1"},"created_at":"2026-12-01T00:00:00Z","payload":{"now":"2026-12-01T00:00:00Z","available_lanes":["lane-1"],"policy_ref":` + func() string { b, _ := json.Marshal(ref); return string(b) }() + `}}`
	if err := os.WriteFile(tickFile, []byte(passJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "decisions.json")

	want := fmt.Sprintf("schema version 1 is older than binary schema version %d", store.SchemaVersion)
	for _, args := range [][]string{
		{"why", "--store", path, "--policy", ref, "--lanes", "lane-1"},
		{"workers", "--store", path},
		{"plan", "--store", path, "--input", tickFile, "--output", outFile},
	} {
		code, out := invoke(t, args...)
		if code == 0 {
			t.Fatalf("%v succeeded on schema version 1, want refusal", args)
		}
		if !strings.Contains(string(out), want) {
			t.Fatalf("%v output %q does not contain %q", args, string(out), want)
		}
	}
}

func TestWhySurfacesBindingCapReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := fixture(t, itemRecordSeated("first", "in-queue", "build"), itemRecordSeated("second", "in-queue", "build"))
	ref := policyDoc(t, map[string]any{
		"default_backend": "fixture",
		"preference":      []string{"fixture"},
		"max_failovers":   1,
		"seats":           map[string]any{"build": "fixture"},
		"backends": map[string]any{
			"fixture": map[string]any{
				"adapter":         "true",
				"model":           "fixture-model",
				"effort":          "low",
				"timeout_seconds": 60,
			},
		},
	})

	// Set backend_caps["fixture"] = 1 while offering 2 lanes so the binding cap is the backend cap, not the pool cap.
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.BackendCaps, map[string]any{"fixture": 1}, "owner", time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why text (backend cap): %d %s", code, out)
	}
	if !strings.Contains(string(out), "backend cap fixture (1/1)") {
		t.Fatalf("why text output missing binding backend cap:\n%s", out)
	}

	// Switch to seat_caps["classify"] = 1 (clearing the backend cap to null): single-worker@v1 starts on the classify seat.
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.BackendCaps, map[string]any{"fixture": nil}, "owner", time.Date(2026, 12, 8, 12, 1, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.SeatCaps, map[string]any{"classify": 1}, "owner", time.Date(2026, 12, 8, 12, 1, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why text (seat cap): %d %s", code, out)
	}
	if !strings.Contains(string(out), "seat cap classify (1/1)") {
		t.Fatalf("why text output missing binding seat cap:\n%s", out)
	}

	// Clear the seat cap (stored null: no cap) and offer 1 lane so the binding cap is the ordinary pool cap.
	if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.SeatCaps, map[string]any{"classify": nil}, "owner", time.Date(2026, 12, 8, 12, 2, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	code, out = invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why text (pool cap): %d %s", code, out)
	}
	if !strings.Contains(string(out), "ordinary pool cap (1/1)") {
		t.Fatalf("why text output missing binding ordinary pool cap:\n%s", out)
	}
}

func TestWhySurfacesAIMDEffectiveLaneCapAndState(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecord("queued", "in-queue"))
	ref := policy(t, "true")
	sum := capacity.Summary{
		LaneCap:        2,
		ActiveOrdinary: 1,
		AIMDState:      "congested",
	}
	if _, err := capacity.RecordIfChanged(context.Background(), path, sum, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	code, out := invoke(t, "why", "--store", path, "--policy", ref, "--lanes", "lane-1,lane-2,lane-3,lane-4,lane-5", "--json")
	if code != 0 {
		t.Fatalf("why --json failed: %d %s", code, out)
	}
	var answer drain.WhyAnswer
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Summary.EffectiveLaneCap != 2 || answer.Summary.AIMDState != "congested" {
		t.Fatalf("summary = %+v, want EffectiveLaneCap=2 AIMDState=congested", answer.Summary)
	}
	if !strings.Contains(answer.Summary.String(), "aimd cap 2 (congested)") {
		t.Fatalf("summary.String() = %q, want aimd cap 2 (congested)", answer.Summary.String())
	}
}
