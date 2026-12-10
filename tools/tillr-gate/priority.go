package main

import (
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
	procgroup.ApplyPriorityToPID(pid, gatePriorityPolicy())
}

func shouldLowerGateProcessPriority(face string) bool {
	switch face {
	case "run", "checks", "change-gate", "tree-check", "shadow", "shards", "go-affected":
		return true
	default:
		return false
	}
}
