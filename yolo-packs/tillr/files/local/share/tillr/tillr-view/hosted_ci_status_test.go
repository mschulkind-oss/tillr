package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestSnapshotOmitsHostedCIWithoutTargetsOrEvents(t *testing.T) {
	h := newServeHarness(t)
	code, env, raw := h.get("/api/v1/snapshot")
	if code != 200 {
		t.Fatalf("status = %d: %s", code, raw)
	}
	data, _ := env["data"].(map[string]any)
	if _, present := data["hosted_ci"]; present {
		t.Fatalf("snapshot must omit hosted_ci with no target or event: %s", raw)
	}
}

func TestSnapshotAndStatusShowHostedCIStatus(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
 (1700000000000,'drain.ci-run','ci-target','trunk','{"target":"trunk","conclusion":"success","commit_sha":"1111111111111111","workflow":"ci","run_id":"1","url":"https://ci.example/run/1"}'),
 (1700000001000,'drain.ci-run','ci-target','trunk','{"target":"trunk","conclusion":"failure","commit_sha":"2222222222222222","workflow":"ci","run_id":"2","url":"https://ci.example/run/2","failure_signature":"TestA"}'),
 (1700000002000,'drain.ci-probe-error','ci-target','pi-fork','{"target":"pi-fork","reason":"exit 1","exit_code":1,"observed_at":"2023-11-14T22:13:22Z"}')`)

	code, env, raw := h.get("/api/v1/snapshot")
	if code != 200 {
		t.Fatalf("status = %d: %s", code, raw)
	}
	data, _ := env["data"].(map[string]any)
	targets, _ := data["hosted_ci"].([]any)
	if len(targets) != 2 {
		t.Fatalf("want two hosted_ci targets, got %s", raw)
	}
	fork, _ := targets[0].(map[string]any)
	trunk, _ := targets[1].(map[string]any)
	if fork["target"] != "pi-fork" || trunk["target"] != "trunk" {
		t.Fatalf("targets are not sorted by name: %v", targets)
	}
	if trunk["conclusion"] != "failure" || trunk["commit_sha"] != "2222222222222222" || trunk["workflow"] != "ci" ||
		trunk["url"] != "https://ci.example/run/2" || trunk["failure_signature"] != "TestA" || trunk["probe_error"] != nil {
		t.Fatalf("trunk = %v", trunk)
	}
	if pe, _ := fork["probe_error"].(map[string]any); pe == nil || pe["reason"] != "exit 1" {
		t.Fatalf("pi-fork must carry its active probe error: %v", fork)
	}

	env2, exit := statusFace([]string{"--store", h.store, "--root", t.TempDir()})
	if exit != record.ExitOK {
		t.Fatalf("status exit %d", exit)
	}
	var payload statusPayload
	if err := json.Unmarshal(env2.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.HostedCI) != 2 {
		t.Fatalf("status hosted_ci = %+v (%s)", payload.HostedCI, env2.Payload)
	}
	text := statusText(payload)
	for _, want := range []string{
		"hosted ci trunk: failure (ci) at 222222222222, signature TestA, https://ci.example/run/2",
		"hosted ci pi-fork: no completed run recorded; probe error: exit 1 (exit 1)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("status text lacks %q:\n%s", want, text)
		}
	}
}
