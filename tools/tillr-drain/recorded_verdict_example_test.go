package main_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/testinputs"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbin"
)

var siblingBinaries = map[string]*testbin.Binary{
	"store": testbin.New("tillr-store", "../tillr-store", "."),
	"item":  testbin.New("tillr-item", "../tillr-item", "."),
	"run":   testbin.New("tillr-run", "../tillr-run", "."),
	"gate":  testbin.New("tillr-gate", "../tillr-gate", "."),
	"land":  testbin.New("tillr-land", "../tillr-land", "."),
	"view":  testbin.New("tillr-view", "../tillr-view", "."),
	"cli":   testbin.New("tillr-cli", "../tillr-cli", "."),
}

func TestRecordedVerdictExampleREADME(t *testing.T) {
	t.Parallel()
	if err := testinputs.Track("."); err != nil {
		t.Fatal(err)
	}
	// Use the module-local alias so edits to example assets invalidate Go's test cache;
	// under Landlock, testinputs.Track skips creating .sibling-inputs, so read directly.
	relSource := ".sibling-inputs/tillr/examples/recorded-verdict"
	if os.Getenv(testinputs.LandlockPolicyEnv) != "" {
		relSource = "../tillr/examples/recorded-verdict"
	}
	source, err := filepath.Abs(relSource)
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(source, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(string(readme), "```sh\n")
	if len(blocks) != 2 {
		t.Fatal("README must have exactly one executable sh sequence")
	}
	sequence := strings.SplitN(blocks[1], "```", 2)[0]
	// The example is copied, not run from its source tree. Git discovery is bounded
	// at the scratch parent, so even repository-contained CI scratch is not a repo.
	parent, err := filepath.Abs(scratch(t, "recorded-verdict"))
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(parent, "example")
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(copied, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return writeForkSafe(target, raw, info.Mode().Perm())
	}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "empty")
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	// Build all real faces before installing the Git sentinel, including observers.
	binaries := filepath.Join(parent, "bin")
	if err := os.Mkdir(binaries, 0755); err != nil {
		t.Fatal(err)
	}
	for name, b := range siblingBinaries {
		p, err := filepath.Abs(b.Path(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(binaries, "tillr-"+name)); err != nil {
			t.Fatal(err)
		}
		if name == "cli" {
			if err := os.Symlink(p, filepath.Join(binaries, "tillr")); err != nil {
				t.Fatal(err)
			}
		}
	}
	drainPath, err := filepath.Abs(drainBin(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(drainPath, filepath.Join(binaries, "tillr-drain")); err != nil {
		t.Fatal(err)
	}
	sentinelDir := filepath.Join(parent, "sentinel")
	if err := os.Mkdir(sentinelDir, 0755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(parent, "git-called")
	if err := writeForkSafe(filepath.Join(sentinelDir, "git"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$GIT_CALLS\"\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if raw, err := os.ReadFile(calls); !os.IsNotExist(err) {
			t.Errorf("Git ran: %s (%v)", raw, err)
		}
	})
	installRoot := filepath.Join(parent, "install")
	installedTemplate := filepath.Join(installRoot, "tillr-run", "backends", "brief-template.md")
	if err := os.MkdirAll(filepath.Dir(installedTemplate), 0755); err != nil {
		t.Fatal(err)
	}
	templateBytes, err := os.ReadFile("../tillr-run/backends/brief-template.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeForkSafe(installedTemplate, templateBytes, 0644); err != nil {
		t.Fatal(err)
	}
	installedRev := filepath.Join(installRoot, "tillr", "buildstamp", "support-revision")
	if err := os.MkdirAll(filepath.Dir(installedRev), 0755); err != nil {
		t.Fatal(err)
	}
	revBytes, err := os.ReadFile("../tillr/buildstamp/support-revision")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeForkSafe(installedRev, revBytes, 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", sequence)
	cmd.Dir = root
	// The README sequence's environment is the sequence's alone, so no other case sees it.
	// Strip inherited TILLR_DRAIN_* and isolate XDG/notify dirs so host profiles or
	// outer drain settings cannot hijack the example's backend policy or notify socket.
	var baseEnv []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "TILLR_DRAIN_") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	cmd.Env = append(baseEnv,
		"PATH="+sentinelDir+":"+binaries+":"+os.Getenv("PATH"),
		"TILLR_INSTALL_ROOT="+installRoot,
		"TILLR_EXAMPLE="+copied,
		"GIT_CALLS="+calls,
		"GIT_CEILING_DIRECTORIES="+parent,
		"XDG_CONFIG_HOME="+filepath.Join(parent, "xdg-config"),
		"XDG_STATE_HOME="+filepath.Join(parent, "xdg-state"),
		"TILLR_NOTIFY_DIR="+filepath.Join(parent, "notify"),
		"BOARD_DB=",
		"TILLR_SQLITE_TRACE=",
		"TILLR_TRACE_DIR=",
		"TILLR_PAUSE_REQUEST=",
		"TILLR_SESSION_MODE=new",
		"TILLR_RESUME_PROMPT_FILE=",
	)
	seqOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("README sequence: %v\n%s", err, seqOut)
	}
	if raw, err := os.ReadFile(calls); !os.IsNotExist(err) {
		t.Fatalf("Git ran: %s (%v)", raw, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); !os.IsNotExist(err) {
		t.Fatalf("example became a repository: %v", err)
	}
	db := filepath.Join(root, ".tillr/state.db")
	s, err := store.OpenRead(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expected := map[string]string{"finding-confirmed": "confirmed", "finding-rejected": "rejected", "finding-inconclusive": "inconclusive"}
	verdicts := map[string]string{"confirmed": "done", "rejected": "not-done", "inconclusive": "blocked"}
	for id, state := range expected {
		raw := driveWithBinsOK(t, binaries, siblingBinaries["item"].Path(t), "show", "--store", db, "--item", id)
		var shown struct {
			Payload struct {
				State    string `json:"state"`
				Reason   string `json:"lifecycle_reason"`
				By       string `json:"lifecycle_by"`
				Event    int    `json:"event_seq"`
				Criteria []struct {
					ID    string `json:"criterion_id"`
					State string `json:"state"`
				} `json:"criteria"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &shown); err != nil {
			t.Fatal(err)
		}
		if shown.Payload.State != state || shown.Payload.Reason == "" || shown.Payload.By != "definition:recorded-verdict" || shown.Payload.Event == 0 || len(shown.Payload.Criteria) != 2 {
			whyCmd := exec.Command(drainPath, "why", "--root", root, "--store", db)
			whyCmd.Env = cmd.Env
			whyOut, _ := whyCmd.CombinedOutput()
			var runLogs strings.Builder
			for _, p := range []string{
				filepath.Join(root, ".tillr/items", id, "run-"+id+"-a1-n1.log"),
				filepath.Join(root, ".tillr/loop", "run-"+id+"-a1-n1", "run.stderr"),
			} {
				if data, rerr := os.ReadFile(p); rerr == nil && len(data) > 0 {
					rel, _ := filepath.Rel(root, p)
					runLogs.WriteString("=== " + rel + " ===\n")
					runLogs.Write(data)
					if data[len(data)-1] != '\n' {
						runLogs.WriteByte('\n')
					}
				}
			}
			t.Fatalf("outcome %s: %s\n--- tillr-drain why ---\n%s\n--- run logs ---\n%s\n--- README sequence output ---\n%s", id, raw, whyOut, runLogs.String(), seqOut)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			for _, criterion := range shown.Payload.Criteria {
				var count int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='item.verdict' AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.criterion_id')=? AND json_extract(payload,'$.verdict')=? AND length(json_extract(payload,'$.reason'))>0`, id, criterion.ID, verdicts[state]).Scan(&count); err != nil {
					return err
				}
				if count != 1 {
					t.Errorf("%s/%s: %d verdict events", id, criterion.ID, count)
				}
			}
			var count int
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='item.update' AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.state')=? AND json_extract(payload,'$.lifecycle_by')='definition:recorded-verdict'`, id, state).Scan(&count); err != nil {
				return err
			}
			if count != 1 {
				t.Errorf("%s: %d completion events", id, count)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{"confirmed", "rejected", "inconclusive", "repeat-of", "tooling-fault"} {
		raw := driveWithBinsOK(t, binaries, siblingBinaries["item"].Path(t), "list", "--store", db, "--state", state)
		var listed struct {
			Payload struct {
				Items []struct {
					State string `json:"state"`
				} `json:"items"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &listed); err != nil {
			t.Fatal(err)
		}
		want := 1
		if state == "repeat-of" || state == "tooling-fault" {
			want = 0
		}
		if len(listed.Payload.Items) != want {
			t.Fatalf("%s count: %s", state, raw)
		}
		for _, item := range listed.Payload.Items {
			if item.State != state {
				t.Fatalf("state filter: %s", raw)
			}
		}
	}
	// Both workflow nodes must have run once for each finding, in the item's plain lane.
	seen := map[string]int{}
	for id := range expected {
		raw, err := os.ReadFile(filepath.Join(root, ".tillr/items", id, "work", "stage-calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 {
			t.Fatalf("want two workflow calls for %s: %s", id, raw)
		}
		for _, line := range lines {
			var call struct {
				Item string `json:"item"`
				Node string `json:"node"`
				Cwd  string `json:"cwd"`
			}
			if err := json.Unmarshal([]byte(line), &call); err != nil {
				t.Fatal(err)
			}
			if call.Item != id || (call.Node != "reproduce" && call.Node != "investigate") || call.Cwd != filepath.Join(root, ".tillr/items", call.Item, "work") {
				t.Fatalf("workflow call: %s", line)
			}
			if call.Node == "investigate" && seen[call.Item+":reproduce"] != 1 {
				t.Fatalf("investigate ran before reproduce: %s", line)
			}
			seen[call.Item+":"+call.Node]++
		}
	}
	for id := range expected {
		for _, node := range []string{"reproduce", "investigate"} {
			if seen[id+":"+node] != 1 {
				t.Errorf("%s/%s did not run exactly once", id, node)
			}
		}
	}
}

func driveWithBinsOK(t *testing.T, binaries, path string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(path, args...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state"),
		"PATH="+binaries+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", filepath.Base(path), args, err, out)
	}
	return out
}

func writeForkSafe(path string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, data, perm)
}
