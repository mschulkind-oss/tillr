package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// devReloadPath is the stream the injected script listens on. It exists only when the
// front end is served from --web-dist (routes).
const devReloadPath = "/api/v1/dev/reload"

// devReloadPoll is how often the stream checks index.html on disk.
const devReloadPoll = 500 * time.Millisecond

// devReloadScript reloads the page when the built index.html changes on disk (a `reload`
// event) and when the server restarts: the stream's first message names the boot token,
// and a reconnect that brings a different fingerprint is a new process.
const devReloadScript = `<script>(function(){var first=null;var es=new EventSource("` + devReloadPath + `");` +
	`es.addEventListener("reload",function(){window.location.reload();});` +
	`es.onmessage=function(e){if(first===null){first=e.data;}else if(e.data!==first){window.location.reload();}};` +
	`})();</script>`

// injectDevReload places the live-reload script before the body's closing tag, or at the
// end of a document that has none.
func injectDevReload(index []byte) []byte {
	if !bytes.Contains(index, []byte("</body>")) {
		return append(append([]byte{}, index...), devReloadScript...)
	}
	return bytes.Replace(index, []byte("</body>"), []byte(devReloadScript+"</body>"), 1)
}

// devReloadHandler is `GET /api/v1/dev/reload`: a server-sent event stream that sends the
// index.html fingerprint on connect and a `reload` event each time it changes on disk.
func (s *server) devReloadHandler(w http.ResponseWriter, req *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "live reload needs a streaming response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	indexPath := filepath.Join(s.devReloadDir, "index.html")
	last := s.devReloadFingerprint(indexPath)
	fmt.Fprintf(w, "data: %s\n\n", last)
	flusher.Flush()
	ticker := time.NewTicker(devReloadPoll)
	defer ticker.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case <-ticker.C:
			fp := s.devReloadFingerprint(indexPath)
			if fp == last {
				continue
			}
			last = fp
			fmt.Fprintf(w, "event: reload\ndata: %s\n\n", fp)
			flusher.Flush()
		}
	}
}

// devReloadFingerprint is index.html's mtime and size on disk with this process's boot
// token. It is empty while the file cannot be stat'ed.
func (s *server) devReloadFingerprint(indexPath string) string {
	info, err := os.Stat(indexPath)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s-%d-%d", s.bootToken, info.ModTime().UnixNano(), info.Size())
}
