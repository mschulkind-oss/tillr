package main

import (
	"strings"
	"testing"
)

// TestRestageLaneReportSaysWhatHappened checks the three non-acting outputs of restage-lane
// (D-OD22 rules 1, 5 and 6): a fresh check offers the acting command, an interrupted restage
// names the command that finishes it, and a repeat after completion prints the recorded result
// without offering to act again.
func TestRestageLaneReportSaysWhatHappened(t *testing.T) {
	const (
		head  = "1111111111111111111111111111111111111111"
		base  = "2222222222222222222222222222222222222222"
		trunk = "3333333333333333333333333333333333333333"
	)
	base0 := restageReport{Lane: "lane-1", Head: head, ItemBase: base, Trunk: trunk}

	fresh := restageLaneReport(base0, "/repo", "item-a", "run-1")
	if !strings.Contains(fresh, "ready to restage") || !strings.Contains(fresh, "--head "+head) {
		t.Fatalf("fresh check = %q, want the acting command", fresh)
	}

	resumed := base0
	resumed.Resumed = true
	got := restageLaneReport(resumed, "/repo", "item-a", "run-1")
	if !strings.Contains(got, "interrupted") || !strings.Contains(got, "--head "+head) || !strings.Contains(got, "--trunk "+trunk) {
		t.Fatalf("resumed check = %q, want the command that finishes the interrupted restage", got)
	}

	recorded := base0
	recorded.Recorded = true
	recorded.PreservedRef = "refs/tillr/preserved/lane-tip-" + head
	got = restageLaneReport(recorded, "/repo", "item-a", "run-1")
	if !strings.Contains(got, "already restaged") || !strings.Contains(got, recorded.PreservedRef) {
		t.Fatalf("repeat after completion = %q, want the recorded result", got)
	}
	if strings.Contains(got, "ready to restage") || strings.Contains(got, "--head") {
		t.Fatalf("repeat after completion offers to act again: %q", got)
	}
}
