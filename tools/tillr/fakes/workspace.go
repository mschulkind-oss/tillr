package fakes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Workspace is the canonical tool executor the CLI-starting fakes share: it
// runs the model.script workspace tools against Dir, the lane worktree
// (docs/design/tillr-scripted-fakes.md §2.2). The native adapter does not use
// it, because native-agent executes its own tools.
type Workspace struct {
	// Dir is the worktree every relative path resolves under.
	Dir string
	// OutputsDir receives write_output files ($TILLR_OUTPUTS_DIR).
	OutputsDir string
	// ProgressFile receives report_progress lines ($TILLR_PROGRESS_FILE).
	ProgressFile string
	// Env is the bash environment; nil means the current process environment.
	// BASH_ENV in it is honored by bash, so tillr-trace records real spans.
	Env []string
}

// Result is one tool's outcome as the model sees it.
type Result struct {
	Text    string
	IsError bool
}

const (
	maxReadBytes   = 32 * 1024
	maxListEntries = 500
	maxMatches     = 200
	defaultBashSec = 120
)

// Run executes one tool call.
func (w Workspace) Run(ctx context.Context, c ToolCall) Result {
	var (
		text string
		err  error
	)
	switch c.Tool {
	case "read_file":
		text, err = w.readFile(c)
	case "write_file":
		text, err = w.writeFile(c.Path, c.Content)
	case "write_output":
		text, err = w.writeOutput(c)
	case "edit_file":
		text, err = w.editFile(c)
	case "list_files":
		text, err = w.listFiles(c)
	case "search_files":
		text, err = w.searchFiles(c)
	case "bash":
		return w.bash(ctx, c)
	case "report_progress":
		text, err = w.reportProgress(c)
	default:
		err = fmt.Errorf("unknown tool %q", c.Tool)
	}
	if err != nil {
		return Result{Text: c.Tool + ": " + err.Error(), IsError: true}
	}
	return Result{Text: text}
}

// resolve maps p under Dir and refuses any path that leaves it.
func (w Workspace) resolve(p string) (string, error) {
	if w.Dir == "" {
		return "", errors.New("workspace has no directory")
	}
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(w.Dir, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("path %q is outside the worktree", p)
		}
		return p, nil
	}
	full := filepath.Join(w.Dir, p)
	rel, err := filepath.Rel(w.Dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside the worktree", p)
	}
	return full, nil
}

func (w Workspace) readFile(c ToolCall) (string, error) {
	full, err := w.resolve(c.Path)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(raw), "\n")
	start := 0
	if c.Offset > 1 {
		start = c.Offset - 1
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := len(lines)
	if c.Limit > 0 && start+c.Limit < end {
		end = start + c.Limit
	}
	out := strings.Join(lines[start:end], "\n")
	if len(out) > maxReadBytes {
		out = out[:maxReadBytes]
	}
	return out, nil
}

func (w Workspace) writeFile(path, content string) (string, error) {
	full, err := w.resolve(path)
	if err != nil {
		return "", err
	}
	return writeAtomic(full, content, path)
}

func (w Workspace) writeOutput(c ToolCall) (string, error) {
	if w.OutputsDir == "" {
		return "", errors.New("no outputs directory is configured")
	}
	if !safeName(c.Name) {
		return "", fmt.Errorf("output name %q is not a plain file name", c.Name)
	}
	return writeAtomic(filepath.Join(w.OutputsDir, c.Name), c.Content, c.Name)
}

func writeAtomic(full, content, label string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	tmp := full + ".fake-tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, full); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(content), label), nil
}

func (w Workspace) editFile(c ToolCall) (string, error) {
	full, err := w.resolve(c.Path)
	if err != nil {
		return "", err
	}
	edits := c.Edits
	if len(edits) == 0 {
		edits = []Edit{{OldString: c.OldString, NewString: c.NewString}}
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	body := string(raw)
	for i, e := range edits {
		if e.OldString == "" {
			return "", fmt.Errorf("edit %d: old_string is empty", i+1)
		}
		switch n := strings.Count(body, e.OldString); n {
		case 0:
			return "", fmt.Errorf("edit %d: old_string not found in %s", i+1, c.Path)
		case 1:
			body = strings.Replace(body, e.OldString, e.NewString, 1)
		default:
			return "", fmt.Errorf("edit %d: old_string matches %d places in %s", i+1, n, c.Path)
		}
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("applied %d edit(s) to %s", len(edits), c.Path), nil
}

func (w Workspace) listFiles(c ToolCall) (string, error) {
	dir := c.Path
	if dir == "" {
		dir = "."
	}
	full, err := w.resolve(dir)
	if err != nil {
		return "", err
	}
	var names []string
	if c.Glob != "" {
		err = filepath.WalkDir(full, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.IsDir() && d.Name() == ".git" {
				return fs.SkipDir
			}
			rel, _ := filepath.Rel(full, p)
			if ok, _ := filepath.Match(c.Glob, filepath.ToSlash(rel)); ok && !d.IsDir() {
				names = append(names, filepath.ToSlash(rel))
			} else if ok, _ := filepath.Match(c.Glob, d.Name()); ok && !d.IsDir() {
				names = append(names, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	} else {
		entries, err := os.ReadDir(full)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > maxListEntries {
		names = names[:maxListEntries]
	}
	return strings.Join(names, "\n"), nil
}

func (w Workspace) searchFiles(c ToolCall) (string, error) {
	root := c.Path
	if root == "" {
		root = "."
	}
	full, err := w.resolve(root)
	if err != nil {
		return "", err
	}
	pat := c.Pattern
	if c.Literal {
		pat = regexp.QuoteMeta(pat)
	}
	if c.CaseInsensitive {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return "", err
	}
	var hits []string
	err = filepath.WalkDir(full, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || len(hits) >= maxMatches {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if c.Glob != "" {
			if ok, _ := filepath.Match(c.Glob, d.Name()); !ok {
				return nil
			}
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil || bytes.IndexByte(raw, 0) >= 0 {
			return nil
		}
		rel, _ := filepath.Rel(w.Dir, p)
		for i, line := range strings.Split(string(raw), "\n") {
			if re.MatchString(line) && len(hits) < maxMatches {
				hits = append(hits, fmt.Sprintf("%s:%d:%s", filepath.ToSlash(rel), i+1, line))
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "no matches", nil
	}
	return strings.Join(hits, "\n"), nil
}

func (w Workspace) bash(ctx context.Context, c ToolCall) Result {
	secs := c.TimeoutSeconds
	if secs <= 0 {
		secs = defaultBashSec
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(secs)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", c.Command)
	cmd.Dir = w.Dir
	cmd.Env = w.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.WaitDelay = 2 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := out.String()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return Result{Text: fmt.Sprintf("%sexit status %d", text, ee.ExitCode()), IsError: true}
		}
		return Result{Text: fmt.Sprintf("%sbash: %v", text, err), IsError: true}
	}
	return Result{Text: text}
}

func (w Workspace) reportProgress(c ToolCall) (string, error) {
	if w.ProgressFile == "" {
		return "", errors.New("no progress file is configured")
	}
	ids := append([]string(nil), c.Criteria...)
	if c.Criterion != "" {
		ids = append(ids, c.Criterion)
	}
	if len(ids) == 0 {
		return "", errors.New("criterion or criteria is required")
	}
	f, err := os.OpenFile(w.ProgressFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	for _, id := range ids {
		if _, err := fmt.Fprintln(f, id); err != nil {
			return "", err
		}
	}
	return "recorded " + strings.Join(ids, ", "), nil
}
