package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/fakes/contracts"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// CheckResult summarizes the outcome of CheckWorld.
type CheckResult struct {
	WorldDir        string
	ScenarioName    string
	TargetBackend   string
	CapturesChecked int
	EventsObserved  []string
	Failures        []string
}

// ValidateEventContract verifies that every event kind in events exists in
// tools/tillr/eventcontract/contract.json.
func ValidateEventContract(events []string, contractPath string) error {
	raw, err := os.ReadFile(contractPath)
	if err != nil {
		return fmt.Errorf("reading event contract %s: %w", contractPath, err)
	}
	var doc struct {
		Providers map[string]struct {
			Kinds []string `json:"kinds"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parsing event contract %s: %w", contractPath, err)
	}
	known := make(map[string]bool)
	for _, p := range doc.Providers {
		for _, k := range p.Kinds {
			known[k] = true
		}
	}
	var unknown []string
	for _, ev := range events {
		if !known[ev] {
			unknown = append(unknown, ev)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("eventcontract: unknown event kind(s): %s", strings.Join(unknown, ", "))
	}
	return nil
}

// CheckWorld evaluates the scenario's expect assertions and DialectContract
// checks against an existing throwaway world at dir.
func CheckWorld(ctx context.Context, dir string) (*CheckResult, error) {
	w, err := OpenWorld(dir)
	if err != nil {
		return nil, err
	}
	res := &CheckResult{
		WorldDir:      w.Dir,
		ScenarioName:  w.Bundle.Name,
		TargetBackend: w.TargetBackend,
	}

	if w.SourceRoot != "" && len(w.Bundle.Expect.EventsInOrder) > 0 {
		contractPath := filepath.Join(w.SourceRoot, "tools", "tillr", "eventcontract", "contract.json")
		if err := ValidateEventContract(w.Bundle.Expect.EventsInOrder, contractPath); err != nil {
			res.Failures = append(res.Failures, err.Error())
		}
	}

	// 1. Check expected item states and criteria via tillr-item show.
	for alias, exp := range w.Bundle.Expect.Items {
		itemID := w.ItemAliases[alias]
		if itemID == "" {
			itemID = alias
		}
		out, err := w.runBin(ctx, w.RepoDir, "tillr-item", "show", "--store", w.StorePath, "--item", itemID, "--root", w.RepoDir)
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("item %q (%s): query state: %v", alias, itemID, err))
			continue
		}
		env, err := record.Decode(out)
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("item %q (%s): decode state: %v", alias, itemID, err))
			continue
		}
		var payload struct {
			State    string `json:"state"`
			Criteria []struct {
				State string `json:"state"`
			} `json:"criteria"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("item %q (%s): unmarshal state: %v", alias, itemID, err))
			continue
		}
		if exp.State != "" && payload.State != exp.State {
			res.Failures = append(res.Failures, fmt.Sprintf("item %q (%s): state = %q, want %q", alias, itemID, payload.State, exp.State))
		}
		if exp.AllCriteriaDone {
			pending := 0
			for _, c := range payload.Criteria {
				if c.State != "done" {
					pending++
				}
			}
			if pending > 0 {
				res.Failures = append(res.Failures, fmt.Sprintf("item %q (%s): %d criteria not done", alias, itemID, pending))
			}
		}
	}

	s, err := store.Open(ctx, w.StorePath, false)
	if err != nil {
		return nil, fmt.Errorf("opening store %s: %w", w.StorePath, err)
	}
	defer s.Close()

	var observed []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		// 2. Check event ordering.
		rows, err := r.Query(`SELECT kind FROM events ORDER BY seq ASC`)
		if err != nil {
			return fmt.Errorf("querying events: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			if err := rows.Scan(&kind); err != nil {
				return err
			}
			observed = append(observed, kind)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	res.EventsObserved = observed

	if len(w.Bundle.Expect.EventsInOrder) > 0 {
		if err := checkEventsSubsequence(observed, w.Bundle.Expect.EventsInOrder); err != nil {
			res.Failures = append(res.Failures, err.Error())
		}
	}

	if len(w.Bundle.Expect.WhenEndingCapability) > 0 {
		capName := targetEndingCapability(w.TargetBackend)
		if spec, ok := w.Bundle.Expect.WhenEndingCapability[capName]; ok && len(spec.EventsInOrder) > 0 {
			if err := checkEventsSubsequence(observed, spec.EventsInOrder); err != nil {
				res.Failures = append(res.Failures, fmt.Sprintf("when_ending_capability[%s]: %v", capName, err))
			}
		}
	}
	if len(w.Bundle.Expect.WhenPauseKind) > 0 {
		pk := targetPauseKind(w.TargetBackend)
		if spec, ok := w.Bundle.Expect.WhenPauseKind[pk]; ok && len(spec.EventsInOrder) > 0 {
			if err := checkEventsSubsequence(observed, spec.EventsInOrder); err != nil {
				res.Failures = append(res.Failures, fmt.Sprintf("when_pause_kind[%s]: %v", pk, err))
			}
		}
	}

	// 3. Check trunk expectations.
	if tr := w.Bundle.Expect.Trunk; tr != nil {
		w.checkTrunkExpect(ctx, tr, res)
	}

	// 4. Direction B DialectContract check on every captured fake stream.
	capDir := filepath.Join(w.FakeStateDir, "captures")
	entries, err := os.ReadDir(capDir)
	if err != nil && !os.IsNotExist(err) {
		res.Failures = append(res.Failures, fmt.Sprintf("reading captures %s: %v", capDir, err))
	} else {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			p := filepath.Join(capDir, e.Name())
			checked, derr := validateCaptureFile(p, e.Name())
			if checked {
				res.CapturesChecked++
			}
			if derr != nil {
				res.Failures = append(res.Failures, fmt.Sprintf("DialectContract %s: %v", e.Name(), derr))
			}
		}
	}

	if len(res.Failures) > 0 {
		return res, errors.New(strings.Join(res.Failures, "; "))
	}
	return res, nil
}

// greenCatchUpWait bounds how long checkTrunkExpect waits for refs/tillr/green
// to reach main after the drain has exited.
const greenCatchUpWait = 60 * time.Second

// greenPoll pauses between green-ref reads; tests replace it.
var greenPoll = func() { time.Sleep(250 * time.Millisecond) }

func (w *World) checkTrunkExpect(ctx context.Context, tr *TrunkExpectSpec, res *CheckResult) {
	if tr.CommitsAdded > 0 {
		out, err := w.runGitOut(ctx, w.RepoDir, "rev-list", "--count", "main")
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("git rev-list main: %v", err))
		} else {
			var count int
			_, _ = fmt.Sscanf(strings.TrimSpace(out), "%d", &count)
			// Initial seed commit is 1; commits added = count - 1.
			added := count - 1
			if added != tr.CommitsAdded {
				res.Failures = append(res.Failures, fmt.Sprintf("trunk commits_added = %d, want %d", added, tr.CommitsAdded))
			}
		}
	}
	if tr.GreenMatchesHead {
		headOut, err1 := w.runGitOut(ctx, w.RepoDir, "rev-parse", "main")
		greenOut, err2 := w.runGitOut(ctx, w.RepoDir, "rev-parse", "refs/tillr/green")
		// The heavy supervisor advances the green ref asynchronously after a
		// landing, so the drain can exit queue-drained first under load. Wait
		// a bounded time for it to catch up before declaring a mismatch.
		deadline := time.Now().Add(greenCatchUpWait)
		for err1 == nil && err2 == nil && strings.TrimSpace(headOut) != strings.TrimSpace(greenOut) &&
			time.Now().Before(deadline) && ctx.Err() == nil {
			greenPoll()
			greenOut, err2 = w.runGitOut(ctx, w.RepoDir, "rev-parse", "refs/tillr/green")
		}
		if err1 != nil || err2 != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("refs/tillr/green check: headErr=%v greenErr=%v", err1, err2))
		} else if strings.TrimSpace(headOut) != strings.TrimSpace(greenOut) {
			res.Failures = append(res.Failures, fmt.Sprintf("refs/tillr/green (%s) != main (%s)", strings.TrimSpace(greenOut), strings.TrimSpace(headOut)))
		}
	}
	for rel, sub := range tr.FileContains {
		out, err := w.runGitOut(ctx, w.RepoDir, "show", "main:"+rel)
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("main:%s: %v", rel, err))
		} else if !strings.Contains(out, sub) {
			res.Failures = append(res.Failures, fmt.Sprintf("main:%s does not contain %q", rel, sub))
		}
	}
	if len(tr.NoTrailers) > 0 {
		logOut, err := w.runGitOut(ctx, w.RepoDir, "log", "main", "--format=%B")
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("git log main: %v", err))
		} else {
			for _, trailer := range tr.NoTrailers {
				if strings.Contains(logOut, trailer) {
					res.Failures = append(res.Failures, fmt.Sprintf("git log main contains forbidden trailer %q", trailer))
				}
			}
		}
	}
}

func checkEventsSubsequence(observed, want []string) error {
	idx := 0
	for _, k := range observed {
		if idx < len(want) && k == want[idx] {
			idx++
		}
	}
	if idx != len(want) {
		return fmt.Errorf("missing expected event %q (matched %d/%d of %v in %v)", want[idx], idx, len(want), want, observed)
	}
	return nil
}

func validateCaptureFile(path, name string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	switch {
	case strings.HasSuffix(name, "-loopback.resp.sse"):
		_, err := (contracts.LoopbackContract{}).Validate(raw)
		return true, err
	case strings.HasSuffix(name, "-bedrock.resp.eventstream"):
		_, err := (contracts.BedrockEventStreamContract{}).Validate(raw)
		return true, err
	case strings.HasSuffix(name, "-pi.jsonl"):
		_, err := (contracts.PiDialectContract{}).Validate(raw)
		return true, err
	case strings.HasSuffix(name, "-claude.jsonl"):
		_, err := (contracts.ClaudeDialectContract{}).Validate(raw)
		return true, err
	case strings.HasSuffix(name, "-agy.json"):
		_, err := (contracts.AgyDialectContract{}).Validate(raw)
		return true, err
	case strings.HasSuffix(name, "-muse.jsonl"):
		_, err := (contracts.MuseDialectContract{}).Validate(raw)
		return true, err
	default:
		return false, nil
	}
}

func targetEndingCapability(target string) string {
	switch target {
	case "agy", "muse":
		return "footer"
	default:
		return "call-suspends"
	}
}

func targetPauseKind(target string) string {
	switch target {
	case "native", "native-bedrock", "pi", "mixed":
		return "stops-at-a-gap"
	case "claude":
		return "stops-where-it-stands"
	case "agy", "muse":
		return "cannot-resume"
	default:
		return "stops-at-a-gap"
	}
}
