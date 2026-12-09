//go:build linux

package landlock

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestLandlockABIVersionAndPolicyRoundTrip(t *testing.T) {
	if !Available() {
		t.Skip("landlock not available on this kernel")
	}
	if abi := ABIVersion(); abi < 1 {
		t.Fatalf("ABIVersion() = %d, want >= 1", abi)
	}
	dir := t.TempDir()
	polPath := filepath.Join(dir, "policy.json")
	scratch := filepath.Join(dir, "scratch")
	goCache := filepath.Join(dir, "gocache")
	exe := filepath.Join(dir, "tillr-gate")
	pol := BuildPolicy(PolicyOptions{
		RepoRoot:         dir,
		PackageDirs:      []string{"mod/pkg"},
		ModuleRoots:      []string{"mod"},
		ReadPaths:        []string{"docs/guide.md"},
		BuildDirs:        []string{"mod/cmd/tool"},
		ScratchDir:       scratch,
		GoCacheDir:       goCache,
		ExePath:          exe,
		AllowLoopbackTCP: true,
	})
	if err := WritePolicy(polPath, pol); err != nil {
		t.Fatalf("WritePolicy: %v", err)
	}
	got, err := ReadPolicy(polPath)
	if err != nil {
		t.Fatalf("ReadPolicy: %v", err)
	}
	if !got.AllowLoopbackTCP || !slices.Contains(got.ReadWrite, scratch) || len(got.ReadOnly) == 0 {
		t.Fatalf("unexpected round-trip policy: %+v", got)
	}
	if slices.Contains(got.ReadWrite, goCache) || !slices.Contains(got.ReadOnly, goCache) {
		t.Fatalf("GoCacheDir must be ReadOnly (never ReadWrite): rw=%v ro=%v", got.ReadWrite, got.ReadOnly)
	}
	wantPrivate := filepath.Join(scratch, "go-cache")
	if got.ChildEnv["GOCACHE"] != wantPrivate {
		t.Fatalf("round-trip ChildEnv[GOCACHE] = %q, want %q", got.ChildEnv["GOCACHE"], wantPrivate)
	}
	if got.ChildEnv["GOCACHEPROG"] != QuotedGoCacheOverlayCommand(exe, goCache, wantPrivate) {
		t.Fatalf("round-trip ChildEnv[GOCACHEPROG] = %q", got.ChildEnv["GOCACHEPROG"])
	}
}

func TestLandlockEnforcesFilesystemAndNetworkBoundaries(t *testing.T) {
	if !Available() {
		t.Skip("landlock not available on this kernel")
	}

	// Child-process mode: apply policy from env and run the requested probe.
	if probe := os.Getenv("LANDLOCK_TEST_PROBE"); probe != "" {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		polPath := os.Getenv(PolicyEnv)
		pol, err := ReadPolicy(polPath)
		if err != nil {
			t.Fatalf("ReadPolicy: %v", err)
		}
		if err := Apply(pol); err != nil {
			t.Fatalf("Apply: %v", err)
		}

		switch probe {
		case "allowed_read":
			data, err := os.ReadFile(os.Getenv("PROBE_ALLOWED_FILE"))
			if err != nil {
				t.Fatalf("expected declared read to succeed: %v", err)
			}
			if string(data) != "declared-ok" {
				t.Fatalf("unexpected content: %q", string(data))
			}
		case "undeclared_read":
			_, err := os.Open(os.Getenv("PROBE_DENIED_FILE"))
			if !errors.Is(err, syscall.EACCES) {
				t.Fatalf("expected EACCES for undeclared sibling file, got: %v", err)
			}
		case "loopback_httptest":
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "loopback-ok")
			}))
			defer srv.Close()
			resp, err := http.Get(srv.URL)
			if err != nil {
				t.Fatalf("expected loopback httptest to succeed: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(body) != "loopback-ok" {
				t.Fatalf("unexpected body: %q", string(body))
			}
		case "unix_socket":
			t.Chdir(os.Getenv("PROBE_SCRATCH"))
			ln, err := net.Listen("unix", "probe.sock")
			if err != nil {
				t.Fatalf("expected unix listen to succeed: %v", err)
			}
			defer func() { _ = ln.Close() }()
			done := make(chan error, 1)
			go func() {
				c, aerr := ln.Accept()
				if aerr == nil {
					_, _ = c.Write([]byte("unix-ok"))
					_ = c.Close()
				}
				done <- aerr
			}()
			c, err := net.Dial("unix", "probe.sock")
			if err != nil {
				t.Fatalf("expected unix dial to succeed: %v", err)
			}
			buf := make([]byte, 16)
			n, _ := c.Read(buf)
			_ = c.Close()
			if aerr := <-done; aerr != nil {
				t.Fatalf("accept: %v", aerr)
			}
			if string(buf[:n]) != "unix-ok" {
				t.Fatalf("unexpected unix response: %q", string(buf[:n]))
			}
		case "dev_full":
			f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
			if err != nil {
				t.Fatalf("expected /dev/full open to succeed: %v", err)
			}
			defer func() { _ = f.Close() }()
			if _, err := f.Write([]byte("x")); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("expected ENOSPC writing /dev/full, got: %v", err)
			}
		case "non_loopback_tcp":
			if !SupportsNetwork() {
				t.Skip("landlock ABI v4+ not available")
			}
			_, err := net.Dial("tcp", "192.0.2.1:80")
			if !errors.Is(err, syscall.EACCES) {
				t.Fatalf("expected EACCES for non-loopback TCP dial, got: %v", err)
			}
		case "gocache_write_denied":
			err := os.WriteFile(filepath.Join(os.Getenv("PROBE_GOCACHE"), "poison-d"), []byte("x"), 0o644)
			if !errors.Is(err, syscall.EACCES) {
				t.Fatalf("expected EACCES writing to shared GoCacheDir, got: %v", err)
			}
		default:
			t.Fatalf("unknown probe %q", probe)
		}
		return
	}

	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	goCache := filepath.Join(root, "gocache")
	pkgDir := filepath.Join(root, "mod", "pkg")
	allowedDir := filepath.Join(root, "shared")
	deniedDir := filepath.Join(root, "secret")
	for _, d := range []string{scratch, goCache, pkgDir, allowedDir, deniedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	allowedFile := filepath.Join(allowedDir, "allowed.txt")
	deniedFile := filepath.Join(deniedDir, "secret.txt")
	if err := os.WriteFile(allowedFile, []byte("declared-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deniedFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	pol := BuildPolicy(PolicyOptions{
		RepoRoot:         root,
		PackageDirs:      []string{"mod/pkg", wd},
		ReadPaths:        []string{"shared/allowed.txt"},
		ScratchDir:       scratch,
		GoCacheDir:       goCache,
		AllowLoopbackTCP: true,
	})
	polPath := filepath.Join(scratch, "policy.json")
	if err := WritePolicy(polPath, pol); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, probe := range []string{"allowed_read", "undeclared_read", "dev_full", "loopback_httptest", "unix_socket", "non_loopback_tcp", "gocache_write_denied"} {
		t.Run(probe, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestLandlockEnforcesFilesystemAndNetworkBoundaries$")
			cmd.Env = append(os.Environ(),
				"LANDLOCK_TEST_PROBE="+probe,
				PolicyEnv+"="+polPath,
				"PROBE_ALLOWED_FILE="+allowedFile,
				"PROBE_DENIED_FILE="+deniedFile,
				"PROBE_SCRATCH="+scratch,
				"PROBE_GOCACHE="+goCache,
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				if strings.Contains(string(out), "SKIP") {
					t.Skip(string(out))
				}
				t.Fatalf("probe %s failed: %v\n%s", probe, err, string(out))
			}
		})
	}
}

func TestMergeChildEnvReplacesInPlaceWithoutDuplicates(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"GOCACHE=/shared/cache",
		"GOCACHE=/duplicate/cache",
		"GOCACHEPROG=/old/prog",
	}
	got := mergeChildEnv(base, map[string]string{
		"GOCACHE":     "/scratch/go-cache",
		"GOCACHEPROG": "",
		"NEW_VAR":     "1",
	})
	want := []string{
		"PATH=/usr/bin",
		"GOCACHE=/scratch/go-cache",
		"GOCACHEPROG=",
		"NEW_VAR=1",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("mergeChildEnv = %v, want %v", got, want)
	}
}
