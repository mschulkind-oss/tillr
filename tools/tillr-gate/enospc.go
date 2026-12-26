package main

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

const enospcCause = "infra-enospc: no space left on scratch filesystem"

// noSpacePhrase is the text a disk-full failure prints (Go and C strerror wording).
var noSpacePhrase = []byte("no space left on device")

// enospcToken is the errno name. It counts as a diagnostic only as a standalone
// word outside Go test progress lines and slash-delimited subtest path tokens.
var enospcToken = []byte("enospc")

// keepTail is how many trailing bytes the writer keeps between writes. It must
// cover the longest needle plus one neighbouring byte on each side.
const keepTail = 31

const (
	lineUnknown byte = iota
	lineNormal
	lineTestProgress
)

var testProgressPrefixes = [][]byte{
	[]byte("go-affected: pass "),
	[]byte("--- pass:"),
	[]byte("=== run "),
	[]byte("=== cont "),
	[]byte("=== pause "),
}

type noSpaceWriter struct {
	dst        io.Writer
	detected   atomic.Bool
	mu         sync.Mutex
	tail       []byte
	lineState  byte
	linePrefix []byte
	onDetect   func()
}

func newNoSpaceWriter(dst io.Writer, onDetect func()) *noSpaceWriter {
	return &noSpaceWriter{dst: dst, onDetect: onDetect}
}

func (w *noSpaceWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	lower := bytes.ToLower(p)
	w.mu.Lock()
	matched := false
	for len(lower) > 0 {
		newline := bytes.IndexByte(lower, '\n')
		if newline < 0 {
			matched = w.consume(lower) || matched
			break
		}
		matched = w.consume(lower[:newline]) || matched
		matched = w.consumeNewline() || matched
		lower = lower[newline+1:]
	}
	w.mu.Unlock()
	w.report(matched, true)
	return n, err
}

// consume processes a byte range without a newline. The caller holds w.mu.
func (w *noSpaceWriter) consume(lower []byte) bool {
	if len(lower) == 0 {
		return false
	}
	if w.lineState == lineNormal {
		return w.consumeDiagnostic(lower)
	}
	if w.lineState == lineTestProgress {
		return false
	}

	w.linePrefix = append(w.linePrefix, lower...)
	candidate := bytes.TrimLeft(w.linePrefix, " \t")
	if len(candidate) == 0 {
		return false
	}
	for _, prefix := range testProgressPrefixes {
		if len(candidate) < len(prefix) {
			if bytes.Equal(candidate, prefix[:len(candidate)]) {
				return false
			}
			continue
		}
		if bytes.HasPrefix(candidate, prefix) {
			w.lineState = lineTestProgress
			w.linePrefix = nil
			return false
		}
	}

	w.lineState = lineNormal
	matched := w.consumeDiagnostic(w.linePrefix)
	w.linePrefix = nil
	return matched
}

// consumeNewline finishes the current line. The caller holds w.mu.
func (w *noSpaceWriter) consumeNewline() bool {
	if w.lineState == lineUnknown {
		w.lineState = lineNormal
		w.tail = append(w.tail, w.linePrefix...)
		w.linePrefix = nil
	}
	matched := false
	if w.lineState == lineNormal {
		matched = w.consumeDiagnostic([]byte{'\n'})
	}
	w.tail = nil
	w.linePrefix = nil
	w.lineState = lineUnknown
	return matched
}

// consumeDiagnostic processes bytes on a non-progress line. The caller holds w.mu.
func (w *noSpaceWriter) consumeDiagnostic(lower []byte) bool {
	oldLen := len(w.tail)
	joined := append(append([]byte(nil), w.tail...), lower...)
	matched := containsDiagnostic(joined, oldLen, false)
	if len(joined) > keepTail {
		joined = append([]byte(nil), joined[len(joined)-keepTail:]...)
	}
	w.tail = joined
	return matched
}

// Flush ends the stream. A diagnostic that ends the output with no following
// byte was held back during Write, so it is judged now with end of output as its
// boundary. Flush does not call onDetect: it runs after the check has exited.
func (w *noSpaceWriter) Flush() {
	w.mu.Lock()
	matched := false
	if w.lineState == lineNormal {
		matched = containsDiagnostic(w.tail, len(w.tail), true)
	}
	w.mu.Unlock()
	w.report(matched, false)
}

func (w *noSpaceWriter) report(matched, notify bool) {
	if matched && w.detected.CompareAndSwap(false, true) && notify && w.onDetect != nil {
		w.onDetect()
	}
}

func (w *noSpaceWriter) Found() bool { return w.detected.Load() }

// containsDiagnostic reports whether lower (already lowercased) holds a storage
// diagnostic. A token match is ignored in identifiers and slash-delimited paths.
// Only a token that ends at or after minEnd is judged: earlier tokens were
// judged by an earlier write with their neighbours in view. With atEOF false, a
// token ending exactly at the end of lower is held back, because the next write
// may extend the identifier around it.
func containsDiagnostic(lower []byte, minEnd int, atEOF bool) bool {
	if bytes.Contains(lower, noSpacePhrase) {
		return true
	}
	for from := 0; ; {
		at := bytes.Index(lower[from:], enospcToken)
		if at < 0 {
			return false
		}
		start := from + at
		end := start + len(enospcToken)
		beforeOK := (start == 0 || !isWordByte(lower[start-1])) && (start == 0 || lower[start-1] != '/')
		afterOK := (end == len(lower) && atEOF) || (end < len(lower) && !isWordByte(lower[end]))
		if end >= minEnd && beforeOK && afterOK {
			return true
		}
		from = start + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func containsBytes(haystack, needle []byte) bool {
	return len(needle) > 0 && bytes.Contains(haystack, needle)
}

func isNoSpaceResult(outcome VerdictCheck) bool {
	return strings.HasPrefix(outcome.Cause, "infra-enospc:")
}
