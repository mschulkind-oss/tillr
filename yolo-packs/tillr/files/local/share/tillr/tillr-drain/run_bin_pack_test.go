package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDrainCurrentPackBinaryPropagatesTillrRunBin(t *testing.T) {
	t.Setenv("TILLR_RUN_BIN", "")

	srcRunBin, itemBin := faceSiblingBins(t)
	itemID := "item_pack_run_bin"
	root, _, storePath, tmpl := newFaceLoopRepo(t, "", faceItemRecord(itemID, "in-queue", ""))

	cacheDir := scratch(t, "cache")
	const hash16 = "0123456789abcdef"
	copiedDrainBin := filepath.Join(cacheDir, "current-tillr-drain-"+hash16)
	runBin := filepath.Join(cacheDir, "current-tillr-run-"+hash16)

	copyExecBinary(t, drainBin(t), copiedDrainBin)
	copyExecBinary(t, srcRunBin, runBin)

	scripts := scratch(t, "scripts")
	observed := filepath.Join(scripts, "observed.txt")
	adapter := writeExecScript(t, scripts, "adapter.sh", fmt.Sprintf(`
printf '%%s' "${TILLR_RUN_BIN:-}" > %q
printf 'work\n' > change.txt
git add change.txt
git commit -q -m "work for %s"
printf 'RESULT: done\n'
`, observed, itemID))
	writeFile(t, filepath.Join(scripts, "pause-kind"), "stops-where-it-stands\n")
	writeFile(t, filepath.Join(scripts, "ending-capability"), "footer\n")
	passStub := writeExecScript(t, scripts, "pass.sh", `exit 0`)
	landStub := writeFaceLandStub(t, scripts, root, storePath)
	policyPath := writeFaceAdapterPolicy(t, adapter)

	cmd := exec.Command(copiedDrainBin,
		"loop",
		"--root", root,
		"--store", storePath,
		"--policy", policyPath,
		"--item-bin", itemBin,
		"--brief-template", tmpl,
		"--gate", passStub,
		"--land", landStub,
		"--verdict", passStub,
		"--replay", "",
		"--rolling", "",
		"--fixer-gate", passStub,
		"--lanes", "1",
		"--no-notify",
		"--fallback-poll", "50ms",
		"--exit-when-drained",
	)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s loop failed: %v\n%s", copiedDrainBin, err, outBytes)
	}

	raw, err := os.ReadFile(observed)
	if err != nil {
		t.Fatalf("reading adapter observation: %v\nloop output:\n%s", err, outBytes)
	}
	if got := strings.TrimSpace(string(raw)); got != runBin {
		t.Fatalf("adapter TILLR_RUN_BIN = %q, want %q", got, runBin)
	}
}

func copyExecBinary(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("reading %s: %v", src, err)
	}
	if err := os.WriteFile(dst, raw, 0o755); err != nil {
		t.Fatalf("writing %s: %v", dst, err)
	}
}
