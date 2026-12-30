package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func insertOpenTestFixItem(t *testing.T, s *store.Store, id, title, state, words string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO items(item_id, title, state, rank, updated_at) VALUES(?, ?, 'in-queue', 'a', 1000)`,
			id, title,
		); err != nil {
			return err
		}
		if state != StateInQueue {
			if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES('item.add', 1000, 'item', ?, json_object('state', ?))`,
			id, state,
		); err != nil {
			return err
		}
		if words != "" {
			if _, err := tx.Exec(
				`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES(?, ?, ?, ?)`,
				id, "hash-"+id, []byte(words), "input-"+id,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func readLinkedFailures(t *testing.T, s *store.Store) []struct {
	ObjectType string
	ObjectID   string
	Payload    trunkFailureLinked
} {
	t.Helper()
	var out []struct {
		ObjectType string
		ObjectID   string
		Payload    trunkFailureLinked
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT COALESCE(object_type, ''), COALESCE(object_id, ''), payload FROM events WHERE kind = ? ORDER BY seq`, TrunkFailureLinkedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var objType, objID, raw string
			if err := rows.Scan(&objType, &objID, &raw); err != nil {
				return err
			}
			var p trunkFailureLinked
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			out = append(out, struct {
				ObjectType string
				ObjectID   string
				Payload    trunkFailureLinked
			}{ObjectType: objType, ObjectID: objID, Payload: p})
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func readFixerItems(t *testing.T, s *store.Store) []string {
	t.Helper()
	var ids []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id LIKE 'fixer-main-%' ORDER BY item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestHeavyProofLinksMatchingOpenItemInsteadOfFilingFixer(t *testing.T) {
	const goCheckID = goTestPrefix + "tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestOneAppliedPassSharesItsGenerationAcrossRequests"

	t.Run("matching open item by Go test name in request words files no fixer and records link", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		if err := os.MkdirAll(filepath.Join(root, "tools/tillr-drain/drain"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(root, "tools/tillr-drain/drain/trigger.go"), "package drain\n")
		runGit(t, root, "add", "tools/tillr-drain/drain/trigger.go")
		runGit(t, root, "commit", "-qm", "tip")
		tip := heavyGit(t, root, "rev-parse", TrunkRef)
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s,
			"item-request-2eb7c49739",
			"Make the one-pass-one-generation drain test pass under load, at its cause",
			StateInQueue,
			"TestOneAppliedPassSharesItsGenerationAcrossRequests fails under load in trigger_test.go; fix the race at its cause.\n",
		)
		// Failing at both base and tip means no single red commit can be established.
		steps := heavyTestSteps{judge: func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: goCheckID, Result: "fail", Detail: "one pass allocated multiple generations"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: log},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		if fixers := readFixerItems(t, s); len(fixers) != 0 {
			t.Fatalf("fixers=%v, want none; log=%s", fixers, log.String())
		}
		links := readLinkedFailures(t, s)
		if len(links) != 1 {
			t.Fatalf("links=%+v, want 1", links)
		}
		got := links[0]
		if got.ObjectType != "item" || got.ObjectID != "item-request-2eb7c49739" ||
			got.Payload.ItemID != "item-request-2eb7c49739" ||
			got.Payload.RedSHA != tip ||
			got.Payload.CheckID != goCheckID ||
			got.Payload.MatchedName != "TestOneAppliedPassSharesItsGenerationAcrossRequests" {
			t.Fatalf("unexpected link record: %+v", got)
		}
		if !strings.Contains(log.String(), "linked to open item item-request-2eb7c49739") {
			t.Fatalf("expected link report in log, got %q", log.String())
		}
	})

	t.Run("explicit fixer link in open item files no fixer and records link", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s, "flaky-lint-check", "Repair lint-check on main", StateInQueue, "")
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "lint-check", Result: "fail", Detail: "lint failed"}}, nil
		}}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		if fixers := readFixerItems(t, s); len(fixers) != 0 {
			t.Fatalf("fixers=%v, want none", fixers)
		}
		links := readLinkedFailures(t, s)
		if len(links) != 1 || links[0].ObjectID != "flaky-lint-check" || links[0].Payload.MatchedName != "lint-check" {
			t.Fatalf("links=%+v, want 1 link to flaky-lint-check", links)
		}
	})

	t.Run("broad check id mention in unrelated open item still files fixer", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s,
			"item-fast-gate-same-tool-proof-misses-fgm2",
			"Fix fast-gate same-tool proof misses for go-test-tillr-drain",
			StateInQueue,
			"Fix fast-gate proof misses; verify go-test-tillr-drain passes.\n",
		)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'c1', 'go-test-tillr-drain passes after the fast-gate fix', 'not-done')`,
				"item-fast-gate-same-tool-proof-misses-fgm2",
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "go-test-tillr-drain", Result: "fail", Detail: "suite failed"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: log},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		fixers := readFixerItems(t, s)
		if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
			t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(tip))
		}
		if links := readLinkedFailures(t, s); len(links) != 0 {
			t.Fatalf("links=%+v, want none", links)
		}
		if strings.Contains(log.String(), "no fixer filed") {
			t.Fatalf("unexpected suppression log: %s", log.String())
		}
	})

	t.Run("no matching open item still files fixer", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		// A closed item that fixes the test must not suppress a new fixer.
		insertOpenTestFixItem(t, s, "item-request-closed", "Fix TestOneAppliedPassSharesItsGenerationAcrossRequests", "closed", "")
		// An open item that only mentions the test incidentally in an incident report must not match.
		insertOpenTestFixItem(t, s, "item-request-incidental", "Document drain alerts", StateInQueue,
			"What happened: the proof failed TestOneAppliedPassSharesItsGenerationAcrossRequests.\n")

		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: goCheckID, Result: "fail", Detail: "one pass allocated multiple generations"}}, nil
		}}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		fixers := readFixerItems(t, s)
		if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
			t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(tip))
		}
		if links := readLinkedFailures(t, s); len(links) != 0 {
			t.Fatalf("links=%+v, want none", links)
		}
	})
}

func TestHeavyProofLinksMatchingCheckAndFilesFixerForUnmatchedCheck(t *testing.T) {
	const goCheckID = goTestPrefix + "tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestOneAppliedPassSharesItsGenerationAcrossRequests"

	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	if err := os.MkdirAll(filepath.Join(root, "tools/tillr-drain/drain"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "tools/tillr-drain/drain/trigger.go"), "package drain\n")
	runGit(t, root, "add", "tools/tillr-drain/drain/trigger.go")
	runGit(t, root, "commit", "-qm", "tip")
	tip := heavyGit(t, root, "rev-parse", TrunkRef)
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
	}); err != nil {
		t.Fatal(err)
	}
	insertOpenTestFixItem(t, s,
		"item-request-2eb7c49739",
		"Make the one-pass-one-generation drain test pass under load, at its cause",
		StateInQueue,
		"TestOneAppliedPassSharesItsGenerationAcrossRequests fails under load.\n",
	)

	steps := heavyTestSteps{judge: func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
		switch only {
		case goCheckID:
			return []HeavyCheck{{CheckID: goCheckID, Result: "fail", Detail: "flake"}}, nil
		case "unit-other":
			return []HeavyCheck{{CheckID: "unit-other", Result: "fail", Detail: "broken"}}, nil
		default:
			return []HeavyCheck{
				{CheckID: goCheckID, Result: "fail", Detail: "flake"},
				{CheckID: "unit-other", Result: "fail", Detail: "broken"},
			}, nil
		}
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	links := readLinkedFailures(t, s)
	if len(links) != 1 || links[0].ObjectID != "item-request-2eb7c49739" || links[0].Payload.CheckID != goCheckID {
		t.Fatalf("links=%+v, want 1 link for %s", links, goCheckID)
	}
	fixers := readFixerItems(t, s)
	if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
		t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(tip))
	}
	var criteria string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'trunk-green'`, TrunkFixerID(tip)).Scan(&criteria)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(criteria, "unit-other") || strings.Contains(criteria, "TestOneAppliedPassSharesItsGenerationAcrossRequests") {
		t.Fatalf("fixer criteria=%q, want only unit-other", criteria)
	}
}

func TestHeavyProofSingleRedCommitLinksOpenItemInsteadOfFilingFixer(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	red := heavyCommit(t, root, "bad")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "fixture", "fixture-run", red, 0)
	}); err != nil {
		t.Fatal(err)
	}
	insertOpenTestFixItem(t, s, "item-request-unit", "Fix TestUnitPass on main", StateInQueue, "Fix TestUnitPass.\n")
	logUnit := filepath.Join(scratchUnderDurable(t), "unit.log")
	if err := os.WriteFile(logUnit, []byte("--- FAIL: TestUnitPass (0.01s)\n    unit_test.go:12: failed\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	steps := heavyTestSteps{judge: func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
		value, err := os.ReadFile(filepath.Join(dir, "value"))
		result := "pass"
		if string(value) != "good" {
			result = "fail"
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Reads: []string{"value"}, LogPath: logUnit}}, err
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, red); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	if fixers := readFixerItems(t, s); len(fixers) != 0 {
		t.Fatalf("fixers=%v, want none", fixers)
	}
	links := readLinkedFailures(t, s)
	if len(links) != 1 || links[0].ObjectID != "item-request-unit" || links[0].Payload.RedSHA != red || links[0].Payload.CheckID != "unit" || links[0].Payload.MatchedName != "TestUnitPass" {
		t.Fatalf("links=%+v, want 1 link to item-request-unit at %s", links, shortSHA(red))
	}
}

func TestHeavyProofCoalescesTwoChecksWithSameFailingTestAndFailureLine(t *testing.T) {
	const (
		checkAlpha  = "go-test:tools/tillr-gate:.:TestAlpha"
		checkBeta   = "go-test:tools/tillr-gate:.:TestBeta"
		failureLine = "tree_checks_test.go:456: go-test-tillr-cli.json: missing Go dependencies in reads"
	)
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	first := heavyCommit(t, root, "first")
	second := heavyCommit(t, root, "second")

	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, "item-1", "run-1", first, 0); err != nil {
			return err
		}
		return recordFixtureLanding(tx, "item-2", "run-2", second, 0)
	}); err != nil {
		t.Fatal(err)
	}

	logDir := scratchUnderDurable(t)
	logAlpha := filepath.Join(logDir, "alpha.log")
	logBeta := filepath.Join(logDir, "beta.log")
	if err := os.WriteFile(logAlpha, []byte("--- FAIL: TestAlpha (0.01s)\n    "+failureLine+"\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logBeta, []byte("--- FAIL: TestBeta (0.01s)\n    "+failureLine+"\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// checkAlpha turns red at first; checkBeta turns red at second.
	steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		value, err := os.ReadFile(filepath.Join(dir, "value"))
		if err != nil {
			return nil, err
		}
		v := string(value)
		alphaRes, betaRes := "pass", "pass"
		if v == "first" || v == "second" {
			alphaRes = "fail"
		}
		if v == "second" {
			betaRes = "fail"
		}
		switch only {
		case checkAlpha:
			return []HeavyCheck{{CheckID: checkAlpha, Result: alphaRes, Reads: []string{"value"}, LogPath: logAlpha}}, nil
		case checkBeta:
			return []HeavyCheck{{CheckID: checkBeta, Result: betaRes, Reads: []string{"value"}, LogPath: logBeta}}, nil
		default:
			return []HeavyCheck{
				{CheckID: checkAlpha, Result: alphaRes, Reads: []string{"value"}, LogPath: logAlpha},
				{CheckID: checkBeta, Result: betaRes, Reads: []string{"value"}, LogPath: logBeta},
			}, nil
		}
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, second); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	fixers := readFixerItems(t, s)
	wantFixers := []string{TrunkFixerID(second)}
	if !slices.Equal(fixers, wantFixers) {
		t.Fatalf("fixers=%v, want %v", fixers, wantFixers)
	}
	readCriteria := func(id string) string {
		var criteria string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT text FROM item_criteria WHERE item_id = ? AND criterion_id = 'trunk-green'`, id).Scan(&criteria)
		}); err != nil {
			t.Fatal(err)
		}
		return criteria
	}
	if c := readCriteria(TrunkFixerID(second)); !strings.Contains(c, checkAlpha) || !strings.Contains(c, checkBeta) {
		t.Fatalf("tip fixer criteria=%q, want %s and %s", c, checkAlpha, checkBeta)
	}
}

func TestHeavyProofAttributedChecksLinkWhenFirstOpenItemFixesFailingTest(t *testing.T) {
	const (
		testName    = "TestTreeDeclarationReadingGoModuleReadsInRepoDependencies"
		failureLine = "tree_checks_test.go:456: go-test-tillr-cli.json: missing Go dependencies in reads"
	)
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	first := heavyCommit(t, root, "first")
	second := heavyCommit(t, root, "second")

	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, "item-1", "run-1", first, 0); err != nil {
			return err
		}
		return recordFixtureLanding(tx, "item-2", "run-2", second, 0)
	}); err != nil {
		t.Fatal(err)
	}
	insertOpenTestFixItem(t, s,
		"item-request-tree-deps",
		"Fix "+testName,
		StateInQueue,
		"Fix "+testName+" failing with missing Go dependencies in reads.\n",
	)

	logDir := scratchUnderDurable(t)
	logGate := filepath.Join(logDir, "go-test-gate.log")
	logTree := filepath.Join(logDir, "tree-checks-test.log")
	body := "--- FAIL: " + testName + " (0.01s)\n    " + failureLine + "\nFAIL\n"
	if err := os.WriteFile(logGate, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logTree, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		value, err := os.ReadFile(filepath.Join(dir, "value"))
		if err != nil {
			return nil, err
		}
		v := string(value)
		gateRes, treeRes := "pass", "pass"
		if v == "first" || v == "second" {
			gateRes = "fail"
		}
		if v == "second" {
			treeRes = "fail"
		}
		switch only {
		case "go-test-gate":
			return []HeavyCheck{{CheckID: "go-test-gate", Result: gateRes, Reads: []string{"value"}, LogPath: logGate}}, nil
		case "tree-checks-test":
			return []HeavyCheck{{CheckID: "tree-checks-test", Result: treeRes, Reads: []string{"value"}, LogPath: logTree}}, nil
		default:
			return []HeavyCheck{
				{CheckID: "go-test-gate", Result: gateRes, Reads: []string{"value"}, LogPath: logGate},
				{CheckID: "tree-checks-test", Result: treeRes, Reads: []string{"value"}, LogPath: logTree},
			}, nil
		}
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, second); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	if fixers := readFixerItems(t, s); len(fixers) != 0 {
		t.Fatalf("fixers=%v, want none", fixers)
	}
	links := readLinkedFailures(t, s)
	if len(links) != 2 {
		t.Fatalf("links=%+v, want 2 links (go-test-gate and tree-checks-test)", links)
	}
	for _, link := range links {
		if link.ObjectID != "item-request-tree-deps" || link.Payload.MatchedName != testName {
			t.Fatalf("unexpected link=%+v", link)
		}
	}
}

func TestHeavyProofAttributedChecksFileFixerWhenMatchingItemNotFirstInQueue(t *testing.T) {
	const (
		testName    = "TestTreeDeclarationReadingGoModuleReadsInRepoDependencies"
		failureLine = "tree_checks_test.go:456: go-test-tillr-cli.json: missing Go dependencies in reads"
	)
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	red := heavyCommit(t, root, "red")

	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-1", "run-1", red, 0)
	}); err != nil {
		t.Fatal(err)
	}
	// Put an unrelated item first in queue (rank 'a') and the matching fix item second (rank 'b').
	insertOpenTestFixItem(t, s, "item-request-first", "Unrelated work", StateInQueue, "Unrelated.\n")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, rank, updated_at) VALUES(?, ?, ?, 'b', 1000)`,
			"item-request-tree-deps", "Fix "+testName, StateInQueue); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	logGate := filepath.Join(scratchUnderDurable(t), "go-test-gate.log")
	if err := os.WriteFile(logGate, []byte("--- FAIL: "+testName+" (0.01s)\n    "+failureLine+"\nFAIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := heavyTestSteps{judge: func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
		value, err := os.ReadFile(filepath.Join(dir, "value"))
		res := "pass"
		if string(value) != "good" {
			res = "fail"
		}
		return []HeavyCheck{{CheckID: "go-test-gate", Result: res, Reads: []string{"value"}, LogPath: logGate}}, err
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, red); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()

	if fixers := readFixerItems(t, s); len(fixers) != 1 || fixers[0] != TrunkFixerID(red) {
		t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(red))
	}
	if links := readLinkedFailures(t, s); len(links) != 0 {
		t.Fatalf("links=%+v, want none", links)
	}
}

func TestHeavyProofHeldOrBlockedMatchingItemFilesFixerAndLogsWhy(t *testing.T) {
	t.Run("held on conflict waiting on owner files fixer and logs why link did not count", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s, "flaky-go-test-tillr-drain", "Repair go-test-tillr-drain on main", StateInQueue, "Repair go-test-tillr-drain.\n")
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return item.RecordConflict(tx, item.Conflict{
				ConflictID: "conflict-owner-1",
				ItemID:     "flaky-go-test-tillr-drain",
				RunID:      "run-flaky-go-test-tillr-drain-a1",
				BodyRef:    "docs/work.md#work",
				Text:       "needs owner decision",
				Status:     "raised",
				WaitingOn:  "owner",
			}, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "go-test-tillr-drain", Result: "fail", Detail: "suite failed"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg: LoopConfig{
				Root:     root,
				Store:    s.Path(),
				LaneRoot: scratchUnderDurable(t),
				Steps:    steps,
				Now:      time.Now,
				Report:   log,
				Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}, Seats: map[string]string{"build": "fixture"}},
			},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		fixers := readFixerItems(t, s)
		if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
			t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(tip))
		}
		if links := readLinkedFailures(t, s); len(links) != 0 {
			t.Fatalf("links=%+v, want none", links)
		}
		if !strings.Contains(log.String(), "link did not count") || !strings.Contains(log.String(), ReasonNoPolicy) || !strings.Contains(log.String(), "flaky-go-test-tillr-drain") {
			t.Fatalf("expected log to state link did not count and why (%s), got %q", ReasonNoPolicy, log.String())
		}
	})

	t.Run("blocked item files fixer and logs why link did not count", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s, "item-earlier-slice", "Earlier slice", StateInQueue, "")
		insertOpenTestFixItem(t, s, "flaky-tillr-docs", "Repair tillr-docs on main", StateBlocked, "Repair tillr-docs.\n")
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SetState(ctx, tx, "flaky-tillr-docs", StateBlocked, time.Now().UTC(), item.WaitingOn{
				Waiter: "item:item-earlier-slice",
				Reason: "blocked behind earlier slice",
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "tillr-docs", Result: "fail", Detail: "docs failed"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg: LoopConfig{
				Root:     root,
				Store:    s.Path(),
				LaneRoot: scratchUnderDurable(t),
				Steps:    steps,
				Now:      time.Now,
				Report:   log,
				Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}, Seats: map[string]string{"build": "fixture"}},
			},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		fixers := readFixerItems(t, s)
		if len(fixers) != 1 || fixers[0] != TrunkFixerID(tip) {
			t.Fatalf("fixers=%v, want [%s]", fixers, TrunkFixerID(tip))
		}
		if links := readLinkedFailures(t, s); len(links) != 0 {
			t.Fatalf("links=%+v, want none", links)
		}
		if !strings.Contains(log.String(), "link did not count") || !strings.Contains(log.String(), "blocked") || !strings.Contains(log.String(), "flaky-tillr-docs") {
			t.Fatalf("expected log to state link did not count and why (blocked), got %q", log.String())
		}
	})

	t.Run("dispatchable item with policy still links and files no fixer", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s, "flaky-lint-check", "Repair lint-check on main", StateInQueue, "Repair lint-check.\n")
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "lint-check", Result: "fail", Detail: "lint failed"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg: LoopConfig{
				Root:     root,
				Store:    s.Path(),
				LaneRoot: scratchUnderDurable(t),
				Steps:    steps,
				Now:      time.Now,
				Report:   log,
				Lanes:    []string{"lane-1"},
				Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}, Seats: map[string]string{"build": "fixture"}},
			},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		if fixers := readFixerItems(t, s); len(fixers) != 0 {
			t.Fatalf("fixers=%v, want none; log=%s", fixers, log.String())
		}
		links := readLinkedFailures(t, s)
		if len(links) != 1 || links[0].ObjectID != "flaky-lint-check" {
			t.Fatalf("links=%+v, want 1 link to flaky-lint-check", links)
		}
	})

	t.Run("candidate item still links and files no fixer", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		laneRoot := scratchUnderDurable(t)
		runID := "run-flaky-lint-check-a1"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id, state) VALUES('lane-1', 'free')`); err != nil {
				return err
			}
			if _, err := run.ClaimLease(ctx, tx, run.Request{RunID: runID, ItemID: "flaky-lint-check", Backend: "fixture"}, "lane-1", time.Now().UTC()); err != nil {
				return err
			}
			at := time.Now().UTC().Format(time.RFC3339)
			if err := applyTerminal(tx, run.Record{
				RunID:        runID,
				ItemID:       "flaky-lint-check",
				LaneID:       "lane-1",
				Backend:      "fixture",
				State:        run.StateExited,
				ExitCode:     countPtr(0),
				StartedAt:    at,
				FinishedAt:   at,
				ArtifactRefs: []run.ArtifactRef{},
				EndCause:     run.EndNormalExit,
			}); err != nil {
				return err
			}
			if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{
				Decision: Decision{
					DecisionID: "dec-" + runID,
					ItemID:     "flaky-lint-check",
					LaneID:     "lane-1",
					Action:     ActionDispatch,
					Reason:     ReasonReady,
					Attempt:    1,
					From:       "queued",
					To:         "running",
					RunRequest: &run.Request{RunID: runID, ItemID: "flaky-lint-check", LaneID: "lane-1", Backend: "fixture"},
				},
				BaseSHA: base,
			}, time.Now().UTC()); err != nil {
				return err
			}
			return appendEffect(tx, candidateReadyKind, runID, Candidate{
				ItemID:   "flaky-lint-check",
				LaneID:   "lane-1",
				RunID:    runID,
				Worktree: filepath.Join(laneRoot, "lane-1", WorktreeDir),
				BaseSHA:  base,
				HeadSHA:  tip,
			}, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
		insertOpenTestFixItem(t, s, "flaky-lint-check", "Repair lint-check on main", StateInQueue, "Repair lint-check.\n")
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "lint-check", Result: "fail", Detail: "lint failed"}}, nil
		}}
		log := &strings.Builder{}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg: LoopConfig{
				Root:     root,
				Store:    s.Path(),
				LaneRoot: laneRoot,
				Steps:    steps,
				Now:      time.Now,
				Report:   log,
				Lanes:    []string{"lane-1"},
				Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}, Seats: map[string]string{"build": "fixture"}},
			},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		if fixers := readFixerItems(t, s); len(fixers) != 0 {
			t.Fatalf("fixers=%v, want none; log=%s", fixers, log.String())
		}
		links := readLinkedFailures(t, s)
		if len(links) != 1 || links[0].ObjectID != "flaky-lint-check" {
			t.Fatalf("links=%+v, want 1 link to flaky-lint-check; log=%s", links, log.String())
		}
	})

	t.Run("running item with live run still links and files no fixer", func(t *testing.T) {
		ctx := context.Background()
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		tip := heavyCommit(t, root, "tip")
		s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		insertOpenTestFixItem(t, s, "flaky-lint-check", "Repair lint-check on main", StateInQueue, "Repair lint-check.\n")
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if err := recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0); err != nil {
				return err
			}
			_, err := run.ClaimLease(ctx, tx, run.Request{RunID: "run-flaky-lint-check-a1", ItemID: "flaky-lint-check", Backend: "fixture"}, "lane-1", time.Now().UTC())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "lint-check", Result: "fail", Detail: "lint failed"}}, nil
		}}
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "before-merge"},
			cfg: LoopConfig{
				Root:     root,
				Store:    s.Path(),
				LaneRoot: scratchUnderDurable(t),
				Steps:    steps,
				Now:      time.Now,
				Report:   io.Discard,
				Lanes:    []string{"lane-1"},
				Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}, Seats: map[string]string{"build": "fixture"}},
			},
		}
		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()

		if fixers := readFixerItems(t, s); len(fixers) != 0 {
			t.Fatalf("fixers=%v, want none", fixers)
		}
		links := readLinkedFailures(t, s)
		if len(links) != 1 || links[0].ObjectID != "flaky-lint-check" {
			t.Fatalf("links=%+v, want 1 link to flaky-lint-check", links)
		}
	})
}

func TestPilotHeavyProof(t *testing.T) {
	for _, scenario := range []string{"closed", "unproved", "superseded", "all-pass", "shared-all-pass"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			root, base := heavyRepo(t)
			const a, b = "unit-a", "unit-b"
			writeActiveHeavyCheckDecl(t, root, a, []string{"value"})
			writeActiveHeavyCheckDecl(t, root, b, []string{"value"})
			base = heavyCommit(t, root, "declare both required checks")
			heavyGit(t, root, "update-ref", GreenRef, base)
			tip := heavyCommit(t, root, "red tip")
			tree := heavyGit(t, root, "rev-parse", tip+"^{tree}")
			now := time.Now().UTC()
			s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			const first = "fix-first"
			second := "fix-second"
			criteria := "Disabled test: " + a
			if scenario == "shared-all-pass" {
				second = first
				criteria += "\nDisabled test: " + b
			}
			insertOpenTestFixItem(t, s, first, "fix first", StateInQueue, "")
			if second != first {
				insertOpenTestFixItem(t, s, second, "fix second", StateInQueue, "")
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?, 'fix', ?, 'not-done')`, first, criteria); err != nil {
					return err
				}
				if second != first {
					if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?, 'fix', ?, 'not-done')`, second, "Disabled test: "+b); err != nil {
						return err
					}
				}
				return recordFixtureLanding(tx, "fixture", "fixture-run", tip, 0)
			}); err != nil {
				t.Fatal(err)
			}
			fail := []HeavyCheck{{CheckID: a, Result: "fail"}, {CheckID: b, Result: "fail"}}
			pass := []HeavyCheck{{CheckID: a, Result: "pass"}, {CheckID: b, Result: "pass"}}
			var calls int
			cfg := LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Now: func() time.Time { return now }, Report: io.Discard,
				Steps: heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
					calls++
					if only != "" || heavyGit(t, dir, "rev-parse", "HEAD") != tip {
						t.Error("repair reproof did not run the full original tip")
					}
					if calls == 1 {
						return fail, nil
					}
					return pass, nil
				}},
			}
			newLoop := func() *Loop { return &Loop{cfg: cfg, gatePolicy: GatePolicy{LandingStrategy: "before-merge"}} }
			l := newLoop()
			prove := func(l *Loop, requested string) {
				t.Helper()
				if err := l.startHeavy(ctx, requested); err != nil {
					t.Fatal(err)
				}
				l.heavyState.WG.Wait()
			}
			prove(l, tip)
			assertObligations := func(stateA, stateB string) {
				t.Helper()
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					var count int
					if err := r.QueryRow(`SELECT COUNT(*) FROM recovery_episodes WHERE root_id=?`, tip).Scan(&count); err != nil {
						return err
					}
					if count != 2 {
						t.Errorf("obligations=%d, want two", count)
					}
					for _, want := range []struct{ check, child, outcome string }{{a, first, stateA}, {b, second, stateB}} {
						var child, outcome string
						if err := r.QueryRow(`SELECT child_id,outcome FROM recovery_episodes WHERE root_id=? AND slot=?`, tip, heavyCheckSlotPrefix+want.check).Scan(&child, &outcome); err != nil {
							return err
						}
						if child != want.child || outcome != want.outcome {
							t.Errorf("%s child/outcome=%s/%s, want %s/%s", want.check, child, outcome, want.child, want.outcome)
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			assertWaiting := func(l *Loop) {
				t.Helper()
				prove(l, tip)
				hold, busy, err := acquireLoopLock(ctx, root)
				if err != nil || busy {
					t.Fatalf("loop lock held during repair wait: busy=%v err=%v", busy, err)
				}
				defer hold.Close()
				dir, err := heavyDirectory(ctx, root)
				if err != nil {
					t.Fatal(err)
				}
				lock, err := os.OpenFile(filepath.Join(dir, "heavy.lock"), os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatalf("proof lock held during repair wait: %v", err)
				}
				if got := heavyGit(t, root, "rev-parse", GreenRef); got != base || calls != 1 {
					t.Fatalf("green=%s, calls=%d; want %s and only initial proof", got, calls, base)
				}
			}
			landReceipt := func(child string, checks []HeavyCheck) {
				t.Helper()
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					runID := "run-" + child
					if err := appendEffectOn(tx, GateVerdictKind, "run", runID, map[string]any{"item_id": child, "verdict_id": "verdict-" + child, "base_sha": base, "tree_sha": tree, "checks": checks}, now); err != nil {
						return err
					}
					if _, err := land.RecordReplayLanding(ctx, tx, child, runID, base, tip, tip, tip, base, tree, land.Verdict{
						VerdictID: "verdict-" + child, BaseSHA: base, TreeSHA: tree, Result: land.VerdictPass,
					}, now); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE items SET generation=generation+1 WHERE item_id=?`, child)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			assertObligations("", "")
			l.recordTypedWatermarkProofAndDerive(ctx, tip, pass)
			assertWaiting(l)
			l = newLoop()
			assertWaiting(l)
			if second == first {
				landReceipt(first, pass)
			} else {
				landReceipt(first, pass[:1])
			}
			switch scenario {
			case "closed":
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET state='closed',generation=generation+1 WHERE item_id=?`, second)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				assertWaiting(l)
				assertObligations("landed", "closed")
			case "unproved":
				landReceipt(second, pass[:1]) // A pass for the wrong check cannot settle B.
				assertWaiting(l)
				assertObligations("landed", "landed-unproved")
			case "superseded":
				assertWaiting(l)
				newTip := heavyCommit(t, root, "new tip while waiting")
				landReceipt(second, pass[1:])
				if managed, reprove, err := l.reconcileHeavyChecks(ctx, newTip); err != nil || managed || reprove {
					t.Fatalf("new tip inherited old repairs: %v %v %v", managed, reprove, err)
				}
				assertObligations("superseded", "superseded")
				dir, err := heavyDirectory(ctx, root)
				if err != nil {
					t.Fatal(err)
				}
				stale := HeavyRun{TipSHA: tip, BaseSHA: base, Result: "green", Checks: pass, RepairReproof: true}
				if err := l.settleDetachedHeavyProof(ctx, dir, heavyrun.HeavyProofDone{Attempt: HeavyAttempt{HeavyOutcome: HeavyOutcome{Runs: []HeavyRun{stale}}}}); err != nil {
					t.Fatal(err)
				}
				if green := heavyGit(t, root, "rev-parse", GreenRef); green != base || calls != 1 {
					t.Errorf("old receipt greened a tip: green=%s calls=%d", green, calls)
				}
			case "all-pass", "shared-all-pass":
				if second != first {
					landReceipt(second, pass[1:])
				}
				prove(l, tip)
				prove(newLoop(), tip)
				assertObligations("landed", "landed")
				var state string
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					return r.QueryRow(`SELECT state FROM trunk_proofs WHERE trunk_sha=?`, tip).Scan(&state)
				}); err != nil || state != "proved" {
					t.Fatalf("trunk proof state=%s err=%v, want proved", state, err)
				}
				if green := heavyGit(t, root, "rev-parse", GreenRef); green != tip || calls != 2 {
					t.Errorf("canonical reproof: green=%s calls=%d, want %s and 2", green, calls, tip)
				}
			}
		})
	}
}
