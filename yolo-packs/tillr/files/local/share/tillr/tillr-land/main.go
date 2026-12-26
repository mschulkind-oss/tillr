// Command tillr-land lands a judged head onto a trunk. It is the land utility of the tillr
// suite: main keeps the flags, the exit codes and the process lifecycle, and the land
// package keeps the schema, the one landing transaction and the squash.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// main flushes the SQLite trace on every route out of the process: before os.Exit,
// which skips defers, and through the deferred call when a panic unwinds this
// goroutine. Tracing off, each flush is one atomic load.
func main() {
	defer store.FlushSQLiteTraceAtExit()
	closeLog, err := tlog.Init(tlog.Config{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-land: logging unavailable: %v\n", err)
	}
	code := dispatch(os.Args[1:])
	closeLog()
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

// dispatch runs one face and answers its exit code. It is not named land because the land
// package is, and one spelling per concept leaves the package the name.
func dispatch(args []string) int {
	return dispatchWithWriters(args, os.Stdout, os.Stderr)
}

func dispatchWithWriters(args []string, stdout, stderr io.Writer) int {
	if handled, code := discovery.HandleMeta(args, stdout, stderr, tillrLandSchema); handled {
		return code
	}
	if len(args) == 0 {
		return fail(land.Usagef("a face is required: %s", faceList))
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, rootHelp)
		return record.ExitOK
	}
	if args[0] == "--version" {
		fmt.Fprintln(stdout, buildstamp.Read().String())
		return record.ExitOK
	}
	face, rest := args[0], args[1:]
	switch face {
	case "pass":
		return passFace(rest)
	case "one":
		return oneFace(rest)
	case "landing-proof":
		return landingProofFace(rest)
	default:
		return fail(land.Usagef("unknown face %q: want %s", face, faceList))
	}
}

// passFace lands one judged head. It is the landing transaction with nothing in front of it:
// the gate already ran, the verdict is the input, and the face squashes the change onto the
// trunk under the land lock. There is no queue between the gate and the trunk, which is why
// it takes the item, the run, the base and the head directly.
func passFace(args []string) int {
	fs := newFlagSet("pass")
	path := fs.String("store", "", "the store to write")
	repo := fs.String("repo", "", "the git repository whose trunk the landing moves")
	item := fs.String("item", "", "the board item the landing is for")
	run := fs.String("run", "", "the run whose head is being landed")
	base := fs.String("base", "", "the base sha the candidate's change is measured from")
	head := fs.String("head", "", "the head sha to land")
	messageFrom := fs.String("message-from", "", "the end of the worker commit range in base..head (default: head)")
	runDir := fs.String("run-dir", "", "the run's commit-list directory (default: <git-common-dir>/tillr/runs/<run>)")
	observed := fs.String("observed-trunk", "", "the loop's last observed trunk tip; a rewrite refuses the landing under the lock")
	baseRef := fs.String("base-ref", "", "the branch to land onto (default: the checkout's branch)")
	verdictPath := fs.String("verdict", "", "the gate.verdict record that judged the head")
	regeneratedPath := fs.String("regenerated-verdict", "", "the gate.verdict record for the commit a regenerated-tree-ungated refusal named")
	kind := fs.String("kind", land.KindFinal, "the landing kind: final or early")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	lockPath := fs.String("lock", "", "the land lock file; defaults to <git-common-dir>/land.lock")
	lockWait := fs.Duration("lock-timeout", 0, "how long the landing waits for the land lock; 0 waits until the context ends")
	var scopeOwns, sharedPaths []string
	scopeGlobFlag(fs, "scope-owns", "a repo-relative glob the drain's [scope] owns allows (repeatable); a changed path outside owns and shared-path refuses the landing", &scopeOwns)
	scopeGlobFlag(fs, "shared-path", "a repo-relative glob the item may change outside owns (repeatable)", &sharedPaths)
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" || *repo == "" || *item == "" || *run == "" || *base == "" || *head == "" || *verdictPath == "" {
		return fail(land.Usagef("pass needs --store <path>, --repo <dir>, --item <id>, --run <id>, --base <sha>, --head <sha> and --verdict <verdict.json>"))
	}
	at, err := land.Clock(*now)
	if err != nil {
		return fail(err)
	}
	verdict, err := readVerdict(*verdictPath)
	if err != nil {
		return fail(err)
	}
	var regenerated *land.Verdict
	if *regeneratedPath != "" {
		v, err := readVerdict(*regeneratedPath)
		if err != nil {
			return fail(err)
		}
		regenerated = &v
	}
	trunk, err := land.OpenTrunk(*repo)
	if err != nil {
		return fail(err)
	}
	ref := *baseRef
	if ref == "" {
		cfg, err := settings.Read(*repo)
		if err != nil {
			return fail(land.Usagef("%v", err))
		}
		if cfg.Trunk.Set {
			ref = cfg.TrunkBranch()
		} else if ref, err = trunk.Branch(); err != nil {
			return fail(err)
		}
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()

	req := land.LandingRequest{
		Kind: *kind, ItemID: *item, RunID: *run, BaseRef: ref, BaseSHA: *base, HeadSHA: *head,
		Verdict: verdict, RegeneratedVerdict: regenerated, At: at, LockPath: *lockPath, LockWait: *lockWait,
		MessageFrom: *messageFrom, RunDir: *runDir, ObservedTrunk: *observed,
		ObserveLock: os.Getenv("TILLR_LAND_OBSERVE") == "1",
		ScopeOwns:   scopeOwns, SharedPaths: sharedPaths,
	}
	landed, err := land.Land(ctx, s, trunk, req)
	if err != nil {
		return fail(err)
	}
	return reportLanding(landed, at)
}

func readVerdict(path string) (land.Verdict, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return land.Verdict{}, land.Usagef("reading %s: %v", path, err)
	}
	return land.DecodeVerdict(raw)
}

// oneFace gates and lands one branch in one command: the manual landing a coordinator runs
// when no drain is running. It is the gate program plus the landing transaction, and it
// holds the land lock for neither the gate nor the judgment, only for the landing.
func oneFace(args []string) int {
	fs := newFlagSet("one")
	path := fs.String("store", "", "the store to write")
	repo := fs.String("repo", "", "the git repository the branch is in")
	branch := fs.String("branch", "", "the branch to gate and land")
	trunkRef := fs.String("trunk", "", "the trunk ref the branch lands on (default: [trunk] branch in .tillr.toml, or "+settings.DefaultTrunkBranch+")")
	item := fs.String("item", "", "the item this landing is for; the run when omitted")
	run := fs.String("run", "", "the run id to file the landing under; derived from the head when omitted")
	gate := fs.String("gate", "", "the gate program: it prints a gate.verdict and exits 0 pass, 1 fail, anything else could not judge")
	kind := fs.String("kind", land.KindFinal, "the landing kind: final or early")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	lockPath := fs.String("lock", "", "the land lock file; defaults to <git-common-dir>/land.lock")
	lockWait := fs.Duration("lock-timeout", 0, "how long the landing waits for the land lock; 0 waits until the context ends")
	var scopeOwns, sharedPaths []string
	scopeGlobFlag(fs, "scope-owns", "a repo-relative glob the drain's [scope] owns allows (repeatable); a changed path outside owns and shared-path refuses the landing", &scopeOwns)
	scopeGlobFlag(fs, "shared-path", "a repo-relative glob the item may change outside owns (repeatable)", &sharedPaths)
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" || *repo == "" || *branch == "" || *gate == "" {
		return fail(land.Usagef("one needs --store <path>, --repo <dir>, --branch <ref> and --gate <program>"))
	}
	at, err := land.Clock(*now)
	if err != nil {
		return fail(err)
	}
	resolvedTrunk := *trunkRef
	if resolvedTrunk == "" {
		cfg, err := settings.Read(*repo)
		if err != nil {
			return fail(land.Usagef("%v", err))
		}
		resolvedTrunk = cfg.TrunkBranch()
	}
	trunk, err := land.OpenTrunk(*repo)
	if err != nil {
		return fail(err)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()

	req := land.OneRequest{
		Kind: *kind, Branch: *branch, Trunk: resolvedTrunk, Run: *run, Item: *item,
		Gate: strings.Fields(*gate), At: at, LockPath: *lockPath, LockWait: *lockWait,
		ScopeOwns: scopeOwns, SharedPaths: sharedPaths,
	}
	landed, err := land.One(ctx, s, trunk, req)
	if err != nil {
		return fail(err)
	}
	return reportLanding(landed, at)
}

// scopeGlobFlag registers a repeatable --name flag collecting repo-relative globs into globs.
// A glob settings would refuse (leading /, leading ./, a .. segment, empty) fails the usage
// exit here, so a landing never runs against a scope it could not have been given.
func scopeGlobFlag(fs *flag.FlagSet, name, usage string, globs *[]string) {
	fs.Func(name, usage, func(glob string) error {
		if !settings.ValidScopePattern(glob) {
			return land.Usagef("--%s %q is not a repo-relative glob", name, glob)
		}
		*globs = append(*globs, glob)
		return nil
	})
}

// reportLanding prints the record and answers the face's code: 0 for a landing, 1 for a
// completed negative answer (a squash conflict or a refusal), which is what the drain reads
// as "not landed" rather than as a failure of the step.
func reportLanding(landed land.Landing, at time.Time) int {
	if landed.Result == land.ResultRefused && landed.Reason == land.ReasonRegeneratorFailed && landed.Regeneration != nil && landed.Regeneration.Failure != nil {
		f := landed.Regeneration.Failure
		msg := f.RegeneratorID
		if f.Kind != "" {
			if msg != "" {
				msg += " (" + f.Kind + ")"
			} else {
				msg = f.Kind
			}
		}
		if f.Detail != "" {
			if msg != "" {
				msg += ": " + f.Detail
			} else {
				msg = f.Detail
			}
		}
		if len(f.Paths) > 0 {
			msg += "; reported paths: " + strings.Join(f.Paths, ", ")
		}
		fmt.Fprintf(os.Stderr, "tillr-land: regenerator-failed: %s\n", msg)
	}
	if code := printRecord(land.LandingRecord(landed, record.Envelope{CreatedAt: at})); code != record.ExitOK {
		return code
	}
	if landed.Result == land.ResultLanded {
		return record.ExitOK
	}
	return record.ExitNegative
}

// printRecord writes one record to stdout and answers the exit code of the write.
func printRecord(env record.Envelope) int {
	raw, err := record.Encode(env)
	if err != nil {
		return fail(land.Internalf("encoding the record: %v", err))
	}
	fmt.Println(string(raw))
	return record.ExitOK
}

// landingProofFace prints the gated and landed trees of the landing that moved the trunk to
// one commit, as one JSON record; it exits 1 when no landed row names the commit.
func landingProofFace(args []string) int {
	fs := newFlagSet("landing-proof")
	path := fs.String("store", "", "the store to read")
	commit := fs.String("trunk-after", "", "the trunk commit a landing produced")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" || *commit == "" {
		return fail(land.Usagef("landing-proof needs --store <path> and --trunk-after <sha>"))
	}
	proof, err := land.ReadProof(context.Background(), *path, *commit)
	if errors.Is(err, land.ErrNoLanding) {
		return fail(land.Externalf("%v %s", err, *commit))
	}
	if err != nil {
		return fail(openFailure(err))
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return fail(land.Internalf("encoding the record: %v", err))
	}
	fmt.Println(string(raw))
	return record.ExitOK
}

// faceList is this binary's faces, in the order the usage lines print them. One home, so
// the refusal, the unknown-face line and `--help` cannot disagree.
const faceList = "pass, one or landing-proof"

const rootHelp = `tillr-land — land judged heads onto a trunk.

Usage:
  tillr-land <face> [flags]
  tillr-land --version

Faces:
  pass           Land a head that already has a passing gate.verdict
  one            Gate and land a branch in one command
  landing-proof  Print the gated and landed trees for a trunk commit

Examples:
  tillr-land pass --store .tillr/state.db --repo . --item item-042 --run run-1 --base <base-sha> --head <head-sha> --verdict gate.verdict.json
  tillr-land one --store .tillr/state.db --repo . --branch feat/thing --trunk main --gate '<gate command>'
  tillr-land landing-proof --store .tillr/state.db --trunk-after <sha>

Run ` + "`tillr-land <face> --help`" + ` for one face's flags, or read ` + "`tools/tillr-land/README.md`" + ` for invariants and refusal conditions.
`

// errHelp is what parseFlags answers for a `--help`. A face's flags are the layer-1
// surface (docs/reference/tillr-distribution.md, "Documentation split"), so a help request is an answer and
// not a usage error: fail turns it into exit 0 and prints nothing.
var errHelp = errors.New("help requested")

func newFlagSet(face string) *flag.FlagSet {
	fs := flag.NewFlagSet("tillr-land "+face, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags turns a flag error into the usage exit, with the diagnostic on stderr.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return errHelp
		}
		return land.Usagef("%v", err)
	}
	if fs.NArg() > 0 {
		return land.Usagef("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// printHelp writes one face's flags to stdout, under the face's own name: a reader learns a
// flag from the binary and never from a document.
func printHelp(fs *flag.FlagSet) {
	fs.SetOutput(os.Stdout)
	fs.Usage()
}
