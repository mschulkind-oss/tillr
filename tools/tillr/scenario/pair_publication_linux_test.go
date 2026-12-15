package scenario_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPairCheckPublicationCrash kills only the direct fixture drain while the
// hook is waiting after publication. Linux supplies abstract Unix sockets and
// /proc identity checks; the fixture filesystem must support hard links.
func TestPairCheckPublicationCrash(t *testing.T) {
	t.Parallel()
	const item = "pair-publish"
	p := newPairProject(t, item)
	check := p.check
	addr := &net.UnixAddr{Net: "unix", Name: "@pair-" + rand.Text()}
	listener, err := net.ListenUnix("unix", addr)
	check(err)
	defer listener.Close()
	check(listener.SetDeadline(time.Now().Add(2 * time.Minute)))
	check(os.WriteFile(filepath.Join(p.root, "publication-socket"), []byte(addr.Name), 0600))

	// Start the sibling directly, not the dispatcher or a process group. A
	// file keeps Wait independent of descriptors inherited by the hook.
	drain := filepath.Join(sharedBinDir, "tillr-drain")
	cmd := exec.Command(drain, p.loop[1:]...)
	cmd.Dir, cmd.Env = p.root, p.env
	log, err := os.Create(filepath.Join(p.base, "interrupted.log"))
	check(err)
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	check(cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Logf("interrupted loop: %s", p.read(log.Name()))
		}
	}()
	conn, err := listener.AcceptUnix()
	check(err)
	defer conn.Close()
	check(conn.SetDeadline(time.Now().Add(2 * time.Minute)))
	var right string
	check(json.NewDecoder(conn).Decode(&right))
	if right == "" {
		t.Fatal("missing publishing run")
	}

	dir := filepath.Join(p.root, ".tillr", item)
	target := filepath.Join(dir, "comparison.json")
	published, err := os.Open(target)
	check(err)
	defer published.Close()
	original, err := published.Stat()
	check(err)
	cut, err := io.ReadAll(published)
	check(err)
	var comparison []pairReceipt
	check(json.Unmarshal(cut, &comparison))
	show := func() pairPayload {
		t.Helper()
		var shown struct{ Payload pairPayload }
		check(json.Unmarshal(p.cli("item", "show", "--store", p.db, "--item", item), &shown))
		return shown.Payload
	}
	if shown := show(); shown.State != "queued" || len(shown.Criteria) != 1 || shown.Criteria[0].State != "" {
		t.Fatalf("premature completion: %+v", shown)
	}
	if _, err := os.Stat(filepath.Join(dir, "decision.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no decision at cut: %v", err)
	}

	// Count every allocation, finish, verdict and update. The only item in
	// this store is the interrupted pair. Track claims for its right run.
	history := func(phase string, want []string) []pairPayload {
		t.Helper()
		var kinds []string
		var rows []pairPayload
		for _, e := range p.snapshot(t, phase) {
			switch e.Kind {
			case "run.allocate", "run.finish", "item.verdict", "item.update", "drain.item-fault":
				if e.Payload.Item != item {
					t.Fatalf("unexpected %s: %+v", e.Kind, e.Payload)
				}
			case "drain.examination-claimed":
				if e.ObjectID != right {
					continue
				}
			case "drain.examination-released":
				if e.ObjectID != right || e.Payload.Cause != "reap" {
					continue
				}
			default:
				continue
			}
			kinds = append(kinds, e.Kind)
			rows = append(rows, e.Payload)
		}
		if !slices.Equal(kinds, want) {
			t.Fatalf("%s: events %v, want %v", phase, kinds, want)
		}
		return rows
	}
	prefix := []string{"run.allocate", "run.finish", "run.allocate", "run.finish", "drain.examination-claimed"}
	paused := history("paused", prefix)
	want := []pairReceipt{{item, "left", paused[0].Run, []int{1, 4}, 5, 7}, {item, "right", right, []int{2, 3}, 5, 5}}
	if !reflect.DeepEqual(comparison, want) {
		t.Fatalf("published %+v, want %+v", comparison, want)
	}
	for i, r := range want {
		a, f := paused[2*i], paused[2*i+1]
		if a.Node != r.Node || a.Run != r.Run || f.Node != r.Node || f.Run != r.Run || f.Backend != "command" || f.State != "exited" || f.Exit == nil || *f.Exit != 0 {
			t.Fatalf("expected successful %s: %+v %+v", r.Node, a, f)
		}
	}
	image, err := os.Stat(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
	check(err)
	expected, err := os.Stat(drain)
	check(err)
	if !os.SameFile(image, expected) || paused[4].PID != cmd.Process.Pid {
		t.Fatal("fixture drain does not own publishing examination")
	}
	check(cmd.Process.Kill())
	if err := cmd.Wait(); err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected killed fixture drain, got %v", err)
	}
	check(json.NewEncoder(conn).Encode("exit"))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("expected hook disconnect, got %d bytes, %v", n, err)
	}

	// Ordinary startup must reap and reclaim the same examination. There is
	// no retry authorization, fault clearance or second command attempt.
	p.cli(p.loop...)
	after := history("restarted", append(prefix, "drain.examination-released", "drain.examination-claimed", "item.verdict", "item.update"))
	if !reflect.DeepEqual(after[:len(prefix)], paused) || after[7].Verdict != "done" || after[8].State != "compared" || after[8].By != "definition:pair-check" {
		t.Fatalf("unexpected completion: %+v", after)
	}
	if !explainsPairReap(after[5].Evidence) {
		t.Fatalf("reap of %s did not explain the lost examination owner: %s", right, after[5].Evidence)
	}
	via := "doc:.tillr/" + item + "/decision.json"
	var evidence []string
	check(json.Unmarshal(after[7].Evidence, &evidence))
	if !slices.Equal(evidence, []string{via}) || after[8].Via != via {
		t.Fatalf("verdict evidence %v, update resolves_via %q, want %q", evidence, after[8].Via, via)
	}
	var decision struct {
		State    string
		Receipts []pairReceipt
	}
	check(json.Unmarshal(p.read(filepath.Join(dir, "decision.json")), &decision))
	if decision.State != "compared" || !reflect.DeepEqual(decision.Receipts, comparison) {
		t.Fatalf("decision does not match published pair: %+v", decision)
	}
	if shown := show(); shown.State != "compared" || len(shown.Criteria) != 1 || shown.Criteria[0].State != "done" {
		t.Fatalf("after restart: %+v", shown)
	}
	matches := strings.Fields(string(p.read(filepath.Join(dir, "matched"))))
	if len(matches) == 0 {
		t.Fatal("no hook matched the existing publication")
	}
	for _, run := range matches {
		if run != right {
			t.Fatalf("replayed %s instead of %s", run, right)
		}
	}
	current, err := os.Stat(target)
	check(err)
	if !os.SameFile(original, current) || !bytes.Equal(cut, p.read(target)) {
		t.Fatal("restart replaced or changed the published comparison")
	}
}

func explainsPairReap(raw json.RawMessage) bool {
	var explanation string
	if json.Unmarshal(raw, &explanation) != nil {
		return false
	}
	return strings.Contains(explanation, "examination lost its examiner") ||
		strings.Contains(explanation, "examination lost its loop owner")
}

func TestPairCheckReapEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      bool
	}{
		{"missing", "", false},
		{"malformed", `"examination lost its examiner`, false},
		{"null", `null`, false},
		{"array", `["examination lost its examiner"]`, false},
		{"blank", `" \t "`, false},
		{"unrelated", `"releasing examination claim"`, false},
		{"examiner", `"in-progress examination lost its examiner"`, true},
		{"owner", `"in-progress examination lost its loop owner"`, true},
	} {
		if got := explainsPairReap(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("%s: explainsPairReap(%q) = %t, want %t", tc.name, tc.raw, got, tc.want)
		}
	}
}
