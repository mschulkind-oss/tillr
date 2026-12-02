package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const drainImportPath = "github.com/mschulkind-oss/tillr-drain/drain"

// TestContractDrainSurface pins every exported drain symbol referenced by non-test files
// in root tools/tillr-drain/*.go against contract/drain/symbols.txt (RI-14).
func TestContractDrainSurface(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parsing root package: %v", err)
	}
	used := map[string]bool{}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			aliases := map[string]bool{}
			for _, imp := range file.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil || p != drainImportPath {
					continue
				}
				if imp.Name != nil {
					if imp.Name.Name != "_" && imp.Name.Name != "." {
						aliases[imp.Name.Name] = true
					}
				} else {
					aliases["drain"] = true
				}
			}
			if len(aliases) == 0 {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok || !aliases[id.Name] {
					return true
				}
				if ast.IsExported(sel.Sel.Name) {
					used[sel.Sel.Name] = true
				}
				return true
			})
		}
	}
	syms := make([]string, 0, len(used))
	for sym := range used {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	checkContractFile(t, "drain/symbols.txt", nameSet(syms))

	declared := exportedNames(t, "drain")
	for _, sym := range readNameSet(t, "drain/symbols.txt") {
		if !declared[sym] {
			t.Errorf("contract/drain/symbols.txt lists %s, which package drain no longer exports", sym)
		}
	}
}

func buildPlanExample(t *testing.T, p *drain.Policy) []byte {
	t.Helper()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"))
	r, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var decisions []record.Envelope
	err = r.ReadTx(context.Background(), func(rd *store.Reader) error {
		lanes := []string{"lane-1"}
		maxDisp := 1
		var err error
		decisions, err = drain.Plan(rd, drain.Pass{Now: contractClock, AvailableLanes: &lanes, MaxDispatches: &maxDisp, ItemWorktrees: true}, p, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(decisions, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = buildStamp.ReplaceAll(raw, []byte(`"tillr_build": "fixed-build"`))
	return append(raw, '\n')
}

func buildRetryExample(t *testing.T) []byte {
	t.Helper()
	path := fixture(t,
		itemRecord("item_042", "in-queue"),
		envelope("run.record", "run-1", map[string]any{
			"run_id":      "run-1",
			"item_id":     "item_042",
			"lane_id":     "lane-1",
			"backend":     "pi",
			"state":       "exited",
			"exit_code":   2,
			"started_at":  "2026-11-10T00:00:00Z",
			"finished_at": "2026-11-10T00:01:00Z",
		}),
	)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at, _ := time.Parse(time.RFC3339, contractClock)
	var rec drain.Retry
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		rec, err = drain.AuthorizeRetry(context.Background(), tx, drain.RetryRequest{
			ItemID: "item_042",
			RunID:  "run-1",
			By:     "operator",
			Why:    "contract example retry",
			At:     at,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

// TestContractDrainCompileSurface pins at compile time every exported drain symbol
// referenced by root tools/tillr-drain/*.go so a renamed symbol, changed signature,
// or removed method fails to compile here (RI-14).
func TestContractDrainCompileSurface(t *testing.T) {
	// Types
	var (
		_ drain.AcceptRewriteRequest
		_ drain.Boundary
		_ drain.BoundarySpec
		_ drain.BuildStamp
		_ drain.DrainingLane
		_ drain.ItemFault
		_ drain.LaneStager
		_ drain.LoopConfig
		_ drain.LoopResult
		_ drain.Pass
		_ drain.Policy
		_ drain.ProcessPrioritySummary
		_ drain.ProcessSteps
		_ drain.PushOutcome
		_ drain.QuestionSource
		_ drain.RefSweepRequest
		_ drain.Regate
		_ drain.RegateRequest
		_ drain.RestartConfig
		_ drain.ResumeConfig
		_ drain.ResumeSpec
		_ drain.Retry
		_ drain.RetryRequest
		_ drain.Runner
		_ drain.SeatProfileSelection
		_ drain.StartOption
		_ drain.StopConfig
		_ drain.VantageQuestions
		_ drain.WhyAnswer
		_ drain.WhyRow
		_ drain.Worker
	)

	// Constants and variables
	_ = drain.DefaultBackoffBase
	_ = drain.DefaultFallbackPollInterval
	_ = drain.DefaultFixerGateProgram
	_ = drain.DefaultReplayProgram
	_ = drain.DefaultRollingProgram
	_ = drain.ErrLoopPresenceUnknown
	_ = drain.PassKind
	_ = drain.ProcessClassGate
	_ = drain.ProcessClassProof
	_ = drain.ProcessClassRepair
	_ = drain.ProcessClassWorker
	_ = drain.ReasonQuestionsUnknown
	_ = drain.RetryAckGateFailed
	_ = drain.SchemaRollCheckLine
	_ = drain.StopOperatorStop
	_ = drain.WorkflowRules

	// Functions
	_ = drain.AcceptRewrite
	_ = drain.AcquitRun
	_ = drain.AuthorizeCheckoutRoot
	_ = drain.AuthorizeRegate
	_ = drain.AuthorizeRetry
	_ = drain.CheckQuotaGroups
	_ = drain.CheckTrunkWorktree
	_ = drain.CheckWorkflows
	_ = drain.ClearItemFaultHoldBy
	_ = drain.CommandOnlyWorkflows
	_ = drain.Compare
	_ = drain.EffectivePolicy
	_ = drain.ExitCode
	_ = drain.Externalf
	_ = drain.FileSplit
	_ = drain.GreenRef
	_ = drain.HasUnpublishedCommits
	_ = drain.Incompatiblef
	_ = drain.Internalf
	_ = drain.ListProfileNames
	_ = drain.LiveLoopLanes
	_ = drain.LiveLoopProcessPriority
	_ = drain.LoadPolicy
	_ = drain.LoadSavedQuestionsIndexAny
	_ = drain.NewLoop
	_ = drain.Once
	_ = drain.ParseProfileList
	_ = drain.Plan
	_ = drain.ProbeBackend
	_ = drain.PushOnce
	_ = drain.ReadBuildStamp
	_ = drain.ReadGatePolicy
	_ = drain.ReadPolicyState
	_ = drain.ReadSeatProfile
	_ = drain.RecordStartupFault
	_ = drain.RegateEnvelope
	_ = drain.RepeatedRefusalLine
	_ = drain.ResolveConfigDir
	_ = drain.ResolveProfilePath
	_ = drain.ResolveProfilePaths
	_ = drain.ResolveSeatProfileSelection
	_ = drain.Resume
	_ = drain.RetryEnvelope
	_ = drain.SaveSeatProfile
	_ = drain.Scale
	_ = drain.Stop
	_ = drain.StopExitCode
	_ = drain.SweepRefs
	_ = drain.TakeBoundary
	_ = drain.TrunkRef
	_ = drain.Usagef
	_ = drain.WhyForItem
	_ = drain.Workers
}

// TestContractDrainExamples pins drain outputs consumed by the command package (RI-14).
func TestContractDrainExamples(t *testing.T) {
	p := contractPolicy(t)
	t.Run("plan-decisions", func(t *testing.T) {
		got := buildPlanExample(t, p)
		if again := buildPlanExample(t, p); !bytes.Equal(got, again) {
			t.Fatal("plan-decisions example is not byte-stable across two builds")
		}
		checkContractFile(t, "drain/plan-decisions.json", got)
	})
	t.Run("retry-record", func(t *testing.T) {
		got := buildRetryExample(t)
		if again := buildRetryExample(t); !bytes.Equal(got, again) {
			t.Fatal("retry-record example is not byte-stable across two builds")
		}
		checkContractFile(t, "drain/retry-record.json", got)
	})
}
