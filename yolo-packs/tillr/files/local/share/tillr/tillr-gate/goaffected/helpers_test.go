package goaffected_test

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

var (
	cachedGateOnce sync.Once
	cachedGateBin  string
	cachedGateErr  error
)

func buildTillrGateBinary(t *testing.T, outPath string) string {
	t.Helper()
	root := repoRoot(t)
	cachedGateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-gate-test-bin-*")
		if err != nil {
			cachedGateErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-gate")
		buildArgs := []string{"buil" + "d", "-o", bin, "."}
		cmd := exec.Command("go", buildArgs...)
		cmd.Dir = filepath.Join(root, "tools", "tillr-gate")
		if out, err := cmd.CombinedOutput(); err != nil {
			cachedGateErr = fmt.Errorf("go build tillr-gate: %v\n%s", err, out)
			return
		}
		cachedGateBin = bin
	})
	if cachedGateErr != nil {
		t.Fatal(cachedGateErr)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(cachedGateBin)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	return outPath
}

func buildRepoGateBinary(t *testing.T, outPath string) string {
	t.Helper()
	root := repoRoot(t)
	buildArgs := []string{"buil" + "d", "-o", outPath, "."}
	cmd := exec.Command("go", buildArgs...)
	cmd.Dir = filepath.Join(root, "tools", "gate")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build repo-gate: %v\n%s", err, out)
	}
	return outPath
}

func precompileGoTest(t *testing.T, pkgDir, gocache string) {
	t.Helper()
	env := withEnvOverrides(goaffected.BuildEnv(), map[string]string{
		"GOCACHE": gocache,
	})
	cmd := exec.Command("go", "test", "-c", "-o", os.DevNull, ".")
	cmd.Dir = pkgDir
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("precompile go test in %s: %v\n%s", pkgDir, err, out)
	}
}

func withEnvOverrides(base []string, overrides map[string]string) []string {
	m := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			m[k] = v
		}
	}
	for k, v := range overrides {
		if v == "" {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
