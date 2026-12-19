package triage

import (
	"os"
	"path"
	"strings"
)

// shimMaxScriptDepth bounds how many script files the classifier nests: a file run by another
// file, or sourced by it, counts one level each.
const shimMaxScriptDepth = 16

// shimMaxScriptBytes bounds the size of a script file the classifier reads.
const shimMaxScriptBytes = 1 << 20

// shimRun is the script context a command is classified in: the repository root that script
// files must lie under (empty reads no script files), and the script files already being run,
// outermost first, so that a file that runs itself, directly or through another, is read once.
// rec, when set, records whether the command reaches a script the classifier does not read.
type shimRun struct {
	root  string
	chain []string
	rec   *shimRecord
}

// shimRecord is what a classification found besides its verdict: unread reports that a simple
// command runs a script file the classifier does not read (see shimRun.noteUnread).
type shimRecord struct {
	unread bool
}

// shimScan is the result of scanning a command: its simple commands and command substitutions
// (see shimScanCommands), and the variables and directory in effect after it.
type shimScan struct {
	cmds []shimCmd
	subs []shimSub
	env  shimEnv
	dir  string
}

// shimSourceFunc answers the scan of a sourced file for the words of a `.` or `source` command
// that runs with env from dir. It answers false when the command sources no readable script, and
// the command is then kept as an ordinary simple command.
type shimSourceFunc func(words []string, env shimEnv, dir string) (shimScan, bool)

// scan scans command in the script context run (see shimScanCommands). A sourced file's commands
// join the caller's in order, and the variables it sets stay set for the commands after it.
func (run shimRun) scan(command string, env shimEnv, dir string) shimScan {
	return shimScanCommands(command, env, dir, run.sourced)
}

// sourced scans the file a `.` or `source` command names, in the current shell: it sees the
// variables in effect (cur) and the caller's positional parameters, unless the command gives
// its own. Its variable and directory changes carry over to the caller.
func (run shimRun) sourced(words []string, cur shimEnv, at string) (shimScan, bool) {
	if len(words) < 2 || (words[0] != "." && words[0] != "source") {
		return shimScan{}, false
	}
	next, text, ok := run.push(shimJoinDir(at, words[1]), false)
	if !ok {
		return shimScan{}, false
	}
	env := cur.clone()
	if len(words) > 2 {
		env.params = append([]string(nil), words[2:]...)
	}
	return next.scan(text, env, at), true
}

// scriptFile reads the script file the simple command c, with the wrappers already removed
// (toks, a suffix of c.words), runs, and answers the context and variables it runs with:
//   - a shell with a script file operand (`sh FILE args`, `bash -e FILE args`) runs FILE in a
//     child shell, which sees the exported variables and the command's NAME=value prefix; $0 is
//     the operand and the arguments are its positional parameters;
//   - a path containing `/` that is an executable file runs as its shebang's shell (or as a shell
//     when it has no shebang); $0 is the path as written and the arguments are the parameters.
//
// A file outside the root, a missing or unreadable file, a file another shebang runs, and a file
// already running (or past the depth bound) answer false.
func (run shimRun) scriptFile(c shimCmd, toks []string, dir string) (string, shimRun, shimEnv, bool) {
	if len(toks) == 0 {
		return "", shimRun{}, shimEnv{}, false
	}
	name := path.Base(toks[0])
	switch {
	case shimShells[name]:
		i := shellFileIndex(toks[1:])
		if i < 0 {
			return "", shimRun{}, shimEnv{}, false
		}
		next, text, ok := run.push(shimJoinDir(dir, toks[1+i]), false)
		if !ok {
			return "", shimRun{}, shimEnv{}, false
		}
		env := shellChildEnv(c)
		env.argv0, env.params = toks[1+i], toks[2+i:]
		return text, next, env, true
	case strings.Contains(toks[0], "/"):
		next, text, ok := run.push(shimJoinDir(dir, toks[0]), true)
		if !ok {
			return "", shimRun{}, shimEnv{}, false
		}
		// The prefix before the command word is the only NAME=value words that reach it.
		prefix := shimCmd{words: c.words[:len(c.words)-len(toks)], env: c.env}
		env := shellChildEnv(prefix)
		env.argv0, env.params = toks[0], toks[1:]
		return text, next, env, true
	}
	return "", shimRun{}, shimEnv{}, false
}

// push answers the context and text of the script file, an absolute path, when run may read it:
// it lies under the root, it is a regular file no larger than shimMaxScriptBytes, and, for an
// executable path, it is executable and its shebang (if any) names a shell. The file is not
// already running and the depth bound is not reached.
func (run shimRun) push(file string, executable bool) (shimRun, string, bool) {
	if run.root == "" {
		return shimRun{}, "", false
	}
	if len(run.chain) >= shimMaxScriptDepth {
		run.noteUnread(file)
		return shimRun{}, "", false
	}
	for _, f := range run.chain {
		if f == file {
			run.noteUnread(file)
			return shimRun{}, "", false
		}
	}
	text, ok := shimScriptText(run.root, file, executable)
	if !ok {
		run.noteUnread(file)
		return shimRun{}, "", false
	}
	next := run
	next.chain = append(append([]string(nil), run.chain...), file)
	return next, text, true
}

// noteUnread records in the run's record that file, a regular file the classifier was asked to run,
// is a script it does not read: it lies outside the root, is not a readable script of a shell or
// executable, or is skipped by the depth bound or a cycle. A missing file is not recorded.
func (run shimRun) noteUnread(file string) {
	if run.rec != nil && regularFile(file) {
		run.rec.unread = true
	}
}

// regularFile answers whether file, an absolute or relative path, names a regular file. The
// shimNoDir directory names none.
func regularFile(file string) bool {
	if file == shimNoDir {
		return false
	}
	info, err := os.Stat(file)
	return err == nil && info.Mode().IsRegular()
}

// shimScriptText reads the script file at file, an absolute path, under root (see shimRun.push).
// Without a shebang an executable file is a shell script; with one, only a shell's shebang
// (direct, or through env) counts.
func shimScriptText(root, file string, executable bool) (string, bool) {
	if _, ok := relWithin(root, file); !ok {
		return "", false
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > shimMaxScriptBytes {
		return "", false
	}
	if executable && info.Mode().Perm()&0o111 == 0 {
		return "", false
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	text := string(data)
	if executable && strings.HasPrefix(text, "#!") {
		line := text
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			line = text[:i]
		}
		fields := strings.Fields(line[2:])
		if len(fields) == 0 {
			return "", false
		}
		interp := path.Base(fields[0])
		if interp == "env" && len(fields) > 1 {
			interp = path.Base(fields[1])
		}
		if !shimShells[interp] {
			return "", false
		}
	}
	return text, true
}

// shellFileIndex finds the script file operand among a shell's arguments: the first word after its
// options, or after `--`. It answers -1 when the shell has no operand (it reads standard input, or
// runs a `-c` string, which shellCommandFlagIndex handles).
func shellFileIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--":
			if i+1 < len(args) {
				return i + 1
			}
			return -1
		case tok == "-" || tok == "":
			return -1
		case tok == "--rcfile" || tok == "--init-file":
			i++
		case strings.HasPrefix(tok, "--"):
			continue
		case len(tok) >= 2 && (tok[0] == '-' || tok[0] == '+') && isShellOptionBundle(tok[1:]):
			if strings.ContainsRune(tok[1:], 'c') {
				return -1
			}
			if strings.ContainsAny(tok[1:], "oO") {
				i++
			}
		case tok[0] == '-' || tok[0] == '+':
			return -1
		default:
			return i
		}
	}
	return -1
}

// shimScriptArgs splits the words after a `-c` script string into $0 and the positional parameters.
func shimScriptArgs(args []string) (string, []string) {
	if len(args) == 0 {
		return "", nil
	}
	return args[0], args[1:]
}

// shimDigits reports whether s is a non-empty run of decimal digits.
func shimDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
