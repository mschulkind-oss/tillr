package drainmodel

import (
	"context"
	"os"
	"os/exec"
	"sync"

	"github.com/mschulkind-oss/tillr/event"
)

// LaneCPUKind records one measured CPU-time slice for a lane (or trunk) broken down by
// rough activity category.
const LaneCPUKind = "drain.lane-cpu"

// LaneCPUFile is the per-run trace artifact written under <root>/.tillr/loop/<run-id>/.
const LaneCPUFile = "lane.cpu.jsonl"

// CPUSourceProcessRusage identifies kernel wait4/rusage CPU accounting (user + system).
const CPUSourceProcessRusage = "process rusage"

// Rough activity categories for per-lane CPU accounting (operating rulings §3.1).
const (
	CPUCategoryAgent      = "agent"
	CPUCategoryBuild      = "build"
	CPUCategoryPreGate    = "pre-gate"
	CPUCategoryPostGate   = "post-gate"
	CPUCategoryStagingGit = "staging/git"
)

func init() {
	if err := event.Register(LaneCPUKind, Utility); err != nil {
		panic(err)
	}
}

// ValidCPUCategory reports whether category is one of the five canonical activity categories.
func ValidCPUCategory(category string) bool {
	switch category {
	case CPUCategoryAgent, CPUCategoryBuild, CPUCategoryPreGate, CPUCategoryPostGate, CPUCategoryStagingGit:
		return true
	default:
		return false
	}
}

// StepCategory maps a loop step name to its rough activity category.
func StepCategory(step string) string {
	switch step {
	case "run", CPUCategoryAgent:
		return CPUCategoryAgent
	case "build", "roll":
		return CPUCategoryBuild
	case "gate", "replay", "fixer-gate", "verdict", CPUCategoryPreGate:
		return CPUCategoryPreGate
	case "rolling", "heavy", CPUCategoryPostGate:
		return CPUCategoryPostGate
	case "land", "stage", "git", "rebase", "item-state", CPUCategoryStagingGit:
		return CPUCategoryStagingGit
	default:
		return ""
	}
}

// ProcessStateCPUMS returns the kernel-measured process-tree CPU time (user + system)
// in milliseconds for a finished process, or (nil, "") if ps is nil.
func ProcessStateCPUMS(ps *os.ProcessState) (*int64, string) {
	if ps == nil {
		return nil, ""
	}
	ms := (ps.UserTime() + ps.SystemTime()).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	return &ms, CPUSourceProcessRusage
}

// CmdCPUMS returns the kernel-measured process-tree CPU time in milliseconds for a
// finished exec.Cmd, or (nil, "") if cmd or cmd.ProcessState is nil.
func CmdCPUMS(cmd *exec.Cmd) (*int64, string) {
	if cmd == nil {
		return nil, ""
	}
	return ProcessStateCPUMS(cmd.ProcessState)
}

// LaneCPUFact is the payload of a drain.lane-cpu store event and one line of lane.cpu.jsonl.
type LaneCPUFact struct {
	LaneID       string `json:"lane_id"`
	RunID        string `json:"run_id,omitempty"`
	ItemID       string `json:"item_id,omitempty"`
	Category     string `json:"category"`
	Step         string `json:"step"`
	CPUTimeMS    int64  `json:"cpu_time_ms"`
	CPUSource    string `json:"cpu_source"`
	WallMS       int64  `json:"wall_ms,omitempty"`
	StartedAtMS  int64  `json:"started_at_ms,omitempty"`
	FinishedAtMS int64  `json:"finished_at_ms,omitempty"`
}

// LaneCPUSummary aggregates CPU milliseconds by activity category for one lane.
type LaneCPUSummary struct {
	LaneID       string `json:"lane_id"`
	AgentMS      int64  `json:"agent_ms"`
	BuildMS      int64  `json:"build_ms"`
	PreGateMS    int64  `json:"pre_gate_ms"`
	PostGateMS   int64  `json:"post_gate_ms"`
	StagingGitMS int64  `json:"staging_git_ms"`
	TotalMS      int64  `json:"total_ms"`
}

type laneCPUAccKey struct{}

// LaneCPUAccumulator collects kernel-measured CPU time across multiple child commands
// (e.g., git calls during lane staging or rebase) into a single summary event.
type LaneCPUAccumulator struct {
	mu      sync.Mutex
	cpuMS   int64
	hasData bool
}

// WithLaneCPUAccumulator attaches a LaneCPUAccumulator to ctx.
func WithLaneCPUAccumulator(ctx context.Context) (context.Context, *LaneCPUAccumulator) {
	acc := &LaneCPUAccumulator{}
	return context.WithValue(ctx, laneCPUAccKey{}, acc), acc
}

// AddLaneCPUToContext adds cmd's kernel CPU time to any LaneCPUAccumulator in ctx.
func AddLaneCPUToContext(ctx context.Context, cmd *exec.Cmd) {
	if ctx == nil {
		return
	}
	acc, ok := ctx.Value(laneCPUAccKey{}).(*LaneCPUAccumulator)
	if !ok || acc == nil {
		return
	}
	ms, source := CmdCPUMS(cmd)
	if ms == nil || source == "" {
		return
	}
	acc.mu.Lock()
	acc.cpuMS += *ms
	acc.hasData = true
	acc.mu.Unlock()
}

// Total returns the accumulated CPU milliseconds and whether any command was measured.
func (a *LaneCPUAccumulator) Total() (int64, bool) {
	if a == nil {
		return 0, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cpuMS, a.hasData
}
