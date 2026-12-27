package pprofsock

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"
)

func shortTempRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "ps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func TestServerServesPprofAndRemovesSocket(t *testing.T) {
	root := shortTempRoot(t)
	s, err := Start(root)
	if err != nil {
		t.Fatal(err)
	}
	path := s.Path()
	if !isAbstractSocket(path) {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode %o", info.Mode().Perm())
		}
	}
	client := Client(path)
	for _, endpoint := range []string{"goroutine", "profile"} {
		u := url.URL{Scheme: "http", Host: "localhost", Path: "/debug/pprof/" + endpoint}
		if endpoint == "profile" {
			u.RawQuery = "seconds=1"
		}
		resp, err := client.Get(u.String())
		if err != nil {
			t.Fatal(err)
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if resp.StatusCode != http.StatusOK || len(raw) == 0 {
			t.Fatalf("%s: %s (%d bytes)", endpoint, resp.Status, len(raw))
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !isAbstractSocket(path) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("socket remains: %v", err)
		}
	}
}

func TestServerSocketOwnershipSurvivesDuplicateAndRepeatedClose(t *testing.T) {
	root := shortTempRoot(t)
	a, err := Start(root)
	if err != nil {
		t.Fatal(err)
	}
	path := a.Path()
	if _, err := Start(root); err == nil {
		t.Fatal("second server started on a live pprof socket")
	}
	if !isAbstractSocket(path) {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("refused second server disturbed live socket: %v", err)
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := Start(root)
	if err != nil {
		t.Fatalf("replacement after close: %v", err)
	}
	defer c.Close()
	if err := a.Close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
	resp, err := Client(c.Path()).Get("http://localhost/debug/pprof/goroutine")
	if err != nil {
		t.Fatalf("repeated close of previous server removed replacement socket: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replacement goroutine profile: %s", resp.Status)
	}
}
