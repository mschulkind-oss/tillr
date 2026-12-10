// Architecture and invariants: docs/reference/tillr-queue-persistence.md
// Package docshare compares document declarations and stored item states without
// importing a writer or registering database migrations.
package docshare

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Document struct {
	Path    string
	Content []byte
}

var Start = regexp.MustCompile(`^<!--\s*tillr:\s*item(?:\s|-->|$)`)

// AttributePattern is the directive attribute grammar, also used by block retirement.
var AttributePattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
var supported = map[string]bool{"id": true, "paths": true, "blocked_by": true, "seat": true, "prose": true, "workflow": true, "claims": true, "judge": true, "from": true, "express": true, "trunk_repair": true}
var commentID = regexp.MustCompile(`^item-comments-[A-Za-z0-9._-]+-[1-9][0-9]*$`)

func IsCommentItem(id string) bool { return commentID.MatchString(id) }

// Attributes is shared with the full sync parser, including partial malformed
// directives and first-wins duplicate attributes. Notes carry rule and message.
func Attributes(body string) (map[string]string, [][2]string) {
	attrs := map[string]string{}
	notes := [][2]string{}
	for rest := strings.TrimSpace(body); rest != ""; rest = strings.TrimSpace(rest) {
		m := AttributePattern.FindStringSubmatchIndex(rest)
		if m == nil {
			word := rest
			if words := strings.Fields(rest); len(words) > 0 {
				word = words[0]
			}
			notes = append(notes, [2]string{"malformed-directive", fmt.Sprintf("cannot read an attribute at %q: an attribute is name=\"value\"", word)})
			break
		}
		name := rest[m[2]:m[3]]
		value := ""
		for g := 4; g <= 8; g += 2 {
			if m[g] >= 0 {
				value = rest[m[g]:m[g+1]]
				break
			}
		}
		rest = rest[m[1]:]
		if !supported[name] {
			notes = append(notes, [2]string{"unknown-attribute", fmt.Sprintf("attribute %q is not one of id, paths, blocked_by, seat, prose, workflow, claims, judge, from, express or trunk_repair: a block carries no state, rank or tombstone", name)})
			continue
		}
		if _, twice := attrs[name]; twice {
			notes = append(notes, [2]string{"duplicate-attribute", fmt.Sprintf("attribute %q appears twice", name)})
			continue
		}
		attrs[name] = value
	}
	return attrs, notes
}

type Fence struct {
	char byte
	n    int
}

func (f *Fence) Step(line string) bool {
	trimmed := strings.TrimLeft(line, " \t")
	run := func(c byte) int {
		i := 0
		for i < len(trimmed) && trimmed[i] == c {
			i++
		}
		return i
	}
	if f.n > 0 {
		if n := run(f.char); n >= f.n && strings.TrimSpace(trimmed[n:]) == "" {
			f.n = 0
		}
		return true
	}
	for _, c := range []byte{'`', '~'} {
		if n := run(c); n >= 3 {
			f.char, f.n = c, n
			return true
		}
	}
	return false
}

func Declared(docs []Document) map[string]bool {
	ids := map[string]bool{}
	for _, doc := range docs {
		lines := strings.Split(strings.ReplaceAll(string(doc.Content), "\r\n", "\n"), "\n")
		fence := Fence{}
		fenced := make([]bool, len(lines))
		for i, line := range lines {
			fenced[i] = fence.Step(line)
		}
		for i := 0; i < len(lines); i++ {
			if fenced[i] || !Start.MatchString(strings.TrimLeft(lines[i], " \t")) {
				continue
			}
			var text strings.Builder
			end := -1
			for j := i; j < len(lines); j++ {
				text.WriteString(lines[j])
				text.WriteByte('\n')
				if strings.Contains(lines[j], "-->") {
					end = j
					break
				}
			}
			if end < 0 {
				break
			}
			body := text.String()
			body = body[strings.Index(body, "<!--")+len("<!--"):]
			body = body[:strings.Index(body, "-->")]
			body = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), "tillr:"))
			body = strings.TrimPrefix(body, "item")
			attrs, _ := Attributes(body)
			if id := strings.TrimSpace(attrs["id"]); id != "" {
				ids[id] = true
			}
			i = end
		}
	}
	return ids
}

// Sharing is the comparison used by sync, planning, and store status. A terminal
// declaration still makes a store document-fed; synthetic comment batches are not residue.
func Sharing(docs []Document, states map[string]string) (fed bool, missing []string) {
	return SharingWithFinished(docs, states, func(state string) bool {
		return state == "closed" || state == "landed" || state == "resolved-elsewhere" || state == "abandoned" || state == "deleted"
	})
}

// SharingWithFinished compares declarations using the caller's finished-state policy.
func SharingWithFinished(docs []Document, states map[string]string, finished func(string) bool) (fed bool, missing []string) {
	declared := Declared(docs)
	missing = []string{}
	for id, state := range states {
		if declared[id] {
			fed = true
			continue
		}
		if finished(state) || IsCommentItem(id) {
			continue
		}
		missing = append(missing, id)
	}
	sort.Strings(missing)
	return
}

type SubdirectoryError struct{ Root, Prefix string }

func (e SubdirectoryError) Error() string {
	return fmt.Sprintf("--root %s is the subdirectory %s of a repository, not its top level", e.Root, e.Prefix)
}

// InDesignDir reports whether target (a repo-relative slash path) lives inside
// any directory or glob pattern in dirs (e.g. "docs/design", "tools/*/docs/design",
// "tools/**/docs/design").
func InDesignDir(target string, dirs []string) bool {
	target = path.Clean(filepath.ToSlash(target))
	for _, d := range dirs {
		d = strings.TrimSpace(filepath.ToSlash(d))
		if d == "" {
			continue
		}
		d = strings.TrimSuffix(path.Clean(d), "/")
		if d == "" || d == "." || d == "/" {
			continue
		}
		if !strings.ContainsAny(d, "*?[") {
			if strings.HasPrefix(target, d+"/") {
				return true
			}
			continue
		}
		dir := path.Dir(target)
		for dir != "." && dir != "/" && dir != "" {
			if matchDirGlob(d, dir) {
				return true
			}
			next := path.Dir(dir)
			if next == dir {
				break
			}
			dir = next
		}
	}
	return false
}

func matchDirGlob(pattern, dir string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(dir, "/"))
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			pat = pat[1:]
			if len(pat) == 0 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(pat, segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], segs[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		segs = segs[1:]
	}
	return len(segs) == 0
}

func hasOutsideDocsDir(dirs []string) bool {
	for _, d := range dirs {
		d = strings.TrimSpace(filepath.ToSlash(d))
		if d == "" {
			continue
		}
		d = strings.TrimSuffix(path.Clean(d), "/")
		if d == "" || d == "." || d == "/" {
			continue
		}
		if d != "docs" && !strings.HasPrefix(d, "docs/") {
			return true
		}
	}
	return false
}

// TrackedPaths lists tracked Markdown paths under docs/ without opening their contents.
func TrackedPaths(root string) ([]string, error) {
	return TrackedPathsForDirs(root, nil)
}

// TrackedPathsForDirs lists tracked Markdown paths under docs/ and any configured
// extraDirs (plain directories or glob patterns such as "tools/*/docs/design").
func TrackedPathsForDirs(root string, extraDirs []string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		probe := exec.Command("git", "-C", root, "rev-parse", "--show-prefix")
		var stderr bytes.Buffer
		probe.Stderr = &stderr
		prefix, err := probe.Output()
		if err != nil {
			return nil, fmt.Errorf("asking git whether %s is a repository: %v: %s", root, err, strings.TrimSpace(stderr.String()))
		}
		if p := strings.TrimSpace(string(prefix)); p != "" {
			return nil, SubdirectoryError{root, p}
		}
	}
	outside := hasOutsideDocsDir(extraDirs)
	var cmd *exec.Cmd
	if outside {
		cmd = exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.md")
	} else {
		cmd = exec.Command("git", "-C", root, "ls-files", "-z", "--", "docs")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("listing the tracked documents of %s with git: %v: %s", root, err, strings.TrimSpace(stderr.String()))
	}
	paths := []string{}
	for _, name := range strings.Split(string(out), "\x00") {
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		if strings.HasPrefix(name, "docs/") || (outside && InDesignDir(name, extraDirs)) {
			paths = append(paths, name)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func ReadTracked(root string) ([]Document, error) {
	return ReadTrackedForDirs(root, nil)
}

func ReadTrackedForDirs(root string, extraDirs []string) ([]Document, error) {
	if !hasOutsideDocsDir(extraDirs) {
		if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
			if _, derr := os.Stat(filepath.Join(root, "docs")); errors.Is(derr, os.ErrNotExist) {
				return []Document{}, nil
			}
		}
	}
	paths, err := TrackedPathsForDirs(root, extraDirs)
	if err != nil {
		return nil, err
	}
	docs := []Document{}
	for _, name := range paths {
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", name, err)
		}
		docs = append(docs, Document{Path: name, Content: content})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Path < docs[j].Path })
	return docs, nil
}

// ReadQueue does not inherit declarations from a containing repository when the
// caller names a standalone directory or a subdirectory instead of a repository root.
func ReadQueue(root string) ([]Document, error) {
	if root == "" {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return ReadTracked(root)
}
