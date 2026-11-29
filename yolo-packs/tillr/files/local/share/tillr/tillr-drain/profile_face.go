package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
)

// profileFace is `profile`: the read-only view of the seat profiles in the per-user
// configuration directory. Bare `profile` is `profile list`. Nothing here writes.
func profileFace(args []string) int {
	sub := "list"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub, args = args[0], args[1:]
	}
	if sub != "list" && sub != "show" {
		return fail(drain.Usagef("unknown profile face %q: want list or show", sub))
	}
	fs := newFlagSet("profile " + sub)
	root := fs.String("root", ".", "the repository whose loop accepted the policy in force")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	// show takes one optional profile name, before or after its flags.
	name := ""
	if sub == "show" && len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return fail(errHelp)
		}
		return fail(drain.Usagef("%v", err))
	}
	if fs.NArg() > 0 && (sub == "list" || name != "" || fs.NArg() > 1) {
		return fail(drain.Usagef("unexpected argument %q", fs.Arg(0)))
	}
	if fs.NArg() == 1 {
		name = fs.Arg(0)
	}
	var answer interface {
		WriteText(w io.Writer)
	}
	var err error
	if sub == "show" && name == "" {
		answer, err = policy.ShowActiveProfile(*root)
	} else {
		var dir string
		if dir, err = drain.ResolveConfigDir(); err != nil {
			return fail(err)
		}
		if sub == "list" {
			answer, err = policy.ListProfiles(*root, dir, policy.ConfigDirSource(os.Getenv))
		} else {
			answer, err = policy.ShowNamedProfile(*root, dir, name)
		}
	}
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		raw, err := json.MarshalIndent(answer, "", "  ")
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
		return 0
	}
	answer.WriteText(os.Stdout)
	return 0
}
