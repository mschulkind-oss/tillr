package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangeGoTestDeclarationsKeepBuildLimits(t *testing.T) {
	root, _ := loadTestContext(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nprintf '%s' \"$GOFLAGS\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gate-adapters-test", "gate-budget-test", "tree-checks-test", "change-checks-test"} {
		t.Run(id, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(root, "tools/gate/checks", id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var decl struct{ Command []string }
			if err := json.Unmarshal(data, &decl); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(decl.Command[0], decl.Command[1:]...)
			cmd.Dir = root
			cmd.Env = []string{"PATH=" + bin, "GOFLAGS=-p=1 -mod=readonly"}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "-p=1 -mod=readonly -trimpath" {
				t.Fatalf("expected inherited limits plus trimpath: %q, err=%v", out, err)
			}
		})
	}
}
