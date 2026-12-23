package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestComputeEfficiencyBucketsAlignAndSum checks the 6h grid over the [10h, 20h) fixture window:
// three UTC-aligned slices clamped to the window, whose wall hours and landings sum to the whole.
func TestComputeEfficiencyBucketsAlignAndSum(t *testing.T) {
	path, _ := effMainFixture(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := resolveEfficiencyWindow(efficiencyWindowInput{
		Since: base.Add(10 * time.Hour).Format(time.RFC3339), Until: base.Add(20 * time.Hour).Format(time.RFC3339),
		Bucket: "6h", Top: 5,
	}, base.Add(20*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rep := effCompute(t, path, w, effAt(20))
	if len(rep.Buckets) != 3 {
		t.Fatalf("buckets = %d, want 3 (edges clamped to the window)", len(rep.Buckets))
	}
	var wall float64
	var landed int
	for _, b := range rep.Buckets {
		wall += b.WallHours
		landed += b.Landed
	}
	if !near(wall, 10) {
		t.Fatalf("bucket wall hours = %v, want 10", wall)
	}
	if landed != rep.Summary.Landing.DistinctLandedItems {
		t.Fatalf("bucket landed sum = %d, want the summary's %d", landed, rep.Summary.Landing.DistinctLandedItems)
	}
	if !rep.Buckets[0].PartialEdge || !rep.Buckets[2].PartialEdge || rep.Buckets[1].PartialEdge {
		t.Fatalf("edge flags = %v %v %v, want partial, full, partial", rep.Buckets[0].PartialEdge, rep.Buckets[1].PartialEdge, rep.Buckets[2].PartialEdge)
	}
	if rep.Buckets[1].From != "2026-01-01T12:00:00Z" {
		t.Fatalf("middle bucket starts %s, want the UTC-aligned 12:00Z", rep.Buckets[1].From)
	}
}

// TestComputeEfficiencyNoBucketsWithoutFlag keeps the report bucket-free unless asked.
func TestComputeEfficiencyNoBucketsWithoutFlag(t *testing.T) {
	path, _ := effMainFixture(t)
	if rep := effCompute(t, path, effWindow(t), effAt(20)); len(rep.Buckets) != 0 {
		t.Fatalf("buckets = %d without --bucket, want none", len(rep.Buckets))
	}
}

func TestEfficiencyFaceExitCodes(t *testing.T) {
	path, _ := effMainFixture(t)
	garbage := filepath.Join(t.TempDir(), "not-a-store")
	if err := os.WriteFile(garbage, []byte("this is not sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"--help"}, 0},
		{"missing store flag", []string{"--window", "1h"}, 2},
		{"bad bucket", []string{"--store", path, "--bucket", "2h"}, 2},
		{"bad window", []string{"--store", path, "--window", "-1h"}, 2},
		{"top out of range", []string{"--store", path, "--top", "0"}, 2},
		{"until without since", []string{"--store", path, "--until", "2026-01-01T00:00:00Z"}, 2},
		{"bucket cap exceeded", []string{"--store", path, "--window", "100d", "--bucket", "1h"}, 2},
		{"missing store path", []string{"--store", filepath.Join(t.TempDir(), "absent.db")}, 2},
		{"unreadable store", []string{"--store", garbage}, 3},
		{"ok", []string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h"}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			if got := efficiencyFace(c.args, &out); got != c.want {
				t.Fatalf("exit = %d, want %d (stdout %q)", got, c.want, out.String())
			}
		})
	}
}

func TestEfficiencyFaceJSONEnvelope(t *testing.T) {
	path, _ := effMainFixture(t)
	var out bytes.Buffer
	code := efficiencyFace([]string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h", "--json"}, &out)
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out.String(), `"kind":"view.efficiency"`) || !strings.Contains(out.String(), `"buckets"`) {
		t.Fatalf("envelope missing kind or buckets: %s", out.String())
	}
}

func TestEfficiencyFaceTextReport(t *testing.T) {
	path, _ := effMainFixture(t)
	var out bytes.Buffer
	if code := efficiencyFace([]string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h"}, &out); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, want := range []string{"landing rate", "token goodput", "bucket ", "2026-01-01T12:00:00Z"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("text report missing %q:\n%s", want, out.String())
		}
	}
}
