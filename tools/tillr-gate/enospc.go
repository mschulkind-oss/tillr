package main

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

const enospcCause = "infra-enospc: no space left on scratch filesystem"

var enospcNeedles = [][]byte{
	[]byte("no space left on device"),
	[]byte("enospc"),
}

type noSpaceWriter struct {
	dst      io.Writer
	detected atomic.Bool
	mu       sync.Mutex
	tail     []byte
	onDetect func()
}

func newNoSpaceWriter(dst io.Writer, onDetect func()) *noSpaceWriter {
	return &noSpaceWriter{dst: dst, onDetect: onDetect}
}

func (w *noSpaceWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	w.mu.Lock()
	joined := append(append([]byte(nil), w.tail...), p...)
	lower := []byte(strings.ToLower(string(joined)))
	matched := false
	for _, needle := range enospcNeedles {
		if containsBytes(lower, needle) {
			matched = true
			break
		}
	}
	const keep = 31
	if len(joined) > keep {
		joined = append([]byte(nil), joined[len(joined)-keep:]...)
	}
	w.tail = joined
	w.mu.Unlock()
	if matched && w.detected.CompareAndSwap(false, true) && w.onDetect != nil {
		w.onDetect()
	}
	return n, err
}

func (w *noSpaceWriter) Found() bool { return w.detected.Load() }

func containsBytes(haystack, needle []byte) bool {
	return len(needle) > 0 && bytes.Contains(haystack, needle)
}

func isNoSpaceResult(outcome VerdictCheck) bool {
	return strings.HasPrefix(outcome.Cause, "infra-enospc:")
}
