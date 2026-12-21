package drainmodel

import (
	"io"
	"sync"
)

// LockedWriter serializes writes to one destination. os/exec copies a command's
// stdout and stderr in separate goroutines, so a buffer that both streams feed
// (directly or through io.MultiWriter) must sit behind a lock: an unlocked
// bytes.Buffer corrupts itself under concurrent Write and panics in grow.
type LockedWriter struct {
	mu sync.Mutex
	W  io.Writer
}

func (l *LockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.W.Write(p)
}
