package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/testinputs"
	"github.com/mschulkind-oss/tillr-run/native"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type offerCheckGateRecorder struct {
	*ProcessSteps
	mu    sync.Mutex
	calls []Candidate
}

func (g *offerCheckGateRecorder) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	g.mu.Lock()
	g.calls = append(g.calls, c)
	g.mu.Unlock()
	return g.ProcessSteps.Gate(ctx, c)
}

func (g *offerCheckGateRecorder) snapshot() []Candidate {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Candidate, len(g.calls))
	copy(out, g.calls)
	return out
}

var (
	offerCheckBinsOnce sync.Once
	offerCheckBinsDir  string
	offerCheckBinsErr  error
)

func ensureOfferCheckBins(t *testing.T) string {
	t.Helper()
	if err := testinputs.Track(".."); err != nil {
		t.Fatal(err)
	}
	offerCheckBinsOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-offer-check-bins-")
		if err != nil {
			offerCheckBinsErr = err
			return
		}
		registerSharedTempDir(dir)
		offerCheckBinsDir = dir
		specs := []struct {
			name   string
			envKey string
		}{
			{"run", "TILLR_RUN_BIN"},
			{"item", ""},
			{"gate", "TILLR_DRAIN_TEST_GATE_BIN"},
			{"land", ""},
			{"loop", ""},
		}
		for _, spec := range specs {
			modDir := filepath.Join("..", "..", "tillr-"+spec.name)
			target := filepath.Join(dir, "tillr-"+spec.name)
			if spec.envKey != "" {
				if existing := os.Getenv(spec.envKey); existing != "" {
					if info, err := os.Stat(existing); err == nil && !info.IsDir() {
						if err := os.Link(existing, target); err == nil {
							continue
						}
						if raw, err := os.ReadFile(existing); err == nil {
							if err := os.WriteFile(target, raw, 0o755); err == nil {
								continue
							}
						}
					}
				}
			}
			cmd := exec.Command("go", "build", "-o", target, ".")
			cmd.Dir = modDir
			if out, err := cmd.CombinedOutput(); err != nil {
				offerCheckBinsErr = fmt.Errorf("build tillr-%s: %v\n%s", spec.name, err, out)
				return
			}
		}
	})
	if offerCheckBinsErr != nil {
		t.Fatal(offerCheckBinsErr)
	}
	return offerCheckBinsDir
}

func TestFailingOfferCheckReturnsInSameSessionWithoutStartingGate(t *testing.T) {
	for _, key := range []string{
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"AWS_BEARER_TOKEN_BEDROCK",
		"AWS_PROFILE",
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"BOARD_DB",
		"TILLR_RUN_ID",
	} {
		t.Setenv(key, "")
	}

	tmp := t.TempDir()
	root := filepath.Join(tmp, "repo")
	storePath := filepath.Join(tmp, "store", "board.sqlite3")
	laneRoot := FixtureLaneRoot(t, tmp)
	for _, dir := range []string{root, filepath.Dir(storePath)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	globalGitCf := filepath.Join(tmp, "gitconfig")
	if err := os.WriteFile(globalGitCf, []byte("[user]\n\tname = Fixture Landing\n\temail = landing@example.invalid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalGitCf)

	runGit(t, root, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\nchecks_dir = \"custom/checks\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checksDir := filepath.Join(root, "custom", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	checkJSON := `{
  "id": "invariant-lint",
  "label": "Invariant lint check",
  "command": ["sh", "-c", "if [ -e bad.txt ]; then echo 'forbidden import in internal/bad'; exit 1; fi"],
  "scope": "tree",
  "tier": "fast",
  "offer": true,
  "budget_ms": 3000,
  "reads": ["."],
  "tools": ["sh"]
}
`
	if err := os.WriteFile(filepath.Join(checksDir, "invariant-lint.json"), []byte(checkJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "chore: initial fixture repo")
	baseSHA := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "update-ref", "refs/remotes/origin/main", baseSHA)

	srcRoot := runGit(t, ".", "rev-parse", "--show-toplevel")
	runNative := filepath.Join(srcRoot, "tools", "tillr-run", "backends", "native", "run-native")
	template := filepath.Join(srcRoot, "tools", "tillr-run", "backends", "brief-template.md")
	binDir := ensureOfferCheckBins(t)
	runBin := filepath.Join(binDir, "tillr-run")
	itemBin := filepath.Join(binDir, "tillr-item")
	gateBin := filepath.Join(binDir, "tillr-gate")
	landBin := filepath.Join(binDir, "tillr-land")

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TILLR_RUN_BIN", runBin)
	t.Setenv("TILLR_GATE_BIN", gateBin)

	policyPath := filepath.Join(tmp, "native-policy.json")
	policyDoc := map[string]any{
		"default_backend": "native",
		"seats": map[string]string{
			"build": "native",
		},
		"backends": map[string]any{
			"native": map[string]any{
				"adapter":         runNative,
				"model":           "mock/offer-check",
				"effort":          "medium",
				"timeout_seconds": 120,
			},
		},
	}
	rawPolicy, err := json.MarshalIndent(policyDoc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policyPath, rawPolicy, 0o644); err != nil {
		t.Fatal(err)
	}
	pol, err := LoadPolicy(policyPath)
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}

	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.IntakeSources = nil
	rawDef, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), st, rawDef); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	const itemID = "item-och3-e2e"
	recObj := map[string]any{
		"record_version": 1,
		"kind":           "item.record",
		"id":             "item-" + itemID,
		"producer":       map[string]any{"system": "tillr", "utility": "test", "version": "0.1.0"},
		"created_at":     now.Format(time.RFC3339),
		"payload": map[string]any{
			"item_id":       itemID,
			"title":         "Add good.txt passing invariant-lint",
			"state":         "in-queue",
			"blocked_by":    []string{},
			"rank":          "",
			"allowed_paths": []string{"bad.txt", "good.txt"},
			"criteria": []any{
				map[string]any{
					"criterion_id": "c1",
					"text":         "good.txt exists and bad.txt is absent",
					"state":        "not-done",
				},
			},
			"seat": "build",
		},
	}
	rawRec, err := json.Marshal(recObj)
	if err != nil {
		t.Fatal(err)
	}
	recPath := filepath.Join(tmp, "item.json")
	if err := os.WriteFile(recPath, rawRec, 0o644); err != nil {
		t.Fatal(err)
	}
	applyCmd := exec.Command(itemBin, "apply", "--store", storePath, "--input", recPath, "--now", now.Format(time.RFC3339))
	if out, err := applyCmd.CombinedOutput(); err != nil {
		t.Fatalf("tillr-item apply: %v\n%s", err, out)
	}

	provider := &drainScriptedProvider{
		turns: []native.TurnResponse{
			{
				ID:         "turn-1",
				StopReason: native.StopToolUse,
				Content: []native.ContentBlock{{
					Type:  native.BlockToolUse,
					ID:    "call-bash-1",
					Name:  "bash",
					Input: json.RawMessage(`{"command":"printf 'bad\\n' > bad.txt && git add bad.txt && git commit -m 'feat: commit bad.txt (C1)'"}`),
				}},
			},
			{
				ID:         "turn-2",
				StopReason: native.StopToolUse,
				Content: []native.ContentBlock{{
					Type:  native.BlockToolUse,
					ID:    "call-1",
					Name:  "land",
					Input: json.RawMessage(`{}`),
				}},
			},
			{
				ID:         "turn-3",
				StopReason: native.StopToolUse,
				Content: []native.ContentBlock{{
					Type:  native.BlockToolUse,
					ID:    "call-bash-2",
					Name:  "bash",
					Input: json.RawMessage(`{"command":"git rm -q bad.txt && printf 'good\\n' > good.txt && git add good.txt && git commit -m 'feat: replace bad.txt with good.txt (C2)'"}`),
				}},
			},
			{
				ID:         "turn-4",
				StopReason: native.StopToolUse,
				Content: []native.ContentBlock{{
					Type:  native.BlockToolUse,
					ID:    "call-2",
					Name:  "land",
					Input: json.RawMessage(`{}`),
				}},
			},
		},
	}

	var (
		mu              sync.Mutex
		turn1SessionID  string
		turn3SessionID  string
		turn3OfferFound bool
		turn3ToolResult native.ContentBlock
		sawTurn3Result  bool
		c1SHA           string
		c2SHA           string
	)
	worktreeDir := filepath.Join(laneRoot, "lane-1", "worktree")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req native.TurnRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := provider.StreamTurn(r.Context(), req, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		mu.Lock()
		switch provider.turn {
		case 1:
			turn1SessionID = req.SessionID
		case 2:
			c1SHA = runGit(t, worktreeDir, "rev-parse", "HEAD")
		case 3:
			turn3SessionID = req.SessionID
			for i := len(req.Messages) - 1; i >= 0 && !sawTurn3Result; i-- {
				m := req.Messages[i]
				for j := len(m.Content) - 1; j >= 0; j-- {
					if m.Content[j].Type == native.BlockToolResult {
						turn3ToolResult = m.Content[j]
						sawTurn3Result = true
						break
					}
				}
			}
			_ = filepath.WalkDir(laneRoot, func(path string, de fs.DirEntry, walkErr error) error {
				if walkErr == nil && !de.IsDir() && de.Name() == "landing-offer.json" {
					turn3OfferFound = true
				}
				return nil
			})
		case 4:
			c2SHA = runGit(t, worktreeDir, "rev-parse", "HEAD")
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/x-ndjson")
		cost := 0.001
		resp.Usage = native.Usage{Input: 100, Output: 25, TotalTokens: 125, CostUSD: &cost}
		line, _ := json.Marshal(map[string]any{
			"type":     "response",
			"response": resp,
		})
		_, _ = w.Write(append(line, '\n'))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TILLR_NATIVE_MOCK_URL", srv.URL)

	gateRecorder := &offerCheckGateRecorder{
		ProcessSteps: &ProcessSteps{
			RunBin:         runBin,
			ItemBin:        itemBin,
			Store:          storePath,
			LaneRoot:       laneRoot,
			Root:           root,
			Now:            func() time.Time { return now },
			GateProgram:    "tillr-loop gate --tillr-gate " + gateBin + " --registry " + checksDir,
			LandProgram:    "tillr-loop land --store " + storePath + " --tillr-land " + landBin,
			VerdictProgram: "tillr-loop verdict --tillr-item " + itemBin,
		},
	}
	stager := &LaneStager{
		Root:     root,
		LaneRoot: laneRoot,
		Store:    storePath,
		Template: template,
		Now:      func() time.Time { return now },
	}
	var report bytes.Buffer
	loop, err := NewLoop(LoopConfig{
		ExitWhenDrained: true,
		Root:            root,
		Store:           storePath,
		LaneRoot:        laneRoot,
		Lanes:           []string{"lane-1"},
		Policy:          pol,
		Steps:           gateRecorder,
		Stage:           stager,
		Now:             func() time.Time { return now },
		Report:          &report,
	})
	if err != nil {
		t.Fatalf("NewLoop: %v", err)
	}

	res, err := loop.Run(context.Background())
	if err != nil {
		t.Fatalf("loop.Run: %v\nreport:\n%s", err, report.String())
	}
	if res.Landed != 1 {
		t.Fatalf("res.Landed = %d, want 1 (res=%+v)\nreport:\n%s", res.Landed, res, report.String())
	}

	// Criterion 2 assertions: same process & session_id, is_error tool_result, landing-offer.json absent, landed on main.
	if turn1SessionID == "" || turn3SessionID != turn1SessionID {
		t.Fatalf("session_id changed across offer-check refusal: turn1=%q turn3=%q", turn1SessionID, turn3SessionID)
	}
	if turn3OfferFound {
		t.Fatalf("landing-offer.json existed on disk when Turn 3 began after failing offer check")
	}
	if !sawTurn3Result || turn3ToolResult.ToolUseID != "call-1" || !turn3ToolResult.IsError {
		t.Fatalf("unexpected Turn 3 tool_result: saw=%v %+v", sawTurn3Result, turn3ToolResult)
	}
	if !strings.Contains(turn3ToolResult.Content, "invariant-lint") || !strings.Contains(turn3ToolResult.Content, "forbidden import in internal/bad") {
		t.Fatalf("Turn 3 tool_result content missing expected check/error details:\n%s", turn3ToolResult.Content)
	}
	if c1SHA == "" || c2SHA == "" || c1SHA == c2SHA {
		t.Fatalf("expected distinct C1 (%q) and C2 (%q) SHAs", c1SHA, c2SHA)
	}
	if got := runGit(t, root, "show", "main:good.txt"); got != "good" {
		t.Fatalf("main:good.txt = %q, want %q", got, "good")
	}
	if newTip := runGit(t, root, "rev-parse", "main"); newTip == baseSHA {
		t.Fatalf("main did not advance from %s", baseSHA)
	}

	// Criterion 3 assertions: gate recorder sees 0 calls for C1 and 1 for C2.
	gateCalls := gateRecorder.snapshot()
	if len(gateCalls) != 1 || gateCalls[0].HeadSHA != c2SHA {
		t.Fatalf("gateRecorder calls = %+v, want exactly 1 call for C2 (%s) and 0 for C1 (%s)", gateCalls, c2SHA, c1SHA)
	}

	// Store assertions on .tillr/state.db.
	db, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		var runsStarted int
		if err := r.QueryRow(`SELECT count(*) FROM runs WHERE item_id = ?`, itemID).Scan(&runsStarted); err != nil {
			return err
		}
		if runsStarted != 1 {
			return fmt.Errorf("RunsStarted = %d, want 1", runsStarted)
		}

		var offeredC1 int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'call.offered' AND json_extract(payload, '$.commit') = ?`, c1SHA).Scan(&offeredC1); err != nil {
			return err
		}
		if offeredC1 != 0 {
			return fmt.Errorf("call.offered for C1 = %d, want 0", offeredC1)
		}

		var gateStartedTotal, gateVerdictTotal int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'gate.started'`).Scan(&gateStartedTotal); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind IN (?, ?)`, GateVerdictKind, LegacyGateVerdictKind).Scan(&gateVerdictTotal); err != nil {
			return err
		}
		if gateStartedTotal != 1 || gateVerdictTotal != 1 {
			return fmt.Errorf("gate.started=%d gate.verdict=%d, want 1 each (only for C2)", gateStartedTotal, gateVerdictTotal)
		}

		fastVerdictPath := filepath.Join(RunDir(root, gateCalls[0].RunID), GateFastVerdictFile)
		fastVerdictRaw, err := os.ReadFile(fastVerdictPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", fastVerdictPath, err)
		}
		var fastVerdict struct {
			Payload struct {
				Checks []struct {
					CheckID     string `json:"check_id"`
					Result      string `json:"result"`
					Memory      string `json:"memory"`
					UnboundPath string `json:"unbound_path"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(fastVerdictRaw, &fastVerdict); err != nil {
			return fmt.Errorf("decode %s: %w", fastVerdictPath, err)
		}
		foundPassed := false
		for _, ch := range fastVerdict.Payload.Checks {
			if ch.CheckID == "invariant-lint" && ch.Result == "pass" && ch.Memory == "passed" {
				foundPassed = true
			}
		}
		if !foundPassed {
			return fmt.Errorf("fast-verdict checks = %+v, want invariant-lint pass with memory=passed", fastVerdict.Payload.Checks)
		}

		var drainRefusals int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'drain.refusal'`).Scan(&drainRefusals); err != nil {
			return err
		}
		if drainRefusals != 0 {
			return fmt.Errorf("drain.refusal count = %d, want 0 (GateRefusals == 0)", drainRefusals)
		}

		// The passing fast verdict is recorded too (D-RVE1); the failing verdict is the one under test.
		var offerCheckCount int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'run.offer-check' AND json_extract(payload, '$.result') = 'fail'`).Scan(&offerCheckCount); err != nil {
			return err
		}
		if offerCheckCount != 1 {
			return fmt.Errorf("failing run.offer-check count = %d, want 1", offerCheckCount)
		}

		var offerCheckPayload []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = 'run.offer-check' AND json_extract(payload, '$.result') = 'fail'`).Scan(&offerCheckPayload); err != nil {
			return err
		}
		var oc struct {
			HeadSHA      string   `json:"head_sha"`
			CallID       string   `json:"call_id"`
			Result       string   `json:"result"`
			FailedChecks []string `json:"failed_checks"`
		}
		if err := json.Unmarshal(offerCheckPayload, &oc); err != nil {
			return fmt.Errorf("decode run.offer-check: %w", err)
		}
		if oc.HeadSHA != c1SHA || oc.CallID != "call-1" || oc.Result != "fail" || len(oc.FailedChecks) != 1 || oc.FailedChecks[0] != "invariant-lint" {
			return fmt.Errorf("run.offer-check = %+v, want head_sha=%s call_id=call-1 result=fail failed_checks=[invariant-lint]", oc, c1SHA)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
