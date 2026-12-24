package main

import (
	"os"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/procgroup"
)

const (
	gateNiceEnv   = "TILLR_GATE_NICE"
	gateIONiceEnv = "TILLR_GATE_IONICE"
)

func gatePriorityPolicy() procgroup.PriorityPolicy {
	return procgroup.ResolvePriorityPolicy(
		procgroup.DefaultSubprocessNice,
		[]string{gateNiceEnv},
		[]string{gateIONiceEnv},
	)
}

func applyGateSubprocessPriority(pid int) {
	procgroup.ApplyPriorityToPID(pid, effectiveGatePriorityPolicy(procgroup.CurrentProcessNice(), heavyGateInvocation()))
}

func effectiveGatePriorityPolicy(inheritedNice int, heavy bool) procgroup.PriorityPolicy {
	policy := gatePriorityPolicy()
	if heavy && strings.TrimSpace(os.Getenv(gateNiceEnv)) == "" && strings.TrimSpace(os.Getenv(procgroup.SubprocessNiceEnv)) == "" {
		// A heavy supervisor sets its nice target before execing the gate. The gate's
		// ordinary default must lower a non-prioritised process, but must not undo a
		// better inherited proof priority. This applies again to gate children because
		// they inherit the gate process's resulting nice value.
		if inheritedNice < policy.NiceLevel {
			policy.NiceLevel = inheritedNice
		}
	}
	return policy
}

func heavyGateInvocation() bool {
	if strings.TrimSpace(os.Getenv("TILLR_HEAVY_LOCK_FD")) != "" {
		return true
	}
	return len(os.Args) > 1 && os.Args[1] == "checks" && slices.Contains(os.Args[2:], "--heavy-tree")
}

func shouldLowerGateProcessPriority(face string) bool {
	switch face {
	case "run", "checks", "change-gate", "tree-check", "shadow", "shards", "go-affected":
		return true
	default:
		return false
	}
}
