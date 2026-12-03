package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/watch"
)

// runAgentWatch runs `add`, `list`, `edit` or `drop`: one-command ad-hoc
// watches kept in the --state file's agent_watches table. A watch compiles to
// the same Rule a standing rule file loads to, so it is evaluated,
// deduplicated and delivered beside --rules.
func runAgentWatch(ctx context.Context, face string, args []string, out io.Writer) error {
	f := flag.NewFlagSet(face, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	tgt := bindTarget(f)
	var (
		id, owner, severity, note, remedy string
		spec                              watch.AgentWatchSpec
		once, asJSON, all                 bool
	)
	switch face {
	case "add", "edit":
		if face == "add" {
			f.StringVar(&id, "id", "", "watch ID (default: generated from the source)")
		}
		f.StringVar(&spec.Jsonl, "jsonl", "", "JSON Lines file to watch")
		f.StringVar(&spec.Log, "log", "", "log file to watch")
		f.StringVar(&spec.Matches, "matches", "", "regular expression a --log line must match; named groups become event fields")
		f.StringVar(&spec.GitRepo, "git-repo", "", "Git repository whose refs to watch")
		f.Int64Var(&spec.Pid, "pid", 0, "process ID to watch")
		f.StringVar(&spec.PidFile, "pid-file", "", "file holding the process ID to watch")
		f.StringVar(&spec.LockFile, "lock-file", "", "POSIX lock file held by the process to watch")
		f.StringVar(&spec.Where, "where", "", "expression an observation must satisfy")
		f.StringVar(&spec.ClearWhere, "clear-where", "", "expression that clears the watch's episode")
		f.StringVar(&spec.Pattern, "pattern", "", "rule pattern (default predicate_match)")
		f.StringVar(&spec.Window, "window", "", "rule window, such as 15m")
		f.Int64Var(&spec.Threshold, "threshold", 0, "rule threshold")
		f.StringVar(&spec.GroupBy, "group-by", "", "field that groups observations (default global)")
		f.BoolVar(&once, "once", false, "retire after the owner confirms the notice with seen")
		f.StringVar(&owner, "owner", "", "delivery owner (default "+defaultStateOwner+")")
		f.StringVar(&severity, "severity", "", "info, warning or high (default warning)")
		f.StringVar(&note, "note", "", "text the notice shows")
		f.StringVar(&remedy, "remedy", "", "refused: a watch reports and never acts")
	case "list":
		f.BoolVar(&asJSON, "json", false, "print the watches as JSON")
		f.BoolVar(&all, "all", false, "include retired watches")
	}
	operands, err := parseEpisodeArgs(f, args)
	if err == flag.ErrHelp {
		_, err = io.WriteString(out, help)
		return err
	}
	if err != nil {
		return asUsage(err)
	}
	if err := tgt.conflict(); err != nil {
		return err
	}
	if !tgt.isState() {
		return usagef("%s needs --state PATH: ad-hoc watches live in a standalone watch state file", face)
	}
	set := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	switch face {
	case "add":
		if len(operands) != 0 {
			return usagef("add takes flags only; see --help")
		}
		if set["remedy"] {
			return usagef("--remedy is refused: a watch reports a condition and never runs a remedy")
		}
		for _, name := range []string{"id", "owner", "jsonl", "log", "git-repo", "pid-file", "lock-file", "severity", "note", "matches", "where", "clear-where", "pattern", "window", "group-by"} {
			if set[name] && f.Lookup(name).Value.String() == "" {
				return usagef("--%s must not be empty", name)
			}
		}
		if set["pid"] && spec.Pid <= 0 {
			return usagef("--pid must be positive")
		}
		if set["threshold"] && spec.Threshold <= 0 {
			return usagef("--threshold must be positive")
		}
		for _, p := range []*string{&spec.Jsonl, &spec.Log, &spec.GitRepo, &spec.PidFile, &spec.LockFile} {
			if *p == "" {
				continue
			}
			if *p, err = filepath.Abs(*p); err != nil {
				return usagef("%v", err)
			}
		}
		spec.Severity, spec.Note = severity, note
		if owner == "" {
			owner = defaultStateOwner
		}
		if id == "" {
			id = generatedWatchID(spec)
		}
		w := watch.AgentWatch{ID: id, Owner: owner, Once: once, Spec: spec}
		if _, err := spec.Rule(id, owner); err != nil {
			return usagef("%v", err)
		}
		st, err := openExistingOrNewState(ctx, tgt.state)
		if err != nil {
			return err
		}
		defer st.Close()
		if err := watch.AddAgentWatch(ctx, st, w); err != nil {
			return applyFailure(err)
		}
		fmt.Fprintf(out, "added watch %s owner=%s once=%t source=%s\n", id, owner, once, spec.SourceType())
		return nil
	case "edit":
		if len(operands) != 1 || operands[0] == "" {
			return usagef("edit takes one watch ID; see --help")
		}
		if set["remedy"] {
			return usagef("--remedy is refused: a watch reports a condition and never runs a remedy")
		}
		editable := []string{"jsonl", "log", "matches", "git-repo", "pid", "pid-file", "lock-file", "where", "clear-where", "pattern", "window", "threshold", "group-by", "once", "owner", "severity", "note"}
		if !slices.ContainsFunc(editable, func(name string) bool { return set[name] }) {
			return usagef("edit needs at least one field to update; see --help")
		}
		for _, name := range []string{"owner", "jsonl", "log", "git-repo", "pid-file", "lock-file", "severity", "pattern"} {
			if set[name] && f.Lookup(name).Value.String() == "" {
				return usagef("--%s must not be empty", name)
			}
		}
		if set["pid"] && spec.Pid <= 0 {
			return usagef("--pid must be positive")
		}
		if set["threshold"] && spec.Threshold <= 0 {
			return usagef("--threshold must be positive")
		}
		sourceCount := 0
		for _, name := range []string{"jsonl", "log", "git-repo", "pid", "pid-file", "lock-file"} {
			if set[name] {
				sourceCount++
			}
		}
		if sourceCount > 1 {
			return usagef("name at most one source: --jsonl, --log, --git-repo, --pid, --pid-file or --lock-file")
		}
		for _, p := range []*string{&spec.Jsonl, &spec.Log, &spec.GitRepo, &spec.PidFile, &spec.LockFile} {
			if *p == "" {
				continue
			}
			if *p, err = filepath.Abs(*p); err != nil {
				return usagef("%v", err)
			}
		}
		st, err := openExistingState(ctx, resolveStatePath(tgt.state))
		if err != nil {
			return err
		}
		defer st.Close()
		var existing watch.AgentWatch
		var found bool
		if err := st.ReadState(ctx, func(rd watch.StateReader) error {
			allWatches, err := watch.ReadAgentWatches(rd, true)
			if err != nil {
				return err
			}
			for _, w := range allWatches {
				if w.ID == operands[0] {
					existing = w
					found = true
					break
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if !found {
			return applyFailure(fmt.Errorf("no watch %q", operands[0]))
		}
		if !existing.Active() {
			return applyFailure(fmt.Errorf("watch %q is retired and cannot be edited", operands[0]))
		}
		if set["owner"] {
			existing.Owner = owner
		}
		if set["once"] {
			existing.Once = once
		}
		if sourceCount == 1 {
			existing.Spec.Jsonl, existing.Spec.Log, existing.Spec.GitRepo, existing.Spec.Pid, existing.Spec.PidFile, existing.Spec.LockFile = "", "", "", 0, "", ""
			if !set["log"] && !set["matches"] {
				existing.Spec.Matches = ""
			}
			if set["jsonl"] {
				existing.Spec.Jsonl = spec.Jsonl
			}
			if set["log"] {
				existing.Spec.Log = spec.Log
			}
			if set["git-repo"] {
				existing.Spec.GitRepo = spec.GitRepo
			}
			if set["pid"] {
				existing.Spec.Pid = spec.Pid
			}
			if set["pid-file"] {
				existing.Spec.PidFile = spec.PidFile
			}
			if set["lock-file"] {
				existing.Spec.LockFile = spec.LockFile
			}
		}
		if set["matches"] {
			existing.Spec.Matches = spec.Matches
		}
		if set["where"] {
			existing.Spec.Where = spec.Where
		}
		if set["clear-where"] {
			existing.Spec.ClearWhere = spec.ClearWhere
		}
		if set["pattern"] {
			existing.Spec.Pattern = spec.Pattern
		}
		if set["window"] {
			existing.Spec.Window = spec.Window
		}
		if set["threshold"] {
			existing.Spec.Threshold = spec.Threshold
		}
		if set["group-by"] {
			existing.Spec.GroupBy = spec.GroupBy
		}
		if set["severity"] {
			existing.Spec.Severity = severity
		}
		if set["note"] {
			existing.Spec.Note = note
		}
		if _, err := existing.Spec.Rule(existing.ID, existing.Owner); err != nil {
			return usagef("%v", err)
		}
		if err := watch.EditAgentWatch(ctx, st, existing); err != nil {
			return applyFailure(err)
		}
		fmt.Fprintf(out, "edited watch %s owner=%s once=%t source=%s\n", existing.ID, existing.Owner, existing.Once, existing.Spec.SourceType())
		return nil
	case "drop":
		if len(operands) != 1 || operands[0] == "" {
			return usagef("drop takes one watch ID; see --help")
		}
		st, err := openExistingState(ctx, resolveStatePath(tgt.state))
		if err != nil {
			return err
		}
		defer st.Close()
		if err := watch.DropAgentWatch(ctx, st, operands[0]); err != nil {
			return applyFailure(err)
		}
		fmt.Fprintf(out, "dropped watch %s\n", operands[0])
		return nil
	}
	if len(operands) != 0 {
		return usagef("list takes flags only; see --help")
	}
	st, err := watch.OpenSQLiteStateReadOnly(ctx, resolveStatePath(tgt.state))
	if err != nil {
		return err
	}
	defer st.Close()
	var watches []watch.AgentWatch
	if err := st.ReadState(ctx, func(rd watch.StateReader) error {
		var err error
		watches, err = watch.ReadAgentWatches(rd, all)
		return err
	}); err != nil {
		return err
	}
	if asJSON {
		if watches == nil {
			watches = []watch.AgentWatch{}
		}
		data, err := json.MarshalIndent(watches, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", data)
		return err
	}
	for _, w := range watches {
		status := "active"
		if !w.Active() {
			status = "retired"
		}
		fmt.Fprintf(out, "%s owner=%s once=%t source=%s %s\n", w.ID, w.Owner, w.Once, w.Spec.SourceType(), status)
	}
	return nil
}

// openExistingOrNewState opens the state file for writing, creating it when
// `add` is the first command to name it.
func openExistingOrNewState(ctx context.Context, path string) (*watch.SQLiteState, error) {
	return watch.OpenSQLiteState(ctx, resolveStatePath(path))
}

func generatedWatchID(spec watch.AgentWatchSpec) string {
	base := spec.Jsonl + spec.Log + spec.GitRepo + spec.PidFile + spec.LockFile
	if spec.Pid != 0 {
		base = fmt.Sprint(spec.Pid)
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, filepath.Base(base))
	return spec.SourceType() + "-" + name
}

// withAgentWatchRules appends the active ad-hoc watches of the state file at
// path to the standing rules, refusing a watch id a rule file already uses.
// A state file that does not exist yet has none.
func withAgentWatchRules(ctx context.Context, path string, rules []watch.Rule) ([]watch.Rule, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return rules, nil
	}
	st, err := watch.OpenSQLiteStateReadOnly(ctx, resolveStatePath(path))
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var adhoc []watch.Rule
	if err := st.ReadState(ctx, func(rd watch.StateReader) error {
		var err error
		adhoc, err = watch.ActiveAgentWatchRules(rd)
		return err
	}); err != nil {
		return nil, err
	}
	rules = slices.DeleteFunc(slices.Clone(rules), func(r watch.Rule) bool { return r.Origin() == watch.RuleSourceAgentWatch })
	for _, r := range adhoc {
		for _, other := range rules {
			if other.ID == r.ID {
				return nil, fmt.Errorf("ad-hoc watch %q has the id of a rule file; drop it or rename the rule", r.ID)
			}
		}
	}
	return append(rules, adhoc...), nil
}
