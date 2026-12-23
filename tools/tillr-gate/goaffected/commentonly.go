package goaffected

import (
	"bytes"
	"go/parser"
	"go/scanner"
	"go/token"
	"os/exec"
	"strconv"
	"strings"
)

// CommentOnlyGoChanges reports which changed Go source files differ between base and head only
// in ordinary comments, using the same git revisions as the diff that produced changed. A path is
// reported only when it exists on both sides and CommentOnlyGoSource accepts the pair. Every other
// path, including deletions, additions, unreadable blobs and unparseable sources, is absent from the
// result and therefore keeps its conservative verification.
func CommentOnlyGoChanges(root, base, head string, changed []string) map[string]bool {
	out := make(map[string]bool)
	if base == "" || head == "" {
		return out
	}
	for _, p := range normalizeChangedPaths(changed) {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		oldSrc, ok := gitBlob(root, base, p)
		if !ok {
			continue
		}
		newSrc, ok := gitBlob(root, head, p)
		if !ok {
			continue
		}
		if CommentOnlyGoSource(oldSrc, newSrc) {
			out[p] = true
		}
	}
	return out
}

func gitBlob(root, rev, p string) ([]byte, bool) {
	cmd := exec.Command("git", "-C", root, "show", rev+":"+p)
	cmd.Env = BuildEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return out, true
}

// CommentOnlyGoSource reports whether tip differs from base only in ordinary comments that cannot
// affect compilation, selection or runtime behavior. It is deliberately conservative: it returns
// false unless all of these hold:
//   - both sources parse with go/parser;
//   - neither source imports "C" (cgo preambles are inputs to the compiler);
//   - no comment is a directive (//go:..., //line, //export, //extern, +build constraints);
//   - the sources are identical outside comments, byte for byte;
//   - the token stream (kind, literal text and line of every token, including scanner-inserted
//     semicolons) is identical, so newline-bearing comments cannot change statement boundaries or
//     line numbers.
func CommentOnlyGoSource(base, tip []byte) bool {
	baseStripped, baseToks, ok := inertForm(base)
	if !ok {
		return false
	}
	tipStripped, tipToks, ok := inertForm(tip)
	if !ok {
		return false
	}
	if !bytes.Equal(baseStripped, tipStripped) {
		return false
	}
	if len(baseToks) != len(tipToks) {
		return false
	}
	for i := range baseToks {
		if baseToks[i] != tipToks[i] {
			return false
		}
	}
	return true
}

// inertForm returns the source with comment text removed and the token signature of the source.
// It returns ok=false for anything that is not a plain, parseable Go file whose comments are all
// inert.
func inertForm(src []byte) ([]byte, []string, bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, nil, false
	}
	for _, imp := range f.Imports {
		if imp.Path == nil {
			continue
		}
		// Go unquotes import paths, so raw-string spellings such as `C` activate cgo too.
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path == "C" {
			return nil, nil, false
		}
	}
	tf := fset.File(f.Pos())
	if tf == nil {
		return nil, nil, false
	}
	var stripped []byte
	last := 0
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if isDirectiveComment(c.Text) {
				return nil, nil, false
			}
			start, end := tf.Offset(c.Pos()), tf.Offset(c.End())
			if start < last || end > len(src) || start > end {
				return nil, nil, false
			}
			stripped = append(stripped, src[last:start]...)
			last = end
		}
	}
	stripped = append(stripped, src[last:]...)

	sfile := token.NewFileSet().AddFile("", -1, len(src))
	var scanErr bool
	var s scanner.Scanner
	s.Init(sfile, src, func(token.Position, string) { scanErr = true }, 0)
	var toks []string
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		line := sfile.Position(pos).Line
		toks = append(toks, tok.String()+"\x00"+lit+"\x00"+strconv.Itoa(line))
	}
	if scanErr {
		return nil, nil, false
	}
	return stripped, toks, true
}

// isDirectiveComment reports whether a comment carries meaning to the go tool, the compiler or the
// linker rather than being prose. Such comments are never inert.
func isDirectiveComment(text string) bool {
	var body string
	switch {
	case strings.HasPrefix(text, "//"):
		body = text[2:]
	case strings.HasPrefix(text, "/*"):
		body = strings.TrimSuffix(text[2:], "*/")
	default:
		return true
	}
	body = strings.TrimLeft(body, " \t")
	for _, prefix := range []string{"go:", "line", "export", "extern", "+build", "cgo"} {
		if strings.HasPrefix(body, prefix) {
			return true
		}
	}
	return false
}
