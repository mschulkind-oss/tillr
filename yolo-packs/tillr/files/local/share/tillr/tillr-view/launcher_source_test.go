package main_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceLauncherTillrViewResolvesAndRefusesForeignSlot(t *testing.T) {
	t.Parallel()
	launcher, err := filepath.Abs(filepath.Join("..", "..", "yolo-packs", "tillr", "programs", "tillr-view", "run"))
	if err != nil {
		t.Fatal(err)
	}
	launcherBytes, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatal(err)
	}

	home := viewScratch(t)
	checkoutA := viewScratch(t)
	checkoutB := viewScratch(t)
	for _, co := range []string{checkoutA, checkoutB} {
		if err := os.MkdirAll(filepath.Join(co, "tools", "tillr-view"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(co, "tools", "tillr-view", "go.mod"), []byte("module example.com/tillr-view\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(co, "tools", "tillr-view", "main.go"), []byte(filepath.Base(co)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(co, "yolo-packs", "tillr", "programs", "tillr-view", "run")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, launcherBytes, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goLog := filepath.Join(home, "go.log")
	goStub := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"" + goLog + "\"\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  v=$(cat \"$PWD/main.go\")\n" +
		"  printf '%s\\n' '#!/bin/sh' \"printf '%s\\\\n' '$v'\" > \"$3\"\n" +
		"  chmod +x \"$3\"\n" +
		"else exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{
		"HOME=" + home,
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"PATH=" + fakebin + ":" + os.Getenv("PATH"),
		"TILLR_SOURCE_ROOT=" + filepath.Join(checkoutA, "tools"),
	}

	// Cold build from checkoutA.
	cmd := exec.Command(launcher)
	cmd.Dir = home
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("cold build failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), " built") {
		t.Fatalf("expected built status on stderr, got:\n%s", stderr.String())
	}

	// Warm reuse starts 0 go processes. The reused status line is printed only under
	// TILLR_LAUNCHER_VERBOSE.
	_ = os.Remove(goLog)
	cmd = exec.Command(launcher)
	cmd.Dir = home
	cmd.Env = append(env, "TILLR_LAUNCHER_VERBOSE=1")
	stdout.Reset()
	stderr.Reset()
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("warm reuse failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), " reused") {
		t.Fatalf("expected reused status on stderr, got:\n%s", stderr.String())
	}
	if _, err := os.Stat(goLog); !os.IsNotExist(err) {
		t.Fatalf("warm reuse invoked go")
	}

	// Foreign-checkout slot refusal.
	foreignSlot := filepath.Join(fakebin, "tillr-view-foreign")
	if err := os.Symlink(filepath.Join(checkoutB, "yolo-packs", "tillr", "programs", "tillr-view", "run"), foreignSlot); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(foreignSlot)
	cmd.Dir = home
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected foreign slot refusal, got ok:\n%s", out)
	} else if !strings.Contains(string(out), "refusing launcher slot") {
		t.Fatalf("unexpected foreign slot output:\n%s", out)
	}
}
