package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// TestWebDistDevReloadScriptAndStream pins the --web-dist live reload: the index carries
// the reload script, the stream emits `event: reload` when index.html changes on disk, and
// the embedded or headless build (no --web-dist) carries neither.
func TestWebDistDevReloadScriptAndStream(t *testing.T) {
	h := newServeHarness(t)
	webDir := t.TempDir()
	indexPath := filepath.Join(webDir, "index.html")
	original := "<!doctype html><div id=root></div></body></html>"
	if err := os.WriteFile(indexPath, []byte(original), 0o644); err != nil {
		t.Fatalf("writing the front end: %v", err)
	}
	web, note, code := openWebAssets(webDir, "")
	if code != record.ExitOK {
		t.Fatalf("openWebAssets(%s) refused: %s", webDir, note)
	}
	h.srv.web = web

	if status, raw := h.getRaw("/"); status != http.StatusOK || strings.Contains(string(raw), "dev/reload") {
		t.Fatalf("without --web-dist, / answered %d with the reload script: %q", status, raw)
	}
	if status, _ := h.getRaw(devReloadPath); status != http.StatusNotFound {
		t.Fatalf("without --web-dist, %s answered %d, want 404", devReloadPath, status)
	}

	h.srv.devReloadDir = webDir
	srv := httptest.NewServer(h.srv.routes())
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	pageBytes, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("reading /: %v", err)
	}
	page := string(pageBytes)
	if !strings.Contains(page, `new EventSource("`+devReloadPath+`")`) ||
		!strings.Contains(page, "</script></body></html>") {
		t.Fatalf("with --web-dist, / carries no reload script before </body>: %q", page)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+devReloadPath, nil)
	if err != nil {
		t.Fatalf("building the stream request: %v", err)
	}
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("opening the reload stream: %v", err)
	}
	t.Cleanup(func() { _ = stream.Body.Close() })
	if got := stream.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("reload stream Content-Type = %q, want text/event-stream", got)
	}
	if got := stream.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("reload stream Cache-Control = %q, want no-cache", got)
	}

	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(stream.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	next := func(want string) string {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("reload stream closed before a %q line", want)
				}
				if strings.HasPrefix(line, want) {
					return line
				}
			case <-deadline:
				t.Fatalf("no %q line within 5s", want)
			}
		}
	}
	initial := next("data: ")
	if initial == "data: " {
		t.Fatalf("the initial fingerprint is empty while index.html exists")
	}

	// A longer body changes the size, so the fingerprint moves even on a coarse mtime clock.
	if err := os.WriteFile(indexPath, []byte(original+"<!-- rebuilt -->"), 0o644); err != nil {
		t.Fatalf("rebuilding the front end: %v", err)
	}
	next("event: reload")
	if reloaded := next("data: "); reloaded == initial {
		t.Fatalf("the reload event repeated the initial fingerprint %q", reloaded)
	}
}
