package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
)

func runScaleFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := scaleFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func TestScaleFaceNeedsATargetAndAcceptsZeroForEitherPool(t *testing.T) {
	root, storePath := configFixture(t)
	if code, _ := runScaleFace(t, "--root", root, "--store", storePath); code == 0 {
		t.Fatal("scale with no target succeeded")
	}
	if code, _ := runScaleFace(t, "--root", root, "--store", storePath, "--pause"); code == 0 {
		t.Fatal("scale --pause alone succeeded")
	}
	if code, out := runScaleFace(t, "--root", root, "--store", storePath, "--express", "0", "--lanes", "0", "--json"); code != 0 {
		t.Fatalf("scale to zero exit %d: %s", code, out)
	} else {
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("scale --json is not JSON: %v: %q", err, out)
		}
		if res["ordinary_lanes"] != float64(0) || res["express_lanes"] != float64(0) || res["loop_present"] != false || res["timed_out"] != false || res["store"] != storePath {
			t.Errorf("scale --json = %v", res)
		}
	}
	rows, err := runtimeconfig.Read(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	if rows[runtimeconfig.OrdinaryLanes].Value != float64(0) || rows[runtimeconfig.ExpressLanes].Value != float64(0) {
		t.Errorf("saved targets = %+v, want both zero", rows)
	}
	if code, _ := runScaleFace(t, "--root", root, "--store", storePath, "--express", "-3"); code == 0 {
		t.Error("a negative express target was accepted")
	}
}

func TestScaleFaceNamesMachineLocalRuntimeStore(t *testing.T) {
	root, storePath := configFixture(t)
	code, out := runScaleFace(t, "--root", root, "--max-agents", "4", "--express", "2")
	if code != 0 {
		t.Fatalf("scale exit %d: %s", code, out)
	}
	if !strings.Contains(out, "machine-local") || !strings.Contains(out, storePath) || !strings.Contains(out, "drain_runtime_config") {
		t.Fatalf("scale output does not identify local runtime storage: %q", out)
	}
	rows, err := runtimeconfig.Read(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	if rows[runtimeconfig.OrdinaryLanes].Value != float64(4) || rows[runtimeconfig.ExpressLanes].Value != float64(2) {
		t.Fatalf("saved machine-local targets = %+v", rows)
	}
}

func TestScaleFaceWaitWithNoLoopReturnsAtOnceAndPauseSaysItHadNothingToPause(t *testing.T) {
	root, storePath := configFixture(t)
	code, out := runScaleFace(t, "--root", root, "--store", storePath, "--express", "1", "--pause", "--wait")
	if code != 0 {
		t.Fatalf("scale --wait with no loop exit %d: %s", code, out)
	}
	if !strings.Contains(out, "no loop is running") {
		t.Errorf("output does not say no loop is running: %q", out)
	}
}

func TestScaleFaceWarnsWhenCommentsMaxRunningExceedsLanes(t *testing.T) {
	root, storePath := configFixture(t)
	writeScaleFixtureFile(t, filepath.Join(root, ".tillr.toml"), "[comments]\npaths = [\"docs/design/\"]\nmax_running = 4\n")
	code, out := runScaleFace(t, "--root", root, "--store", storePath, "--lanes", "2")
	if code != 0 {
		t.Fatalf("scale exit %d: %s", code, out)
	}
	if !strings.Contains(out, "comments.max_running 4 exceeds ordinary lane target 2") {
		t.Fatalf("scale output does not warn about the desk clamp: %q", out)
	}
	if code, out := runScaleFace(t, "--root", root, "--store", storePath, "--lanes", "4"); code != 0 || strings.Contains(out, "exceeds") {
		t.Fatalf("scale to 4 lanes exit %d, warned=%v: %q", code, strings.Contains(out, "exceeds"), out)
	}
}

func writeScaleFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScaleFacePersistsMinLanesAndReportsJSON(t *testing.T) {
	_, path := configFixture(t)
	for _, tc := range []struct {
		flag string
		want float64
	}{{"4", 4}, {"0", 0}} {
		code, out := runScaleFace(t, "--store", path, "--min-lanes", tc.flag, "--json")
		var res map[string]any
		if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res["min_lanes"] != tc.want || res["ordinary_lanes"] != nil {
			t.Fatalf("scale --min-lanes %s --json: exit %d: %s", tc.flag, code, out)
		}
		rows, err := runtimeconfig.Read(context.Background(), path)
		if err != nil || rows[runtimeconfig.MinLanes].Value != tc.want {
			t.Fatalf("saved settings = %v, error %v; want min_lanes %v", rows, err, tc.want)
		}
	}
	if code, _ := runScaleFace(t, "--store", path, "--min-lanes", "-2"); code != 2 {
		t.Errorf("negative minimum: exit %d, want 2", code)
	}
	if code, _ := runScaleFace(t, "--store", path, "--min-lanes", "3", "--wait"); code != 2 {
		t.Errorf("minimum with --wait: exit %d, want 2", code)
	}
	if code, out := runScaleFace(t, "--store", path, "--lanes", "2", "--min-lanes", "-1"); code != 0 {
		t.Fatalf("scale with unchanged minimum: exit %d: %s", code, out)
	}
	rows, err := runtimeconfig.Read(context.Background(), path)
	if err != nil || rows[runtimeconfig.MinLanes].Value != float64(0) {
		t.Fatalf("minimum changed despite refusal or -1: rows %v, error %v", rows, err)
	}
}
