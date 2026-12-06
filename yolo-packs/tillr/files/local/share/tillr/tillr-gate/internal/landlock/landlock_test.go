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
	pol := BuildPolicy(PolicyOptions{
		RepoRoot:         dir,
		PackageDirs:      []string{"mod/pkg"},
		ModuleRoots:      []string{"mod"},
		ReadPaths:        []string{"docs/guide.md"},
		BuildDirs:        []string{"mod/cmd/tool"},
		ScratchDir:       filepath.Join(dir, "scratch"),
		GoCacheDir:       filepath.Join(dir, "gocache"),
		AllowLoopbackTCP: true,
	})
	if err := WritePolicy(polPath, pol); err != nil {
		t.Fatalf("WritePolicy: %v", err)
	}
	got, err := ReadPolicy(polPath)
	if err != nil {
		t.Fatalf("ReadPolicy: %v", err)
	}
	if !got.AllowLoopbackTCP || len(got.ReadWrite) < 2 || len(got.ReadOnly) == 0 {
		t.Fatalf("unexpected round-trip policy: %+v", got)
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
		default:
			t.Fatalf("unknown probe %q", probe)
		}
		return
	}

	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	pkgDir := filepath.Join(root, "mod", "pkg")
	allowedDir := filepath.Join(root, "shared")
	deniedDir := filepath.Join(root, "secret")
	for _, d := range []string{scratch, pkgDir, allowedDir, deniedDir} {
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

	for _, probe := range []string{"allowed_read", "undeclared_read", "dev_full", "loopback_httptest", "unix_socket", "non_loopback_tcp"} {
		t.Run(probe, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestLandlockEnforcesFilesystemAndNetworkBoundaries$")
			cmd.Env = append(os.Environ(),
				"LANDLOCK_TEST_PROBE="+probe,
				PolicyEnv+"="+polPath,
				"PROBE_ALLOWED_FILE="+allowedFile,
				"PROBE_DENIED_FILE="+deniedFile,
				"PROBE_SCRATCH="+scratch,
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
