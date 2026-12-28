package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/record"
)

func TestStatuslineCrossReaderTrunkWatermarkAgreement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "commit.gpgSign=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	for _, name := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-qm", name)
	}
	greenTip := git("rev-parse", "HEAD")
	git("update-ref", "refs/tillr/green", greenTip)
	if err := os.WriteFile(filepath.Join(root, "three"), []byte("three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "three")
	git("commit", "-qm", "three")
	redTip := git("rev-parse", "HEAD")

	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`ALTER TABLE lanes ADD COLUMN retention_state TEXT NOT NULL DEFAULT 'free'`,
		`ALTER TABLE lanes ADD COLUMN lease_epoch INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(ddl); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	h.addEvent(now.Add(-48*time.Hour), "drain.heavy-fault", "main", `{"tip_sha":"`+redTip+`","detail":"old fault"}`)

	gateDir := filepath.Join(root, ".git", "tillr-gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTrunk := func(tip string, green bool, redSince time.Time) {
		t.Helper()
		trunk := map[string]any{"tip_sha": tip, "green_sha": greenTip, "green": green}
		if green {
			trunk["green_sha"] = tip
		} else {
			trunk["red_since_at"] = redSince
		}
		raw, err := json.Marshal(map[string]any{"version": 1, "updated_at": now, "checks": map[string]any{}, "trunk": trunk})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gateDir, "check-watermarks.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	assertReaders := func(want string, wantAgeMinutes float64) {
		t.Helper()
		common := []string{"--store", h.store, "--root", root, "--loop-dir", h.loopDir, "--lane-root", h.laneRoot, "--now", now.Format(time.RFC3339)}
		var text bytes.Buffer
		if code := statuslineFace(common, &text); code != record.ExitOK {
			t.Fatalf("statusline text exited %d: %s", code, text.String())
		}
		if want == "green" {
			if !strings.Contains(text.String(), "✓ green") || strings.Contains(text.String(), "red 2d") {
				t.Fatalf("statusline text kept stale red: %q", text.String())
			}
		} else if !strings.Contains(text.String(), "✗ red") || strings.Contains(text.String(), "red 2d") {
			t.Fatalf("statusline text = %q, want fresh red", text.String())
		}

		var jsonOut bytes.Buffer
		jsonArgs := append(append([]string{}, common...), "--json")
		if code := statuslineFace(jsonArgs, &jsonOut); code != record.ExitOK {
			t.Fatalf("statusline json exited %d: %s", code, jsonOut.String())
		}
		var payload statuslinePayload
		if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Trunk == nil || payload.Trunk.State != want {
			t.Fatalf("statusline json trunk = %+v, want %q", payload.Trunk, want)
		}
		if want == "red" {
			if payload.Trunk.RedAgeMS == nil {
				t.Fatal("statusline json missing fresh red age")
			}
			age := time.Duration(*payload.Trunk.RedAgeMS) * time.Millisecond
			if math.Abs(age.Minutes()-wantAgeMinutes) > 0.25 {
				t.Fatalf("statusline red age = %s, want ~%.0fm", age, wantAgeMinutes)
			}
		}

		status, err := heavy.ReadStatusForBranch(ctx, root, h.store, "main")
		if err != nil {
			t.Fatal(err)
		}
		if status.Result != want {
			t.Fatalf("heavy.ReadStatusForBranch result = %q, want %q", status.Result, want)
		}

		whyCmd := exec.Command("go", "-C", "../tillr-drain", "run", ".", "why", "--summary", "--store", h.store, "--root", root, "--now", now.Format(time.RFC3339))
		whyOut, err := whyCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("why --summary: %v: %s", err, whyOut)
		}
		whyText := string(whyOut)
		if want == "green" {
			if !strings.Contains(whyText, "trunk: green") || strings.Contains(whyText, "red 2d") {
				t.Fatalf("why --summary kept stale red: %s", whyText)
			}
		} else if !strings.Contains(whyText, "trunk: ✗ red") || strings.Contains(whyText, "red 2d") {
			t.Fatalf("why --summary = %q, want fresh red", whyText)
		}
	}

	writeTrunk(greenTip, true, time.Time{})
	git("reset", "--hard", "-q", greenTip)
	assertReaders("green", 0)

	git("reset", "--hard", "-q", redTip)
	writeTrunk(redTip, false, now.Add(-2*time.Minute))
	assertReaders("red", 2)
}
