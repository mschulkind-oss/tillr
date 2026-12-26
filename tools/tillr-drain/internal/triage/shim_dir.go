package triage

import (
	"path"
	"path/filepath"
	"strings"
)

// shimNoDir is the directory of a command whose current directory the scanner cannot know: a cd
// with no operand, to `-`, or to a word that expands to nothing, or a popd. A command there is
// not classified, as a command whose recipe or go directory cannot be resolved is not.
const shimNoDir = "\x00"

// shimScope is the directory state a subshell `( ... )` restores when it closes: the current
// directory, and the start and multi-element flag of the pipeline in progress.
type shimScope struct {
	cwd, pipeDir string
	multi        bool
}

// shimJoinDir answers the directory p names when it is run from cwd: p itself when absolute,
// else cwd joined with p. Anything run from shimNoDir stays shimNoDir.
func shimJoinDir(cwd, p string) string {
	if cwd == shimNoDir {
		return shimNoDir
	}
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return path.Join(cwd, p)
}

// shimApplyDir answers the current directory after the simple command words runs from cwd. Only
// cd and pushd change it (to their operand, see shimCdTarget); popd and a cd whose target the
// scanner cannot know leave shimNoDir. Leading NAME=value words do not change it.
func shimApplyDir(cwd string, words []string) string {
	for len(words) > 0 && isEnvAssignment(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return cwd
	}
	switch words[0] {
	case "cd", "pushd":
		return shimCdTarget(cwd, words[1:])
	case "popd":
		return shimNoDir
	}
	return cwd
}

// shimCdTarget answers the directory cd (or pushd) with the operands args goes to from cwd. The
// options -L, -P, -e and -@ and a `--` are skipped; a single directory operand is the target.
// Any other option, `-`, `+N`, no operand, several operands, or an empty operand gives shimNoDir.
func shimCdTarget(cwd string, args []string) string {
	for len(args) > 0 && (args[0] == "-L" || args[0] == "-P" || args[0] == "-e" || args[0] == "-@") {
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) != 1 || args[0] == "" || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "+") {
		return shimNoDir
	}
	return shimJoinDir(cwd, args[0])
}

// relWithin answers dir relative to root, slash-separated ("." for root itself). ok is false when
// root is empty, dir is shimNoDir, or dir lies outside root.
func relWithin(root, dir string) (string, bool) {
	if root == "" || dir == shimNoDir {
		return "", false
	}
	canonical := func(path string) string {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Clean(real)
		}
		return filepath.Clean(path)
	}
	root = canonical(root)
	dir = canonical(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// envWrapperChdir answers the directory an `env` wrapper's options change to, from the words after
// env: the last -C DIR, -CDIR, --chdir DIR or --chdir=DIR before the command. ok is false when it
// names none. The -u NAME option takes a value; other options take none.
func envWrapperChdir(opts []string) (dir string, ok bool) {
	for i := 0; i < len(opts) && strings.HasPrefix(opts[i], "-"); i++ {
		tok := opts[i]
		switch {
		case tok == "--":
			return dir, ok
		case tok == "-C" || tok == "--chdir":
			if i+1 < len(opts) {
				dir, ok = opts[i+1], true
				i++
			}
		case strings.HasPrefix(tok, "--chdir="):
			dir, ok = strings.TrimPrefix(tok, "--chdir="), true
		case strings.HasPrefix(tok, "-C") && !strings.HasPrefix(tok, "--"):
			dir, ok = tok[2:], true
		case tok == "-u" || tok == "--unset":
			i++
		}
	}
	return dir, ok
}

// shimSimpleCommandsDir is shimSimpleCommands for a command that starts in directory dir, which
// visit receives with each simple command: the directory the command runs in, after the cd,
// pushd and env -C that come before it (see shimScanCommands).
func shimSimpleCommandsDir(command, dir string, visit func(toks []string, dir string)) {
	shimSimpleCommandsIn(shimRun{}, command, newShimEnv(), dir, visit)
}

// shimSimpleCommandsDirIn is shimSimpleCommandsDir for a repository at root, which also reads the
// script files the command runs under root (see shimRun).
func shimSimpleCommandsDirIn(root, command, dir string, visit func(toks []string, dir string)) {
	shimSimpleCommandsRec(root, command, dir, nil, visit)
}

// shimSimpleCommandsRec is shimSimpleCommandsDirIn that also records the unclassified commands the command
// runs in rec, when it is not nil (see shimRecord).
func shimSimpleCommandsRec(root, command, dir string, rec *shimRecord, visit func(toks []string, dir string)) {
	shimSimpleCommandsIn(shimRun{root: root, rec: rec}, command, newShimEnv(), dir, visit)
}
