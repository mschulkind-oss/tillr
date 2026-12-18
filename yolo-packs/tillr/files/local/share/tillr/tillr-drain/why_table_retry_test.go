package main

import "testing"

// Table rows drop the shared `--by <who> --why <reason>` tail, which the template line states once.
func TestWhyTableRetryDropsSharedTail(t *testing.T) {
	cell, ok := whyTableRetry("supersede run r1 with tillr drain retry --item i --run r1 --by <who> --why <reason>")
	if !ok || cell != "supersede run r1 with tillr drain retry --item i --run r1" {
		t.Fatalf("whyTableRetry = %q, %v; want tail dropped and reported", cell, ok)
	}
	if cell, ok := whyTableRetry("no retry here"); ok || cell != "no retry here" {
		t.Fatalf("cell without retry = %q, %v; want unchanged", cell, ok)
	}
}
