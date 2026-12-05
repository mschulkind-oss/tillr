package policy

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDeriveProbePlanResolvesRelativeAdapterInConsumerRepo(t *testing.T) {
	dir := t.TempDir()
	installRoot := filepath.Join(dir, "install")
	installed := filepath.Join(installRoot, "tillr-run", "backends", "claude", "run-claude")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)

	// Consumer repository without tools/tillr-run/.
	consumer := filepath.Join(dir, "consumer")
	if err := os.MkdirAll(consumer, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, rel := range []string{"tools/tillr-run/backends/claude/run-claude", "./tools/tillr-run/backends/claude/run-claude"} {
		p := &Policy{
			Root:           consumer,
			DefaultBackend: "claude",
			Backends: map[string]Backend{
				"claude": {Adapter: rel, Model: "claude-test"},
			},
		}
		argv, prov, err := DeriveProbePlan(ctx, "", consumer, "claude", "", p)
		if err != nil {
			t.Fatalf("consumer %s: DeriveProbePlan error: %v", rel, err)
		}
		if len(argv) == 0 || argv[0] != installed {
			t.Fatalf("consumer %s: argv[0] = %q, want %q (argv=%v)", rel, argv[0], installed, argv)
		}
		if prov.InputsDigest == "" {
			t.Fatalf("consumer %s: expected non-empty InputsDigest", rel)
		}
	}

	// Executing the derived probe in the consumer repo succeeds.
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	p := &Policy{
		Root:           consumer,
		DefaultBackend: "claude",
		Backends: map[string]Backend{
			"claude": {Adapter: "tools/tillr-run/backends/claude/run-claude", Model: "claude-test"},
		},
	}
	if err := ProbeBackendDerivedWith(ctx, storePath, consumer, "claude", "", p, nil); err != nil {
		t.Fatalf("ProbeBackendDerivedWith in consumer repo failed: %v", err)
	}

	// Changing the installed adapter updates InputsDigest from DeriveProbePlan.
	_, provBefore, err := DeriveProbePlan(ctx, "", consumer, "claude", "", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n# v2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, provAfter, err := DeriveProbePlan(ctx, "", consumer, "claude", "", p)
	if err != nil {
		t.Fatal(err)
	}
	if provBefore.InputsDigest == provAfter.InputsDigest {
		t.Fatalf("expected InputsDigest to change when installed adapter changed (%q)", provBefore.InputsDigest)
	}

	// When root carries tools/tillr-run/backends/..., the local adapter wins even with TILLR_INSTALL_ROOT set.
	trunk := filepath.Join(dir, "trunk")
	trunkAdapter := filepath.Join(trunk, "tools", "tillr-run", "backends", "claude", "run-claude")
	if err := os.MkdirAll(filepath.Dir(trunkAdapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trunkAdapter, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	trunkPolicy := &Policy{
		Root:           trunk,
		DefaultBackend: "claude",
		Backends: map[string]Backend{
			"claude": {Adapter: "tools/tillr-run/backends/claude/run-claude", Model: "claude-test"},
		},
	}
	argv, _, err := DeriveProbePlan(ctx, "", trunk, "claude", "", trunkPolicy)
	if err != nil {
		t.Fatalf("trunk DeriveProbePlan error: %v", err)
	}
	if len(argv) == 0 || argv[0] != trunkAdapter {
		t.Fatalf("trunk: argv[0] = %q, want %q", argv[0], trunkAdapter)
	}
	_ = run.Backend{}
}
