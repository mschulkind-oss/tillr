package drainmodel

import (
	"os/exec"
	"testing"
)

func TestStepCategoryMapping(t *testing.T) {
	cases := []struct {
		step string
		want string
	}{
		{"run", CPUCategoryAgent},
		{"agent", CPUCategoryAgent},
		{"build", CPUCategoryBuild},
		{"roll", CPUCategoryBuild},
		{"gate", CPUCategoryPreGate},
		{"replay", CPUCategoryPreGate},
		{"fixer-gate", CPUCategoryPreGate},
		{"verdict", CPUCategoryPreGate},
		{"rolling", CPUCategoryPostGate},
		{"heavy", CPUCategoryPostGate},
		{"land", CPUCategoryStagingGit},
		{"stage", CPUCategoryStagingGit},
		{"git", CPUCategoryStagingGit},
		{"rebase", CPUCategoryStagingGit},
		{"item-state", CPUCategoryStagingGit},
		{"unknown-step", ""},
	}
	for _, tc := range cases {
		if got := StepCategory(tc.step); got != tc.want {
			t.Errorf("StepCategory(%q) = %q, want %q", tc.step, got, tc.want)
		}
	}
}

func TestCmdCPUMSAndProcessStateCPUMS(t *testing.T) {
	if ms, src := CmdCPUMS(nil); ms != nil || src != "" {
		t.Fatalf("CmdCPUMS(nil) = (%v, %q), want (nil, \"\")", ms, src)
	}
	if ms, src := ProcessStateCPUMS(nil); ms != nil || src != "" {
		t.Fatalf("ProcessStateCPUMS(nil) = (%v, %q), want (nil, \"\")", ms, src)
	}
	unstarted := exec.Command("true")
	if ms, src := CmdCPUMS(unstarted); ms != nil || src != "" {
		t.Fatalf("CmdCPUMS(unstarted) = (%v, %q), want (nil, \"\")", ms, src)
	}

	cmd := exec.Command("sh", "-c", "i=0; while [ $i -lt 1000 ]; do i=$((i+1)); done")
	if err := cmd.Run(); err != nil {
		t.Fatalf("running helper shell command: %v", err)
	}
	ms, src := CmdCPUMS(cmd)
	if ms == nil || *ms < 0 || src != CPUSourceProcessRusage {
		t.Fatalf("CmdCPUMS(finished) = (%v, %q), want non-nil >=0 and %q", ms, src, CPUSourceProcessRusage)
	}
}
