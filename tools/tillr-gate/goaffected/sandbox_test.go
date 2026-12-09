//go:build linux

package goaffected_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
)

func setupLandlockFixtureRepo(t *testing.T) (repo string) {
	t.Helper()
	root := t.TempDir()
	repo = filepath.Join(root, "repo")
	for _, d := range []string{
		filepath.Join(repo, "tools", "gate"),
		filepath.Join(repo, "tools", "tillr-moda", "pkgok"),
		filepath.Join(repo, "tools", "tillr-moda", "pkgbad"),
		filepath.Join(repo, "tools", "tillr-moda", "cmd", "allowedtool"),
		filepath.Join(repo, "tools", "tillr-moda", "cmd", "secrettool"),
		filepath.Join(repo, "shared"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "go.mod"), []byte("module example.com/moda\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "shared", "declared.txt"), []byte("declared-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "shared", "secret.txt"), []byte("secret-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "pkgbad", "sibling.txt"), []byte("sibling-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "cmd", "allowedtool", "main.go"), []byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"allowed-tool-ok\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "cmd", "secrettool", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	edgesJSON := `{
  "example.com/moda/pkgok": {
    "reads": ["shared/declared.txt"],
    "builds": ["example.com/moda/cmd/allowedtool"]
  }
}
`
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte(edgesJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runGitCmd := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGitCmd("init", "-q")
	runGitCmd("config", "user.name", "Fixture")
	runGitCmd("config", "user.email", "fixture@example.com")
	runGitCmd("add", ".")
	runGitCmd("commit", "-qm", "init")
	return repo
}

func TestGoAffectedLandlockSandboxEnforcesReadsBuildsAndNetwork(t *testing.T) {
	if !landlock.Available() {
		t.Skip("landlock not available on this kernel")
	}

	repo := setupLandlockFixtureRepo(t)

	// 1. Package with declared reads, declared child go build, loopback httptest, and Unix domain socket passes.
	okTest := `package pkgok

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDeclaredAndLoopbackAndUnixSucceed(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "shared", "declared.txt"))
	if err != nil {
		t.Fatalf("declared read failed: %v", err)
	}
	if string(data) != "declared-content" {
		t.Fatalf("unexpected content: %q", string(data))
	}

	bin := filepath.Join(t.TempDir(), "allowedtool")
	bcmd := exec.Command("go", "buil"+"d", "-o", bin, "../cmd/allowedtool")
	if out, err := bcmd.CombinedOutput(); err != nil {
		t.Fatalf("declared child go build failed: %v\n%s", err, out)
	}
	if out, err := exec.Command(bin).CombinedOutput(); err != nil || !strings.Contains(string(out), "allowed-tool-ok") {
		t.Fatalf("built tool run failed: %v\n%s", err, out)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("loopback httptest failed: %v", err)
	}
	_ = resp.Body.Close()

	sockDir := t.TempDir()
	t.Chdir(sockDir)
	ln, err := net.Listen("unix", "u.sock")
	if err != nil {
		t.Fatalf("unix listen failed: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, aerr := ln.Accept()
		if aerr == nil {
			_ = c.Close()
		}
	}()
	c, err := net.Dial("unix", "u.sock")
	if err != nil {
		t.Fatalf("unix dial failed: %v", err)
	}
	_ = c.Close()
}

func TestUndeclaredSiblingOpenFailsEACCES(t *testing.T) {
	_, err := os.Open(filepath.Join("..", "pkgbad", "sibling.txt"))
	if !errors.Is(err, syscall.EACCES) {
		t.Fatalf("expected EACCES on undeclared sibling open, got: %v", err)
	}
}

func TestUndeclaredChildGoBuildFailsEACCES(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "secrettool")
	cmd := exec.Command("go", "buil"+"d", "-o", bin, "../cmd/secrettool")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected undeclared child go build to fail under Landlock")
	}
	if !strings.Contains(strings.ToLower(string(out)), "permission denied") {
		t.Fatalf("expected permission denied (EACCES) from undeclared go build, got: %v\n%s", err, out)
	}
}

func TestNonLoopbackTCPDialFailsEACCES(t *testing.T) {
	if _, err := net.Dial("tcp", "192.0.2.1:80"); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("expected EACCES on non-loopback TCP dial, got: %v", err)
	}
}
`
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "pkgok", "pkgok_test.go"), []byte(okTest), 0o644); err != nil {
		t.Fatal(err)
	}

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				ImportPath: "example.com/moda/pkgok",
				Module:     "tools/tillr-moda",
				DirRel:     "tools/tillr-moda/pkgok",
			},
		},
	}
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		DisableProgress: true,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc != 0 {
		t.Fatalf("RunSelectedTests failed (rc=%d):\n%s", rc, out)
	}

	// 2. A test that attempts an undeclared sibling open and expects it to succeed fails loudly with EACCES.
	badTest := `package pkgok
import (
	"os"
	"path/filepath"
	"testing"
)
func TestReadsUndeclaredSibling(t *testing.T) {
	if _, err := os.ReadFile(filepath.Join("..", "pkgbad", "sibling.txt")); err != nil {
		t.Fatalf("open failed: %v", err)
	}
}
`
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "pkgok", "pkgok_test.go"), []byte(badTest), 0o644); err != nil {
		t.Fatal(err)
	}
	rcFail, outFail, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		DisableProgress: true,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v", err)
	}
	if rcFail == 0 || !strings.Contains(strings.ToLower(outFail), "permission denied") {
		t.Fatalf("expected rc!=0 and permission denied (EACCES), got rc=%d:\n%s", rcFail, outFail)
	}
}

func TestGoAffectedWithoutLandlockRunsCleanlyAndSkipsSharedVerdicts(t *testing.T) {
	repo := setupLandlockFixtureRepo(t)

	okTest := `package pkgok
import "testing"
func TestPlain(t *testing.T) {}
`
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-moda", "pkgok", "pkgok_test.go"), []byte(okTest), 0o644); err != nil {
		t.Fatal(err)
	}

	verdictsOut := filepath.Join(t.TempDir(), "verdicts.json")
	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				ImportPath: "example.com/moda/pkgok",
				Module:     "tools/tillr-moda",
				DirRel:     "tools/tillr-moda/pkgok",
			},
		},
	}
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:          true,
		LandlockAvailable: func() bool { return false },
		VerdictsOut:       verdictsOut,
		DisableProgress:   true,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc != 0 {
		t.Fatalf("expected rc=0 when Landlock is unavailable, got %d:\n%s", rc, out)
	}
	if _, statErr := os.Stat(verdictsOut); !os.IsNotExist(statErr) {
		t.Fatalf("expected un-sandboxed run not to write verdicts store %s (statErr=%v)", verdictsOut, statErr)
	}

	if goaffected.ShouldWriteSharedVerdicts(false) {
		t.Fatal("ShouldWriteSharedVerdicts(false) = true, want false")
	}
	t.Setenv("TILLR_RUN_ID", "run-123")
	if goaffected.ShouldWriteSharedVerdicts(true) {
		t.Fatal("ShouldWriteSharedVerdicts(true) with TILLR_RUN_ID set = true, want false")
	}
	t.Setenv("TILLR_RUN_ID", "")
	if !goaffected.ShouldWriteSharedVerdicts(true) {
		t.Fatal("ShouldWriteSharedVerdicts(true) with TILLR_RUN_ID unset = false, want true")
	}
}

func TestGoAffectedLandlockSandboxDoesNotPoisonSharedGoCache(t *testing.T) {
	if !landlock.Available() {
		t.Skip("landlock not available on this kernel")
	}

	repo := setupLandlockFixtureRepo(t)
	modDir := filepath.Join(repo, "tools", "tillr-moda")

	// Add a real Go package in undeclared sibling pkgbad so both `go list` and `go test`
	// exercise modindex on pkgbad and cmd/secrettool.
	if err := os.WriteFile(filepath.Join(modDir, "pkgbad", "bad.go"), []byte("package pkgbad\n\nfunc Value() int { return 42 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "pkgbad", "bad_test.go"), []byte("package pkgbad\n\nimport \"testing\"\n\nfunc TestBadOK(t *testing.T) {\n\tif Value() != 42 {\n\t\tt.Fatal(\"unexpected value\")\n\t}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sharedGoCache := t.TempDir()
	hostGoCache := strings.TrimSpace(os.Getenv("GOCACHE"))
	if hostGoCache == "" || hostGoCache == "off" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			hostGoCache = strings.TrimSpace(string(out))
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	outerOverlay := ""
	if hostGoCache != "" && hostGoCache != "off" {
		outerOverlay = landlock.QuotedGoCacheOverlayCommand(exe, hostGoCache, sharedGoCache)
	}
	t.Setenv("GOCACHE", sharedGoCache)
	t.Setenv("GOCACHEPROG", outerOverlay)

	probeTest := `package pkgok

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUndeclaredGoListAndBuildDoNotPoisonSharedCache(t *testing.T) {
	if gc := os.Getenv("GOCACHE"); gc == "" || gc == os.Getenv("FIXTURE_SHARED_GOCACHE") {
		t.Fatalf("expected child GOCACHE to be isolated from shared cache, got %q", gc)
	}
	if prog := os.Getenv("GOCACHEPROG"); !strings.Contains(prog, "gocache-overlay") {
		t.Fatalf("expected child GOCACHEPROG to use gocache-overlay, got %q", prog)
	}

	listOut, listErr := exec.Command("go", "list", "../pkgbad").CombinedOutput()
	if listErr == nil {
		t.Fatalf("expected undeclared go list ../pkgbad to fail under Landlock, got:\n%s", listOut)
	}
	if !strings.Contains(strings.ToLower(string(listOut)), "permission denied") {
		t.Fatalf("expected permission denied from undeclared go list, got: %v\n%s", listErr, listOut)
	}

	bin := filepath.Join(t.TempDir(), "secrettool")
	buildOut, buildErr := exec.Command("go", "buil"+"d", "-o", bin, "../cmd/secrettool").CombinedOutput()
	if buildErr == nil {
		t.Fatalf("expected undeclared go build ../cmd/secrettool to fail under Landlock, got:\n%s", buildOut)
	}
	if !strings.Contains(strings.ToLower(string(buildOut)), "permission denied") {
		t.Fatalf("expected permission denied from undeclared go build, got: %v\n%s", buildErr, buildOut)
	}
}
`
	if err := os.WriteFile(filepath.Join(modDir, "pkgok", "pkgok_test.go"), []byte(probeTest), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_SHARED_GOCACHE", sharedGoCache)

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				ImportPath: "example.com/moda/pkgok",
				Module:     "tools/tillr-moda",
				DirRel:     "tools/tillr-moda/pkgok",
			},
		},
	}
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Landlock:        true,
		DisableProgress: true,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc != 0 {
		t.Fatalf("RunSelectedTests failed (rc=%d):\n%s", rc, out)
	}

	// Verify the shared GOCACHE has zero poisoned modindex "permission denied" entries.
	// Modindex entries begin with "go index v"; checking that prefix avoids false
	// positives on compiled stdlib archives or pkgok.test containing the string literal.
	if walkErr := filepath.WalkDir(sharedGoCache, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), "-d") {
			return err
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.HasPrefix(string(raw), "go index v") && strings.Contains(strings.ToLower(string(raw)), "permission denied") {
			t.Errorf("shared GOCACHE modindex entry %s was poisoned with permission denied", path)
		}
		return nil
	}); walkErr != nil {
		t.Fatalf("walk shared GOCACHE: %v", walkErr)
	}

	// Verify subsequent un-Landlocked go list (direct on sharedGoCache) and go test
	// (reading sharedGoCache first) succeed cleanly without [setup failed].
	listCmd := exec.Command("go", "list", "./pkgbad", "./cmd/secrettool")
	listCmd.Dir = modDir
	listCmd.Env = append(os.Environ(), "GOCACHE="+sharedGoCache, "GOCACHEPROG=")
	if cmdOut, cmdErr := listCmd.CombinedOutput(); cmdErr != nil || strings.Contains(string(cmdOut), "[setup failed]") {
		t.Fatalf("post-Landlock un-sandboxed go list failed: %v\n%s", cmdErr, cmdOut)
	}

	testCmd := exec.Command("go", "test", "-count=1", "./pkgbad")
	testCmd.Dir = modDir
	testCmd.Env = append(os.Environ(), "GOCACHE="+sharedGoCache, "GOCACHEPROG="+outerOverlay)
	if cmdOut, cmdErr := testCmd.CombinedOutput(); cmdErr != nil || strings.Contains(string(cmdOut), "[setup failed]") {
		t.Fatalf("post-Landlock un-sandboxed go test failed: %v\n%s", cmdErr, cmdOut)
	}
}
