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
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/storepath"
)

// profileFace is `profile`: list, show, or use seat profiles. Bare `profile` is `profile list`.
func profileFace(args []string) int {
	sub := "list"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		sub, args = args[0], args[1:]
	}
	if sub == "use" {
		return profileUseFace(args)
	}
	if sub != "list" && sub != "show" {
		return fail(drain.Usagef("unknown profile face %q: want list, show, or use", sub))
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
	dir, err := drain.ResolveConfigDir()
	if err != nil {
		return fail(err)
	}
	if sub == "list" {
		answer, err = policy.ListProfiles(*root, dir, policy.ConfigDirSource(os.Getenv))
	} else {
		_, defaults, _, readErr := readUserDefault(dir)
		if readErr != nil {
			return fail(readErr)
		}
		configured := defaults.Profiles
		if len(configured) == 0 && defaults.Profile != "" {
			configured = []string{defaults.Profile}
		}
		if name == "" {
			answer, err = policy.ShowActiveProfile(*root, configured)
		} else {
			answer, err = policy.ShowNamedProfile(*root, dir, name, configured)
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

func profileUseFace(args []string) int {
	fs := newFlagSet("profile use")
	root := fs.String("root", ".", "the repository whose store should record seat_profile")
	storePath := fs.String("store", "", "the loop's store (default: <root>/.tillr/state.db)")
	filePath := fs.String("file", "", "path to a policy file outside the per-user configuration directory")
	// Allow positional profile names before flags (e.g. `profile use a b --root /repo`).
	var leading []string
	for len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		leading = append(leading, args[0])
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return fail(errHelp)
		}
		return fail(drain.Usagef("%v", err))
	}
	names := append(leading, fs.Args()...)
	if *filePath != "" && len(names) > 0 {
		return fail(drain.Usagef("profile use: pass either <name> [<name>...] or --file <path>, not both"))
	}
	if *filePath == "" && len(names) == 0 {
		return fail(drain.Usagef("profile use needs <name> [<name>...] or --file <path>"))
	}
	// A profile use may create the store it records into, so a missing store is not refused:
	// the repository's store is the default, and the root's own .tillr/state.db otherwise.
	if err := storepath.Default(fs); err != nil {
		return fail(drain.Usagef("%v", err))
	}
	if *storePath == "" {
		*storePath = profileStoreFallback(*root)
	}

	ctx := context.Background()
	activeLabel := currentActiveProfileLabel(ctx, *root, *storePath)

	var sel drain.SeatProfileSelection
	if *filePath != "" {
		abs, err := filepath.Abs(*filePath)
		if err != nil {
			return fail(drain.Usagef("profile use --file %q: %v", *filePath, err))
		}
		abs = filepath.Clean(abs)
		p, err := readPolicy(*root, abs)
		if err != nil {
			return fail(err)
		}
		if p == nil {
			return fail(drain.Usagef("profile use: %s names no policy", abs))
		}
		if p.Hold != nil {
			return fail(formatHoldRefusal("policy "+abs, *p.Hold, activeLabel))
		}
		if err := p.RefuseDispatch("policy " + abs); err != nil {
			return fail(err)
		}
		if _, err := p.CheckAdaptersWithOrigin(*root); err != nil {
			return fail(formatInstallSupportError(err))
		}
		sel = drain.SeatProfileSelection{Path: abs}
	} else {
		parsed, err := drain.ParseProfileList(strings.Join(names, ","))
		if err != nil {
			return fail(err)
		}
		refs, err := drain.ResolveProfilePaths(parsed)
		if err != nil {
			return fail(err)
		}
		loaded := make([]*drain.Policy, 0, len(refs))
		for i, ref := range refs {
			p, err := readPolicy(*root, ref)
			if err != nil {
				return fail(err)
			}
			if p == nil {
				return fail(drain.Usagef("profile %q (%s) names no policy", parsed[i], ref))
			}
			if p.Hold != nil {
				return fail(formatHoldRefusal(fmt.Sprintf("profile %q", parsed[i]), *p.Hold, activeLabel))
			}
			if err := p.RefuseDispatch(fmt.Sprintf("profile %q", parsed[i])); err != nil {
				return fail(err)
			}
			if _, err := p.CheckAdaptersWithOrigin(*root); err != nil {
				return fail(formatInstallSupportError(err))
			}
			loaded = append(loaded, p)
		}
		if len(loaded) > 1 {
			if err := drain.CheckQuotaGroups(loaded...); err != nil {
				return fail(err)
			}
		}
		if len(parsed) == 1 {
			sel = drain.SeatProfileSelection{Profile: parsed[0]}
		} else {
			sel = drain.SeatProfileSelection{Profiles: parsed}
		}
	}

	previous, live, err := drain.SaveSeatProfile(ctx, *storePath, sel)
	if err != nil {
		return fail(err)
	}
	oldDisplay := activeLabel
	if previous != nil {
		oldDisplay = previous.Display()
	}
	fmt.Printf("seat_profile: %s -> %s\n", oldDisplay, sel.Display())
	if live {
		fmt.Println("live loop detected; will apply on the next pass")
	} else {
		fmt.Println("no live loop running; takes effect on the next start")
	}
	return 0
}

func currentActiveProfileLabel(ctx context.Context, root, storePath string) string {
	if state, err := policy.ReadPolicyState(root); err == nil {
		if len(state.Profiles) > 1 {
			return strings.Join(state.Profiles, ",")
		}
		if state.Profile != "" {
			return state.Profile
		}
		if state.Ref != "" {
			return state.Ref
		}
	}
	if sel, found, err := drain.ReadSeatProfile(ctx, storePath); err == nil && found {
		return sel.Display()
	}
	return "(none)"
}

func formatHoldRefusal(target string, hold policy.ProfileHold, active string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "profile use: %s is held and cannot be selected:\n  reason: %s", target, hold.Reason)
	if len(hold.DependsOn) > 0 {
		fmt.Fprintf(&b, "\n  depends_on: %s", strings.Join(hold.DependsOn, ", "))
	}
	fmt.Fprintf(&b, "\nactive profile remains: %s", active)
	return drain.Usagef("%s", b.String())
}

// profileStoreFallback answers the store a profile use creates when none exists yet: the
// main checkout's store for a root inside a repository, else the root's own store.
func profileStoreFallback(root string) string {
	if repo, ok, err := storepath.Repository(root); err == nil && ok {
		return storepath.Expected(repo)
	}
	return filepath.Join(root, ".tillr", "state.db")
}
