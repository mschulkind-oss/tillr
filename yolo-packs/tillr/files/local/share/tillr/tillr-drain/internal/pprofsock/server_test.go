package pprofsock

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"
)

func TestServerServesPprofAndRemovesSocket(t *testing.T) {
	root := t.TempDir()
	s, err := Start(root)
	if err != nil {
		t.Fatal(err)
	}
	path := s.Path()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %o", info.Mode().Perm())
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
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("socket remains: %v", err)
	}
}
