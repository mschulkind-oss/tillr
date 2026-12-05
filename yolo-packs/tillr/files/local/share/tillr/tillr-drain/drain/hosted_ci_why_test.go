package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func appendCIEvent(t *testing.T, storePath, kind, target string, payload map[string]any) {
	t.Helper()
	payload["target"] = target
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "ci-target", ObjectID: &target, Payload: body, At: time.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWhyOmitsHostedCIWithoutTargetsOrEvents(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	storePath := fixture(t)
	pol := policy(t, "/bin/true")
	code, out := invoke(t, "why", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 || strings.Contains(string(out), "hosted ci") {
		t.Fatalf("why must say nothing of hosted CI without targets or events: code=%d\n%s", code, out)
	}
	code, out = invoke(t, "why", "--json", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 || strings.Contains(string(out), "hosted_ci") {
		t.Fatalf("why --json must omit hosted_ci: code=%d\n%s", code, out)
	}
}

func TestWhyShowsHostedCIStatusPerTarget(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	storePath := fixture(t)
	pol := policy(t, "/bin/true")
	appendCIEvent(t, storePath, "drain.ci-run", "trunk", map[string]any{
		"conclusion": "success", "commit_sha": "1111111111111111", "workflow": "ci", "run_id": "1", "url": "https://ci.example/run/1",
	})
	appendCIEvent(t, storePath, "drain.ci-run", "trunk", map[string]any{
		"conclusion": "failure", "commit_sha": "2222222222222222", "workflow": "ci", "run_id": "2",
		"url": "https://ci.example/run/2", "failure_signature": "TestA",
	})
	appendCIEvent(t, storePath, "drain.ci-probe-error", "pi-fork", map[string]any{"reason": "exit 1", "exit_code": 1})
	appendCIEvent(t, storePath, "drain.ci-run", "healed", map[string]any{"conclusion": "success", "commit_sha": "3333333333333333", "workflow": "ci", "run_id": "3"})
	appendCIEvent(t, storePath, "drain.ci-probe-error", "healed", map[string]any{"reason": "exit 1", "exit_code": 1})
	appendCIEvent(t, storePath, "drain.ci-probe-ok", "healed", map[string]any{})

	code, out := invoke(t, "why", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why exited %d: %s", code, out)
	}
	text := string(out)
	for _, want := range []string{
		"hosted ci trunk: failure (ci) at 222222222222, signature TestA, https://ci.example/run/2",
		"hosted ci pi-fork: no completed run recorded; probe error: exit 1 (exit 1)",
		"hosted ci healed: success (ci) at 333333333333",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("why text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hosted ci healed: success (ci) at 333333333333; probe error") {
		t.Fatalf("a recovered probe must not show as an active error:\n%s", text)
	}

	code, out = invoke(t, "why", "--json", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("why --json exited %d: %s", code, out)
	}
	var got struct {
		HostedCI []struct {
			Target           string `json:"target"`
			Conclusion       string `json:"conclusion"`
			CommitSHA        string `json:"commit_sha"`
			Workflow         string `json:"workflow"`
			URL              string `json:"url"`
			FailureSignature string `json:"failure_signature"`
			ProbeError       *struct {
				Reason string `json:"reason"`
			} `json:"probe_error"`
		} `json:"hosted_ci"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if len(got.HostedCI) != 3 || got.HostedCI[0].Target != "healed" || got.HostedCI[1].Target != "pi-fork" || got.HostedCI[2].Target != "trunk" {
		t.Fatalf("want three sorted targets, got %+v", got.HostedCI)
	}
	trunk := got.HostedCI[2]
	if trunk.Conclusion != "failure" || trunk.CommitSHA != "2222222222222222" || trunk.Workflow != "ci" || trunk.URL != "https://ci.example/run/2" || trunk.FailureSignature != "TestA" || trunk.ProbeError != nil {
		t.Fatalf("trunk status = %+v", trunk)
	}
	if got.HostedCI[1].ProbeError == nil || got.HostedCI[0].ProbeError != nil {
		t.Fatalf("probe error state wrong: %+v", got.HostedCI)
	}
}

func TestWhyShowsConfiguredHostedCITargetWithoutEvents(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	storePath := fixture(t)
	pol := policy(t, "/bin/true")
	toml := "[[ci.target]]\nname = \"trunk\"\npublished_ref = \"refs/tillr/published/origin/main\"\ncommand = [\"true\"]\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, "why", "--store", storePath, "--root", root, "--policy", pol, "--lanes", "lane-1")
	if code != 0 || !strings.Contains(string(out), "hosted ci trunk: no completed run recorded") {
		t.Fatalf("a configured target shows before any event: code=%d\n%s", code, out)
	}
}
