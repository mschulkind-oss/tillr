// Package loop implements the tillr-loop Git-landing definition hook adapter.
package loop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/discovery"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/siblings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

const Version = "0.1.0"

const (
	ExitPass     = 0
	ExitFail     = 1
	ExitUsage    = 2
	ExitExternal = 4
	ExitStalled  = 6
)

const (
	registryEnv = "TILLR_LOOP_REGISTRY"
	gateLogsDir = "logs"
	// goPackageVerdictsFile is the run directory file of passing Go package verdicts.
	goPackageVerdictsFile = "gate.go-packages.json"
	// goPackageVerdictsPriorFile names a same-item conflicted predecessor run ID.
	goPackageVerdictsPriorFile = "gate.go-packages.prior-run"
)

var hookNames = []string{"gate", "land", "verdict", "fixer-gate", "replay", "rolling"}

var programString = map[string]string{
	"gate":    "tools/tillr-loop/tillr-loop gate",
	"land":    "tools/tillr-loop/tillr-loop land",
	"verdict": "tools/tillr-loop/tillr-loop verdict",
}

const topHelpDoc = `tillr-loop: the Git-landing definition's hook program.

Usage:
  tillr-loop <step> [flags]
  tillr-loop <step> --help
  tillr-loop describe

Daily commands, in task order:
  gate        judge a candidate: run the registry's checks and record the verdict
  verdict     record a verdict for a candidate
  land        land a judged candidate on the trunk
  replay      re-run one named check on a clean checkout
  rolling     re-check trunk commits since a sha (or all)

Examples:
  tillr-loop describe
  tillr-loop replay --only go-test-tillr-loop
  tillr-loop rolling --all --check-argv

More: ` + "`tillr-loop <step> --help`" + ` lists one step's flags; tools/tillr-loop/README.md
is the full reference (steps, exit codes, candidate flags).

One executable answers the definition's hook program contract (see
../tillr/definition/README.md). Candidate adapters turn the loop's argv into real
` + "`tillr-gate`" + `, ` + "`tillr-land`" + ` and ` + "`tillr item`" + ` invocations and translate their exit codes.
Revision hooks run the drain's default repository checks. The embedded definition
leaves hooks unset; explicit step programs keep their existing behavior.

  tools/tillr-loop/tillr-loop gate    [--registry <check-directory>] <candidate flags>
  tools/tillr-loop/tillr-loop land    [--observed-trunk <sha>] [--base-ref <ref>] [--message-from <sha>] [--kind <kind>] <candidate flags>
  tools/tillr-loop/tillr-loop verdict --verdict pass <candidate flags>
  tools/tillr-loop/tillr-loop fixer-gate --only <check> <candidate flags>
  tools/tillr-loop/tillr-loop replay --only <check>
  tools/tillr-loop/tillr-loop rolling (--since <sha> | --all)
  tools/tillr-loop/tillr-loop describe                       # capabilities, runs nothing
  tools/tillr-loop/tillr-loop self-check <candidate flags>   # prints, runs nothing

The loop appends the candidate to whatever program string it is given (one flag per
field: --item --lane --run --worktree --base --head --root, plus the optional flags each
step's branches add), so the loop's argv carries no judgment: every value that decides *what* is judged
comes from a flag of this adapter's own, and every value that can be derived from the
candidate is derived here rather than defaulted to something convenient.

Exit codes: the loop reads gate as 0 pass / 1 fail / 6 stalled / anything else could-not-judge, land
as 0 landed / 1 not-landed, and verdict as 0 recorded / non-zero refused. Each adapter
translates the underlying program's code onto that contract; see README.md for the table.`

type Refusal struct {
	Code    int
	Message string
}

func (r *Refusal) Error() string {
	return r.Message
}

type Step struct {
	Argv   []string
	Cwd    string
	Stdout string
	Env    map[string]string
}

type Ctx struct {
	Item               string
	Lane               string
	Run                string
	Worktree           string
	Base               string
	Head               string
	Root               string
	Store              string
	WorkDir            string
	Now                string
	Registry           string
	GateProgram        string
	BaseRef            string
	MessageFrom        string
	ObservedTrunk      string
	RegeneratedVerdict string
	ScopeOwns          []string
	SharedPaths        []string
	Kind               string
	Verdict            string
	GateBin            string
	LandBin            string
	ItemBin            string
	PriorVerdictsRun   string
}

func (c Ctx) runDir() string       { return filepath.Join(c.WorkDir, c.Run) }
func (c Ctx) changeRecord() string { return filepath.Join(c.runDir(), "gate.change.json") }
func (c Ctx) planRecord() string   { return filepath.Join(c.runDir(), "gate.plan.json") }
func (c Ctx) verdictRecord() string {
	return filepath.Join(c.runDir(), "gate.verdict.json")
}

// Main is the CLI entrypoint for tillr-loop, taking arguments without argv[0].
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if handled, code := discovery.HandleMeta(args, stdout, stderr, tillrLoopSchema); handled {
		return code
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(stdout, topHelpDoc)
		if len(args) == 0 {
			return ExitUsage
		}
		return ExitPass
	}
	kind, rest := args[0], args[1:]
	if kind == "describe" {
		_, helpShown, exitVal := parseArgs("describe", rest, stdout, stderr)
		if helpShown || exitVal != ExitPass {
			return exitVal
		}
		return describe(stdout)
	}
	if !slices.Contains(hookNames, kind) && kind != "self-check" {
		fmt.Fprintf(stderr, "tillr-loop: %q is not a step: want %s, describe or self-check\n",
			kind, strings.Join(hookNames, ", "))
		return ExitUsage
	}
	parsed, helpShown, exitVal := parseArgs(kind, rest, stdout, stderr)
	if helpShown || exitVal != ExitPass {
		return exitVal
	}
	if parsed.checkArgv {
		return ExitPass
	}
	var err error
	var status int
	if kind == "replay" || kind == "rolling" || kind == "fixer-gate" {
		status, err = revisionCheck(kind, parsed, stdin, stdout, stderr)
	} else {
		var ctx Ctx
		ctx, err = buildContext(kind, parsed)
		if err == nil {
			if kind == "self-check" {
				status = printSelfCheck(ctx, stdout, stderr)
			} else {
				var steps []Step
				steps, err = compose(kind, ctx, false, stdout)
				if err == nil {
					status = execute(context.Background(), kind, steps, ctx.GateBin, stdin, stdout, stderr)
				}
			}
		}
	}
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			fmt.Fprintf(stderr, "tillr-loop %s: %s\n", kind, ref.Message)
			return ref.Code
		}
		fmt.Fprintf(stderr, "tillr-loop %s: %v\n", kind, err)
		return ExitExternal
	}
	return status
}

func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return realPath
	}
	return abs
}

func gitCmd(directory string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", directory}, args...)
	cmd := exec.Command("git", cmdArgs...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", &Refusal{
				Code: ExitExternal,
				Message: fmt.Sprintf("git -C %s %s answered exit %d: %s",
					directory, strings.Join(args, " "), exitErr.ExitCode(), strings.TrimSpace(errBuf.String())),
			}
		}
		return "", &Refusal{
			Code:    ExitExternal,
			Message: fmt.Sprintf("git is not runnable: %v", err),
		}
	}
	return strings.TrimSpace(outBuf.String()), nil
}

// nonLandingStoreCharter reports whether the named store (or ./.tillr/state.db
// when storePath is empty) declares a charter that does not land in Git.
func nonLandingStoreCharter(storePath string) (string, bool) {
	candidate := storePath
	if candidate == "" {
		candidate = filepath.Join(".", ".tillr", "state.db")
	}
	if _, err := os.Stat(candidate); err != nil {
		return "", false
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, candidate)
	if err != nil {
		return "", false
	}
	defer s.Close()
	completes, err := s.Completes(ctx)
	if err != nil || completes == "landing" {
		return "", false
	}
	return candidate, true
}

func resolveRoot(explicit, worktree, storePath string) (string, error) {
	if explicit != "" {
		return resolvePath(explicit), nil
	}
	if path, ok := nonLandingStoreCharter(storePath); ok {
		return "", &Refusal{
			Code:    ExitUsage,
			Message: fmt.Sprintf("no root: store %s uses a non-landing charter; name --root <directory> (refusing to resolve an enclosing git repository)", path),
		}
	}
	if os.Getenv("TILLR_NON_LANDING") == "1" {
		return "", &Refusal{
			Code:    ExitUsage,
			Message: "no root: non-landing store requires --root <directory> (refusing to resolve an enclosing git repository)",
		}
	}
	if worktree != "" {
		if common, err := gitCmd(worktree, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
			return filepath.Dir(resolvePath(common)), nil
		}
	}
	if top, err := gitCmd(".", "rev-parse", "--show-toplevel"); err == nil {
		return top, nil
	}
	return "", &Refusal{
		Code:    ExitUsage,
		Message: "no root: name --root <repository>, or run this adapter from the repository (the working directory is not a git checkout)",
	}
}

func resolveBaseRef(explicit, root string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	name, err := gitCmd(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	if name == "HEAD" {
		return "", &Refusal{
			Code: ExitUsage,
			Message: fmt.Sprintf("cannot derive the branch to land onto: %s is on a detached HEAD. Name --base-ref <branch>: a landing onto no branch is a landing in the wrong place",
				root),
		}
	}
	return name, nil
}

type recordEnvelope struct {
	RecordVersion int             `json:"record_version"`
	Kind          string          `json:"kind"`
	ID            string          `json:"id"`
	Producer      record.Producer `json:"producer"`
	CreatedAt     string          `json:"created_at"`
	Payload       any             `json:"payload"`
}

func makeEnvelope(kind, ident string, payload any, createdAt string) recordEnvelope {
	return recordEnvelope{
		RecordVersion: record.SupportedVersion,
		Kind:          kind,
		ID:            ident,
		Producer: record.Producer{
			System:  record.System,
			Utility: "tillr-loop",
			Version: Version,
		},
		CreatedAt: createdAt,
		Payload:   payload,
	}
}

func writeRecord(path string, body any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(body); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func pathDigest(path string, data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("path %s digest sha256:%s", path, hex.EncodeToString(sum[:]))
}

func itemBuildName(program string) string {
	target := program
	if found, err := exec.LookPath(program); err == nil {
		target = found
	}
	resolved := resolvePath(target)
	data, err := os.ReadFile(resolved)
	if err != nil {
		return fmt.Sprintf("path %s (cannot identify build: %v)", resolved, err)
	}
	if bytes.HasPrefix(data, []byte("#!")) {
		return "launcher " + pathDigest(resolved, data)
	}
	if goBin, err := exec.LookPath("go"); err == nil {
		out, err := exec.Command(goBin, "version", "-m", resolved).Output()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				fields := strings.Fields(line)
				if len(fields) == 2 && fields[0] == "build" && strings.HasPrefix(fields[1], "vcs.revision=") {
					return "revision " + strings.SplitN(fields[1], "=", 2)[1]
				}
			}
		}
	}
	return pathDigest(resolved, data)
}

func adapterBuildName() string {
	if stamp := os.Getenv("TILLR_LOOP_ADAPTER_BUILD"); stamp != "" {
		return stamp
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("path <unknown> (cannot identify build: %v)", err)
	}
	resolved := resolvePath(exe)
	data, err := os.ReadFile(resolved)
	if err != nil {
		return fmt.Sprintf("path %s (cannot identify build: %v)", resolved, err)
	}
	if root, err := gitCmd(filepath.Dir(resolved), "rev-parse", "--show-toplevel"); err == nil {
		if rel, err := filepath.Rel(root, resolved); err == nil && !strings.HasPrefix(rel, "..") {
			cmd := exec.Command("git", "-C", root, "show", "HEAD:"+filepath.ToSlash(rel))
			if committed, err := cmd.Output(); err == nil && bytes.Equal(committed, data) {
				if rev, err := gitCmd(root, "rev-parse", "HEAD"); err == nil {
					return "revision " + rev
				}
			}
		}
	}
	return pathDigest(resolved, data)
}

// selfExecutable and lookPath are the inputs of sibling resolution, named so a test can say
// which executable is asking and what PATH would answer.
var (
	selfExecutable = os.Executable
	lookPath       = exec.LookPath
)

// resolveSibling finds the program name beside this executable before PATH, refusing a
// partial bundle.
func resolveSibling(name string) (string, error) {
	self, _ := selfExecutable()
	return siblings.Resolve("", self, name, lookPath)
}

func requireBinary(name, def string, dry bool) (string, error) {
	if name == "" {
		name = def
	}
	if strings.Contains(name, "/") {
		return name, nil
	}
	found, err := resolveSibling(name)
	if err != nil {
		if dry {
			return name + " (MISSING)", nil
		}
		var partial *siblings.Error
		if errors.As(err, &partial) {
			return "", &Refusal{Code: ExitExternal, Message: partial.Msg + ": the step cannot judge, and a judge that could not run is not a candidate that failed"}
		}
		return "", &Refusal{
			Code:    ExitExternal,
			Message: fmt.Sprintf("%s is not beside this tillr-loop and not on PATH: the step cannot judge, and a judge that could not run is not a candidate that failed", name),
		}
	}
	return found, nil
}

func gateProgramArgs(program string) ([]string, error) {
	if program == "" {
		return nil, nil
	}
	words, err := shellSplit(program)
	if err != nil {
		return nil, &Refusal{Code: ExitUsage, Message: fmt.Sprintf("invalid --gate-program: %v", err)}
	}
	if len(words) == 0 {
		return nil, nil
	}
	args := []string{"--gate", words[0]}
	for _, w := range words[1:] {
		args = append(args, "--gate-arg", w)
	}
	return args, nil
}

func compose(kind string, ctx Ctx, dry bool, stdout io.Writer) ([]Step, error) {
	switch kind {
	case "gate":
		return composeGate(ctx, dry)
	case "land":
		return composeLand(ctx, dry)
	case "verdict":
		return composeVerdict(ctx, dry, stdout)
	default:
		return nil, fmt.Errorf("unknown composer %q", kind)
	}
}

func composeGate(ctx Ctx, dry bool) ([]Step, error) {
	gateBin, err := requireBinary(ctx.GateBin, "tillr-gate", dry)
	if err != nil {
		return nil, err
	}
	registry := ctx.Registry
	if registry == "" {
		configured, err := settings.ReadChecksDir(ctx.Worktree)
		if err != nil {
			return nil, &Refusal{Code: ExitUsage, Message: err.Error()}
		}
		registry = filepath.Join(ctx.Worktree, filepath.FromSlash(configured))
	}
	var gpArgs []string
	if ctx.GateProgram != "" {
		gpArgs, err = gateProgramArgs(ctx.GateProgram)
		if err != nil {
			return nil, err
		}
	} else {
		logs := filepath.Join(ctx.WorkDir, ctx.Run, "change-logs")
		gpArgs = []string{
			"--gate", gateBin,
			"--gate-arg", "change-gate",
			"--gate-arg", "--base", "--gate-arg", ctx.Base,
			"--gate-arg", "--head", "--gate-arg", ctx.Head,
			"--gate-arg", "--runner", "--gate-arg", gateBin,
			"--gate-arg", "--logs", "--gate-arg", logs,
		}
		if ctx.Registry != "" && !strings.HasSuffix(ctx.Registry, ".json") {
			checksDir := ctx.Registry
			if !filepath.IsAbs(checksDir) {
				if abs, err := filepath.Abs(checksDir); err == nil {
					checksDir = abs
				}
			}
			gpArgs = append(gpArgs, "--gate-arg", "--checks", "--gate-arg", checksDir)
		}
	}
	runArgv := []string{
		gateBin, "run",
		"--input", ctx.planRecord(),
		"--worktree", ctx.Worktree,
		"--output", ctx.verdictRecord(),
		"--logs", filepath.Join(ctx.runDir(), gateLogsDir),
	}
	runArgv = append(runArgv, gpArgs...)
	steps := []Step{
		{
			Argv: []string{
				gateBin, "change",
				"--item", ctx.Item,
				"--lane", ctx.Lane,
				"--run", ctx.Run,
				"--worktree", ctx.Worktree,
				"--base", ctx.Base,
				"--head", ctx.Head,
				"--now", ctx.Now,
				"--output", ctx.changeRecord(),
			},
			Cwd: ctx.Worktree,
		},
		{
			Argv: []string{
				gateBin, "plan",
				"--registry", registry,
				"--input", ctx.changeRecord(),
				"--output", ctx.planRecord(),
				"--root", ctx.Worktree,
			},
			Cwd: ctx.Worktree,
		},
		{
			Argv: runArgv,
			Cwd:  ctx.Worktree,
			// The gate records each passing Go package here as it completes; tillr-gate
			// change-gate materializes the reusable prior verdicts beside it.
			Env: func() map[string]string {
				env := map[string]string{
					"TILLR_GO_VERDICTS_OUT": filepath.Join(ctx.runDir(), goPackageVerdictsFile),
				}
				priorRun := strings.TrimSpace(ctx.PriorVerdictsRun)
				if priorRun == "" && !dry && ctx.WorkDir != "" && ctx.Run != "" {
					if raw, readErr := os.ReadFile(filepath.Join(ctx.runDir(), goPackageVerdictsPriorFile)); readErr == nil {
						priorRun = strings.TrimSpace(string(raw))
					}
				}
				if priorRun != "" {
					env["TILLR_GO_VERDICTS_PRIOR_RUN"] = priorRun
				}
				return env
			}(),
		},
	}
	if !dry {
		if err := os.MkdirAll(ctx.runDir(), 0o755); err != nil {
			return nil, &Refusal{Code: ExitExternal, Message: err.Error()}
		}
	}
	return steps, nil
}

func composeLand(ctx Ctx, dry bool) ([]Step, error) {
	if _, err := os.Stat(ctx.verdictRecord()); err != nil {
		return nil, &Refusal{
			Code:    ExitExternal,
			Message: fmt.Sprintf("the land step needs the gate's verdict at %s: a landing against no verdict would be a candidate nobody judged", ctx.verdictRecord()),
		}
	}
	baseRef, err := resolveBaseRef(ctx.BaseRef, ctx.Root)
	if err != nil {
		return nil, err
	}
	landBin, err := requireBinary(ctx.LandBin, "tillr-land", dry)
	if err != nil {
		return nil, err
	}
	argv := []string{
		landBin, "pass",
		"--store", ctx.Store,
		"--repo", ctx.Root,
		"--item", ctx.Item,
		"--run", ctx.Run,
		"--base", ctx.Base,
		"--head", ctx.Head,
		"--verdict", ctx.verdictRecord(),
		"--base-ref", baseRef,
		"--now", ctx.Now,
		"--run-dir", ctx.runDir(),
	}
	if ctx.MessageFrom != "" {
		argv = append(argv, "--message-from", ctx.MessageFrom)
	}
	if ctx.ObservedTrunk != "" {
		argv = append(argv, "--observed-trunk", ctx.ObservedTrunk)
	}
	if ctx.RegeneratedVerdict != "" {
		argv = append(argv, "--regenerated-verdict", ctx.RegeneratedVerdict)
	}
	if ctx.Kind != "" {
		argv = append(argv, "--kind", ctx.Kind)
	}
	for _, glob := range ctx.ScopeOwns {
		argv = append(argv, "--scope-owns", glob)
	}
	for _, glob := range ctx.SharedPaths {
		argv = append(argv, "--shared-path", glob)
	}
	return []Step{{Argv: argv, Cwd: ctx.Root}}, nil
}

type itemShowDoc struct {
	Payload struct {
		Criteria []map[string]json.RawMessage `json:"criteria"`
	} `json:"payload"`
}

type itemRejectionDoc struct {
	Kind    string `json:"kind"`
	Payload struct {
		Rule string `json:"rule"`
	} `json:"payload"`
}

func isDesignDocMissingRejection(raw []byte) bool {
	var rej itemRejectionDoc
	if err := json.Unmarshal(raw, &rej); err != nil {
		return false
	}
	return rej.Kind == item.RejectionKind && rej.Payload.Rule == "design-doc-missing"
}

func composeVerdict(ctx Ctx, dry bool, stdout io.Writer) ([]Step, error) {
	if ctx.Verdict != "pass" && ctx.Verdict != "pass-inherited" {
		return nil, &Refusal{
			Code: ExitUsage,
			Message: fmt.Sprintf("--verdict %q is refused: only pass or pass-inherited after a landing is allowed; a failed attempt must not freeze criteria. See docs/reference/tillr-judge-and-lifecycle.md#prevent-a-failed-landing-from-freezing-the-items-criteria",
				ctx.Verdict),
		}
	}
	itemBin, err := requireBinary(ctx.ItemBin, "tillr-item", dry)
	if err != nil {
		return nil, err
	}
	show := Step{
		Argv: []string{itemBin, "show", "--store", ctx.Store, "--item", ctx.Item, "--root", ctx.Root},
		Cwd:  ctx.Root,
	}
	if dry {
		return []Step{
			show,
			{
				Argv: []string{itemBin, "verdict", "record", "--store", ctx.Store, "--input", "<criterion record>", "--now", ctx.Now},
				Cwd:  ctx.Root,
			},
		}, nil
	}
	cmd := exec.Command(show.Argv[0], show.Argv[1:]...)
	cmd.Dir = show.Cwd
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	var shown itemShowDoc
	if err := cmd.Run(); err != nil {
		if isDesignDocMissingRejection(outBuf.Bytes()) {
			retryArgv := append(append([]string(nil), show.Argv...), "--allow-missing-design-doc")
			retryCmd := exec.Command(retryArgv[0], retryArgv[1:]...)
			retryCmd.Dir = show.Cwd
			outBuf.Reset()
			errBuf.Reset()
			retryCmd.Stdout = &outBuf
			retryCmd.Stderr = &errBuf
			if retryErr := retryCmd.Run(); retryErr != nil {
				code := ExitExternal
				var exitErr *exec.ExitError
				if errors.As(retryErr, &exitErr) {
					code = exitErr.ExitCode()
				}
				return nil, &Refusal{
					Code:    ExitExternal,
					Message: fmt.Sprintf("cannot name the item's criteria after design-doc-missing: %s show answered exit %d: %s", show.Argv[0], code, strings.TrimSpace(errBuf.String())),
				}
			}
			if err := json.Unmarshal(outBuf.Bytes(), &shown); err != nil {
				return nil, &Refusal{
					Code:    ExitExternal,
					Message: fmt.Sprintf("reading the item.record %s show printed: %v", itemBin, err),
				}
			}
		} else {
			code := ExitExternal
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			}
			return nil, &Refusal{
				Code:    ExitExternal,
				Message: fmt.Sprintf("cannot name the item's criteria: %s show answered exit %d: %s", show.Argv[0], code, strings.TrimSpace(errBuf.String())),
			}
		}
	} else if err := json.Unmarshal(outBuf.Bytes(), &shown); err != nil {
		return nil, &Refusal{
			Code:    ExitExternal,
			Message: fmt.Sprintf("reading the item.record %s show printed: %v", itemBin, err),
		}
	}
	if len(shown.Payload.Criteria) == 0 {
		return nil, &Refusal{
			Code:    ExitExternal,
			Message: fmt.Sprintf("item %s carries no criterion: a verdict retires criteria, and an item with none records no judgment", ctx.Item),
		}
	}
	var steps []Step
	for _, rawCrit := range shown.Payload.Criteria {
		var cid string
		if rawID, ok := rawCrit["criterion_id"]; ok {
			_ = json.Unmarshal(rawID, &cid)
		}
		var text string
		if rawText, ok := rawCrit["text"]; ok {
			_ = json.Unmarshal(rawText, &text)
		}
		rawClass, hasClass := rawCrit["claim_class"]
		if !hasClass {
			return nil, &Refusal{
				Code: ExitExternal,
				Message: fmt.Sprintf("criterion %s has no claim_class field: tillr-item build is older than the adapter; tillr-item build: %s; adapter build: %s. Rebuild the tillr programs together and restart the loop",
					cid, itemBuildName(itemBin), adapterBuildName()),
			}
		}
		var claimClass string
		if err := json.Unmarshal(rawClass, &claimClass); err != nil || !item.IsValidClaimClass(claimClass) {
			return nil, &Refusal{
				Code:    ExitExternal,
				Message: fmt.Sprintf("criterion %s has no valid stored claim_class", cid),
			}
		}
		if claimClass == item.ClaimLiveRun {
			fmt.Fprintf(stdout, "left criterion %s: stored claim class %s is proved after landing\n", cid, claimClass)
			continue
		}
		if claimClass != item.ClaimVerification {
			fmt.Fprintf(stdout, "left criterion %s: stored claim class %s requires a non-mechanical verdict\n", cid, claimClass)
			continue
		}
		rec := makeEnvelope(
			item.VerdictRecordKind,
			fmt.Sprintf("verdict-%s-%s", ctx.Item, cid),
			item.VerdictPayload{
				ItemID:        ctx.Item,
				CriterionID:   cid,
				CriterionHash: item.CriterionHash(text),
				Verdict:       item.VerdictDone,
				ClaimClass:    item.ClaimVerification,
				Evidence:      []string{ctx.verdictRecord(), "run:" + ctx.Run, "head:" + ctx.Head},
				EvaluatedHead: ctx.Head,
				ActorKind:     item.ActorMechanical,
			},
			ctx.Now,
		)
		path := filepath.Join(ctx.runDir(), fmt.Sprintf("item.verdict.%s.json", cid))
		if err := writeRecord(path, rec); err != nil {
			return nil, &Refusal{Code: ExitExternal, Message: err.Error()}
		}
		steps = append(steps, Step{
			Argv: []string{itemBin, "verdict", "record", "--store", ctx.Store, "--input", path, "--now", ctx.Now},
			Cwd:  ctx.Root,
		})
	}
	return steps, nil
}

// closeStepOutput closes a step's stdout file. It is a variable so a test can make the close
// fail, which a real file rarely does.
var closeStepOutput = func(f *os.File) error { return f.Close() }

func invoke(ctx context.Context, step Step, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	started := time.Now()
	cmd := exec.CommandContext(ctx, step.Argv[0], step.Argv[1:]...)
	cmd.Dir = step.Cwd
	cmd.Stdin = stdin
	cmd.Stderr = stderr
	if childEnv := tlog.EnvForChild(ctx); len(step.Env) > 0 || len(childEnv) > 0 {
		env := os.Environ()
		for k, v := range step.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = append(env, childEnv...)
	}
	var outFile *os.File
	if step.Stdout != "" {
		if err := os.MkdirAll(filepath.Dir(step.Stdout), 0o755); err != nil {
			return ExitExternal, err
		}
		var err error
		outFile, err = os.Create(step.Stdout)
		if err != nil {
			return ExitExternal, err
		}
		cmd.Stdout = outFile
	} else {
		cmd.Stdout = stdout
	}
	runErr := cmd.Run()
	dur := time.Since(started)
	waitMS := dur.Milliseconds()
	if outFile != nil {
		// A step's stdout is its record: a close that fails after a successful run means the
		// bytes may not be on disk, so it fails the step. A failed run keeps its own error.
		if closeErr := closeStepOutput(outFile); closeErr != nil && runErr == nil {
			tlog.Event(ctx, tlog.LoopStepResult, tlog.Info, "loop.step.result", tlog.Int("cycle", 0), tlog.Str("step", ""), tlog.Str("kind", ""), tlog.Str("child_bin", filepath.Base(step.Argv[0])), tlog.Int("attempt", 1), tlog.Int("exit_code", ExitExternal), tlog.Int64("wait_ms", waitMS), tlog.DurMS("dur_ms", dur), tlog.Str("outcome", "error"))
			return ExitExternal, closeErr
		}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			code := exitErr.ExitCode()
			tlog.Event(ctx, tlog.LoopStepResult, tlog.Info, "loop.step.result", tlog.Int("cycle", 0), tlog.Str("step", ""), tlog.Str("kind", ""), tlog.Str("child_bin", filepath.Base(step.Argv[0])), tlog.Int("attempt", 1), tlog.Int("exit_code", code), tlog.Int64("wait_ms", waitMS), tlog.DurMS("dur_ms", dur), tlog.Str("outcome", "exit"))
			return code, nil
		}
		tlog.Event(ctx, tlog.LoopStepResult, tlog.Info, "loop.step.result", tlog.Int("cycle", 0), tlog.Str("step", ""), tlog.Str("kind", ""), tlog.Str("child_bin", filepath.Base(step.Argv[0])), tlog.Int("attempt", 1), tlog.Int("exit_code", ExitExternal), tlog.Int64("wait_ms", waitMS), tlog.DurMS("dur_ms", dur), tlog.Str("outcome", "error"))
		return ExitExternal, runErr
	}
	tlog.Event(ctx, tlog.LoopStepResult, tlog.Info, "loop.step.result", tlog.Int("cycle", 0), tlog.Str("step", ""), tlog.Str("kind", ""), tlog.Str("child_bin", filepath.Base(step.Argv[0])), tlog.Int("attempt", 1), tlog.Int("exit_code", ExitPass), tlog.Int64("wait_ms", waitMS), tlog.DurMS("dur_ms", dur), tlog.Str("outcome", "ok"))
	return ExitPass, nil
}

// startLoopSpan opens a tlog span with a static registered module constant for one judged hook kind.
func startLoopSpan(ctx context.Context, kind string, steps int) (context.Context, *tlog.Span) {
	attr := tlog.Int("steps", steps)
	switch kind {
	case "gate":
		return tlog.Start(ctx, tlog.LoopGate, tlog.Info, kind, attr)
	case "land":
		return tlog.Start(ctx, tlog.LoopLand, tlog.Info, kind, attr)
	case "verdict":
		return tlog.Start(ctx, tlog.LoopVerdict, tlog.Info, kind, attr)
	default:
		return tlog.Start(ctx, tlog.LoopDispatch, tlog.Info, kind, attr)
	}
}

var loopDecisionByStatus = map[int][2]string{
	ExitPass:     {"continue", "step-passed"},
	ExitExternal: {"retry", "retryable-step"},
	ExitStalled:  {"retry", "retryable-step"},
}

func execute(ctx context.Context, kind string, steps []Step, gateBin string, stdin io.Reader, stdout, stderr io.Writer) (status int) {
	startLoopStart := time.Now()
	ctx, span := startLoopSpan(ctx, kind, len(steps))
	defer func() {
		span.End(fmt.Sprintf("exit-%d", status))
		action, reason := "stop", "completed"
		if d, ok := loopDecisionByStatus[status]; ok {
			action, reason = d[0], d[1]
		}
		outcome := "error"
		if status == ExitPass {
			outcome = "ok"
		}
		tlog.Event(ctx, tlog.LoopStepResult, tlog.Info, "loop.step.result", tlog.Int("cycle", 0), tlog.Str("step", kind), tlog.Str("kind", kind), tlog.Str("child_bin", ""), tlog.Int("attempt", 1), tlog.Int("exit_code", status), tlog.Int64("wait_ms", 0), tlog.DurMS("dur_ms", time.Since(startLoopStart)), tlog.Str("outcome", outcome))
		tlog.Event(ctx, tlog.LoopDecision, tlog.Info, "loop.decision", tlog.Str("action", action), tlog.Str("reason_code", reason))
	}()
	judgedFrom := len(steps) - 1
	if kind == "verdict" {
		judgedFrom = 0
	}
	for _, step := range steps[:judgedFrom] {
		prepStatus, err := invoke(ctx, step, stdin, stdout, stderr)
		if err != nil || prepStatus != ExitPass {
			fmt.Fprintf(stderr, "tillr-loop %s: %s %s could not prepare the judgment: exit %d\n",
				kind, filepath.Base(step.Argv[0]), step.Argv[1], prepStatus)
			return ExitExternal
		}
	}
	stepStatus := ExitPass
	for _, step := range steps[judgedFrom:] {
		var err error
		stepStatus, err = invoke(ctx, step, stdin, stdout, stderr)
		if err != nil || stepStatus != ExitPass {
			break
		}
	}
	if kind == "gate" {
		obs := []checkresult.Observation{{
			Source:   checkresult.JudgingProgram,
			ExitCode: &stepStatus,
		}}
		payload, err := json.Marshal(obs)
		if err != nil {
			fmt.Fprintf(stderr, "tillr-loop gate: could not judge: tillr-gate classify: %v\n", err)
			return ExitExternal
		}
		classifyBin := gateBin
		if classifyBin == "" {
			resolved, err := resolveSibling("tillr-gate")
			if err != nil {
				fmt.Fprintf(stderr, "tillr-loop gate: could not judge: tillr-gate classify: %v\n", err)
				return ExitExternal
			}
			classifyBin = resolved
		}
		cmd := exec.Command(classifyBin, "classify")
		cmd.Stdin = bytes.NewReader(payload)
		var outBuf bytes.Buffer
		cmd.Stdout = &outBuf
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(stderr, "tillr-loop gate: could not judge: tillr-gate classify: %v\n", err)
			return ExitExternal
		}
		var answers []checkresult.Result
		if err := json.Unmarshal(outBuf.Bytes(), &answers); err != nil ||
			len(answers) != 1 ||
			answers[0].Detail == "" ||
			!validOutcome(answers[0].Outcome) {
			fmt.Fprintf(stderr, "tillr-loop gate: could not judge: tillr-gate classify: invalid classification response\n")
			return ExitExternal
		}
		res := answers[0]
		switch res.Outcome {
		case checkresult.Pass:
			return ExitPass
		case checkresult.Fail:
			return ExitFail
		case checkresult.Unknown:
			if res.Detail == checkresult.DetailStalled {
				return ExitStalled
			}
		}
	} else if kind == "verdict" {
		return stepStatus
	} else if stepStatus == ExitPass || stepStatus == ExitFail {
		return stepStatus
	}
	last := steps[len(steps)-1]
	fmt.Fprintf(stderr, "tillr-loop %s: %s %s answered exit %d: no judgment was made\n",
		kind, filepath.Base(last.Argv[0]), last.Argv[1], stepStatus)
	return ExitExternal
}

func validOutcome(o checkresult.Outcome) bool {
	switch o {
	case checkresult.Pass, checkresult.Fail, checkresult.Unknown, checkresult.Unavailable, checkresult.Disabled:
		return true
	default:
		return false
	}
}

func buildContext(kind string, args parsedArgs) (Ctx, error) {
	root, err := resolveRoot(args.root, args.worktree, args.store)
	if err != nil {
		return Ctx{}, err
	}
	workDir := args.workDir
	if workDir == "" {
		workDir = settings.EffectiveLoopDir(root)
	}
	now := args.now
	if now == "" {
		now = time.Now().UTC().Format("2006-01-02T15:04:05Z")
	}
	store := args.store
	if store == "" {
		store = filepath.Join(root, ".tillr", "state.db")
	}
	registry := args.registry
	if registry == "" {
		registry = os.Getenv(registryEnv)
	}
	return Ctx{
		Item:               args.item,
		Lane:               args.lane,
		Run:                args.run,
		Worktree:           resolvePath(args.worktree),
		Base:               args.base,
		Head:               args.head,
		Root:               root,
		Store:              store,
		WorkDir:            workDir,
		Now:                now,
		Registry:           registry,
		GateProgram:        args.gateProgram,
		BaseRef:            args.baseRef,
		MessageFrom:        args.messageFrom,
		ObservedTrunk:      args.observedTrunk,
		RegeneratedVerdict: args.regeneratedVerdict,
		ScopeOwns:          args.scopeOwns,
		SharedPaths:        args.sharedPaths,
		Kind:               args.kind,
		Verdict:            args.verdict,
		GateBin:            args.tillrGate,
		LandBin:            args.tillrLand,
		ItemBin:            args.tillrItem,
	}, nil
}

func printSelfCheck(ctx Ctx, stdout, stderr io.Writer) int {
	fmt.Fprintln(stdout, "tillr-loop self-check: one tick's three judgments, and the argv behind them")
	laneDisplay := ctx.Lane
	if laneDisplay == "" {
		laneDisplay = "-"
	}
	fmt.Fprintf(stdout, "tick    item=%s lane=%s run=%s base=%s head=%s worktree=%s\n",
		ctx.Item, laneDisplay, ctx.Run, ctx.Base, ctx.Head, ctx.Worktree)
	missing := false
	for _, kind := range []string{"gate", "land", "verdict"} {
		fmt.Fprintf(stdout, "\n%-7s %s\n", kind, programString[kind])
		steps, err := compose(kind, ctx, true, stdout)
		if err != nil {
			var ref *Refusal
			code := ExitExternal
			msg := err.Error()
			if errors.As(err, &ref) {
				code = ref.Code
				msg = ref.Message
			}
			fmt.Fprintf(stdout, "        REFUSED (exit %d): %s\n", code, msg)
			missing = true
			continue
		}
		for _, step := range steps {
			quoted := make([]string, len(step.Argv))
			for i, w := range step.Argv {
				quoted[i] = shellQuote(w)
			}
			shown := strings.Join(quoted, " ")
			if step.Stdout != "" {
				shown += " > " + shellQuote(step.Stdout)
			}
			if len(step.Env) > 0 {
				keys := make([]string, 0, len(step.Env))
				for k := range step.Env {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				pairs := make([]string, len(keys))
				for i, k := range keys {
					pairs[i] = k + "=" + step.Env[k]
				}
				shown += "  (" + strings.Join(pairs, " ") + ")"
			}
			if strings.Contains(shown, "MISSING") {
				missing = true
			}
			fmt.Fprintf(stdout, "        %s    (in %s)\n", shown, step.Cwd)
		}
	}
	fmt.Fprintf(stdout, "\nloop    tillr drain loop --root %s --gate %s --land %s --verdict %s\n",
		shellQuote(ctx.Root),
		shellQuote(programString["gate"]),
		shellQuote(programString["land"]),
		shellQuote(programString["verdict"]))
	if missing {
		fmt.Fprintln(stderr, "\ntillr-loop self-check: a judge is missing or a step refused: the loop would stop rather than pass a candidate nobody judged")
		return ExitExternal
	}
	return ExitPass
}

func describe(stdout io.Writer) int {
	hooks := make(map[string][]string, len(hookNames))
	for _, name := range hookNames {
		hooks[name] = describeFlagNames(name)
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"hooks": hooks}); err != nil {
		return ExitExternal
	}
	return ExitPass
}

func revisionCheck(kind string, args parsedArgs, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	workDir := ""
	if kind == "fixer-gate" {
		actual, err := gitCmd(args.worktree, "rev-parse", "HEAD")
		if err != nil || actual != args.head {
			return 0, &Refusal{Code: ExitExternal, Message: "named check could not judge: --head is not checked out"}
		}
		workDir = args.worktree
	}
	targetDir := "."
	if workDir != "" {
		targetDir = workDir
	}
	checksDir, err := settings.ReadChecksDir(targetDir)
	if err != nil {
		return 0, &Refusal{Code: ExitExternal, Message: err.Error()}
	}
	scratch := os.Getenv("YOLO_DURABLE_DIR")
	if scratch == "" {
		if _, nonLanding := nonLandingStoreCharter(args.store); nonLanding || os.Getenv("TILLR_NON_LANDING") == "1" {
			if args.root != "" {
				scratch = resolvePath(args.root)
			} else {
				scratch = "."
			}
		} else if common, err := gitCmd(targetDir, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil && common != "" {
			scratch = common
		} else {
			scratch = "."
		}
	}
	logs := filepath.Join(scratch, "tillr-loop-revision-logs", strconv.Itoa(os.Getpid()))
	runner, err := resolveSibling("tillr-gate")
	if err != nil {
		return 0, &Refusal{Code: ExitExternal, Message: "cannot run revision check: " + err.Error()}
	}
	base := "HEAD"
	if kind == "rolling" && args.since != "" {
		base = args.since
	}
	argv := []string{
		runner, "checks", "--heavy-tree", "--base", base, "--head", "HEAD",
		"--worktree", ".", "--checks", checksDir, "--logs", logs,
	}
	if kind != "rolling" {
		var scope, tier string
		globBase := filepath.FromSlash(checksDir)
		if workDir != "" {
			globBase = filepath.Join(workDir, globBase)
		}
		matches, _ := filepath.Glob(filepath.Join(globBase, "*.json"))
		sort.Strings(matches)
		for _, p := range matches {
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var decl struct {
				ID    string `json:"id"`
				Scope string `json:"scope"`
				Tier  string `json:"tier"`
			}
			if err := json.Unmarshal(data, &decl); err != nil {
				continue
			}
			if decl.ID == args.only {
				scope, tier = decl.Scope, decl.Tier
			}
		}
		switch {
		case scope == "tree" && tier == "heavy":
			argv = append(argv, "--only", args.only)
		case scope == "tree" && tier == "fast":
			argv = []string{
				runner, "tree-check", "--only", args.only,
				"--base", "HEAD", "--head", "HEAD", "--runner", runner,
				"--checks", checksDir,
			}
		case scope == "change" && tier == "heavy" && kind == "fixer-gate":
			argv = []string{runner, "checks", "--base", args.base, "--head", args.head,
				"--worktree", ".", "--checks", checksDir, "--logs", logs, "--only", args.only}
		case scope == "change" && kind == "replay":
			fmt.Fprintf(stderr, "tillr-loop replay: %s is a diff-scoped (change) check; nothing to judge on a whole-tree replay, skipped\n", args.only)
			return ExitPass, nil
		default:
			expected := "a supported declaration"
			if kind == "replay" {
				expected = "a whole-tree declaration"
			}
			return 0, &Refusal{
				Code:    ExitExternal,
				Message: fmt.Sprintf("named check could not judge: %s is not %s in %s", args.only, expected, checksDir),
			}
		}
	}
	if stdin == os.Stdin && stdout == os.Stdout && stderr == os.Stderr {
		execPath := argv[0]
		if !filepath.IsAbs(execPath) {
			resolved, lookErr := resolveSibling(execPath)
			if lookErr != nil {
				return 0, &Refusal{Code: ExitExternal, Message: fmt.Sprintf("cannot run revision check: %v", lookErr)}
			}
			execPath = resolved
		}
		if workDir != "" {
			if chdirErr := os.Chdir(workDir); chdirErr != nil {
				return 0, &Refusal{Code: ExitExternal, Message: fmt.Sprintf("cannot run revision check: %v", chdirErr)}
			}
		}
		if execErr := syscall.Exec(execPath, argv, os.Environ()); execErr != nil {
			return 0, &Refusal{Code: ExitExternal, Message: fmt.Sprintf("cannot run revision check: %v", execErr)}
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 0, &Refusal{Code: ExitExternal, Message: fmt.Sprintf("cannot run revision check: %v", err)}
	}
	return ExitPass, nil
}

func isShellSafe(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		strings.ContainsRune("_@%+=:,./-", r)
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !isShellSafe(r) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func shellSplit(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	escaped := false

	for _, r := range s {
		if escaped {
			if inDouble && r != '"' && r != '\\' && r != '$' && r != '`' && r != '\n' {
				cur.WriteByte('\\')
			}
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}
		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		if inDouble {
			if r == '\\' {
				escaped = true
			} else if r == '"' {
				inDouble = false
			} else {
				cur.WriteRune(r)
			}
			inToken = true
			continue
		}
		if unicode.IsSpace(r) {
			if inToken {
				words = append(words, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}
		switch r {
		case '\\':
			escaped = true
			inToken = true
		case '\'':
			inSingle = true
			inToken = true
		case '"':
			inDouble = true
			inToken = true
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped || inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote or escape in %q", s)
	}
	if inToken {
		words = append(words, cur.String())
	}
	return words, nil
}
