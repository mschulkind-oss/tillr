package roll

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type rollSession struct {
	root       string
	live       string
	tip        string
	store      string
	noRequest  bool
	retirement *WatchRetirement
	deps       *Deps

	verifyModules bool
	baseEnv       []string
	buildEnv      []string
	marker        string
	work          string
	source        string
	stage         string

	old          map[string]BuildFact
	programs     []string
	hasWatch     bool
	schemaRoll   bool
	retireAfter  string
	answers      map[string]string
	newFacts     map[string]BuildFact
	reportStatus int
	lastErr      error
	failStep     string
	failDetail   string
	transitions  []TransitionResult
	proof        *RollProof
}

func newRollSession(root, live, tip string, noRequest bool, store string, retirement *WatchRetirement, deps *Deps) (*rollSession, error) {
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(filepath.Dir(live), "tillr-roll-")
	if err != nil {
		return nil, err
	}
	baseEnv := filteredEnv(os.Environ(), "TILLR_SQLITE_TRACE", "TILLR_ROLL_VERIFICATION")
	buildEnv := append(append([]string(nil), baseEnv...), "CGO_ENABLED=0")
	skipTests := deps != nil && deps.SkipTests
	if skipTests {
		fmt.Fprintln(deps.stderr(), "tillr-roll: --skip-tests set; skipping module verification")
	}
	return &rollSession{
		root:          root,
		live:          live,
		tip:           tip,
		store:         store,
		noRequest:     noRequest,
		retirement:    retirement,
		deps:          deps,
		verifyModules: deps.shouldVerifyModules(),
		baseEnv:       baseEnv,
		buildEnv:      buildEnv,
		marker:        filepath.Join(filepath.Dir(live), WatchRetire),
		work:          work,
		source:        filepath.Join(work, "source"),
		stage:         filepath.Join(work, "stage"),
	}, nil
}

func (s *rollSession) close() {
	if s.work != "" {
		_ = os.RemoveAll(s.work)
	}
}

func (s *rollSession) run(ctx context.Context) (int, error) {
	state := StateInitialized
	fail := func(err error) (int, error) {
		s.lastErr = err
		step := ""
		detail := err.Error()
		var rf *RollFailedError
		if errors.As(err, &rf) {
			step = rf.Step
			detail = rf.Detail
		}
		if res, fErr := Step(ctx, state, EventFail, FailInput{Step: step, Detail: detail}, s); fErr == nil {
			s.transitions = append(s.transitions, res)
		}
		return 1, err
	}

	for !state.IsTerminal() {
		var (
			res TransitionResult
			err error
		)
		switch state {
		case StateInitialized:
			res, err = Step(ctx, state, EventCheckStore, CheckStoreInput{Store: s.store}, s)
		case StateStoreChecked:
			res, err = Step(ctx, state, EventCheckout, CheckoutInput{
				Root:    s.root,
				Tip:     s.tip,
				WorkDir: s.work,
			}, s)
		case StateCheckedOut:
			res, err = Step(ctx, state, EventVerify, VerifyInput{
				Root:          s.root,
				SourceDir:     s.source,
				WorkDir:       s.work,
				Tip:           s.tip,
				Store:         s.store,
				VerifyModules: s.verifyModules,
			}, s)
		case StateVerified:
			res, err = Step(ctx, state, EventBuild, BuildInput{
				Root:      s.root,
				SourceDir: s.source,
				StageDir:  s.stage,
				Tip:       s.tip,
			}, s)
		case StateBuilt:
			res, err = Step(ctx, state, EventSmoke, SmokeInput{
				ProgramCount: len(s.programs),
			}, s)
		case StateSmoked:
			res, err = Step(ctx, state, EventCheckLoop, CheckLoopInput{
				SourceDir: s.source,
				StageDir:  s.stage,
				Store:     s.store,
			}, s)
		case StateLoopChecked:
			res, err = Step(ctx, state, EventApplyInstall, ApplyInstallInput{
				StageDir:   s.stage,
				LiveDir:    s.live,
				Tip:        s.tip,
				Store:      s.store,
				SchemaRoll: s.schemaRoll,
				HasWatch:   s.hasWatch,
			}, s)
		case StateSchemaStaged, StateInstalled:
			if s.noRequest {
				res, err = Step(ctx, state, EventFinalizeRoll, FinalizeRollInput{
					NoRequest:   s.noRequest,
					LiveDir:     s.live,
					Tip:         s.tip,
					RetireAfter: s.retireAfter,
				}, s)
			} else {
				res, err = Step(ctx, state, EventRequestRestart, RequestRestartInput{
					NoRequest:  s.noRequest,
					LiveDir:    s.live,
					Root:       s.root,
					SchemaRoll: s.schemaRoll,
				}, s)
			}
		case StateAwaitingRestart:
			if pollErr := s.pollAndReportRestart(); pollErr != nil {
				return fail(pollErr)
			}
			res, err = Step(ctx, state, EventConfirmRestart, ConfirmRestartInput{
				Store:       s.store,
				LiveDir:     s.live,
				Root:        s.root,
				Tip:         s.tip,
				RetireAfter: s.retireAfter,
			}, s)
		default:
			return fail(errors.New("unexpected roll state: " + string(state)))
		}
		if err != nil {
			return fail(err)
		}
		s.transitions = append(s.transitions, res)
		state = res.To
	}

	if state == StateFailed {
		if s.lastErr != nil {
			return 1, s.lastErr
		}
		return 1, nil
	}
	if s.proof != nil && s.reportStatus == 0 {
		if err := SaveRollProof(s.live, *s.proof); err != nil {
			fmt.Fprintf(s.deps.stderr(), "tillr-roll: roll proof not saved: %v\n", err)
		}
	}
	return s.reportStatus, nil
}

func (s *rollSession) SkipVerification(_ context.Context, in VerifyInput) (bool, error) {
	return !in.VerifyModules, nil
}

func (s *rollSession) ShouldVerify(_ context.Context, in VerifyInput) (bool, error) {
	return in.VerifyModules, nil
}

func (s *rollSession) NeedsSchemaRoll(_ context.Context, in ApplyInstallInput) (bool, error) {
	return in.SchemaRoll, nil
}

func (s *rollSession) NeedsStandardInstall(_ context.Context, in ApplyInstallInput) (bool, error) {
	return !in.SchemaRoll, nil
}

func (s *rollSession) NoRestartRequested(_ context.Context, in FinalizeRollInput) (bool, error) {
	return in.NoRequest, nil
}

func (s *rollSession) RestartRequested(_ context.Context, in RequestRestartInput) (bool, error) {
	return !in.NoRequest, nil
}

func (s *rollSession) RestartReportPassed(_ context.Context, _ ConfirmRestartInput) (bool, error) {
	return s.reportStatus == 0, nil
}

func (s *rollSession) RestartReportFailed(_ context.Context, _ ConfirmRestartInput) (bool, error) {
	return s.reportStatus != 0, nil
}

func (s *rollSession) CheckStoreFacts(_ context.Context, in CheckStoreInput) (CheckStoreOutput, error) {
	if err := s.deps.stepped("store check", func() error {
		var err error
		s.old, err = s.deps.builds(in.Store)
		return err
	}); err != nil {
		return CheckStoreOutput{}, err
	}
	return CheckStoreOutput{RolesLoaded: len(s.old)}, nil
}

func (s *rollSession) CheckoutCleanSource(_ context.Context, in CheckoutInput) (CheckoutOutput, error) {
	if err := s.deps.stepped("checkout", func() error {
		return s.deps.cleanCheckout(in.Root, in.Tip, s.source, in.Root)
	}); err != nil {
		return CheckoutOutput{}, err
	}
	return CheckoutOutput{SourceDir: s.source}, nil
}

func (s *rollSession) VerifyCommitModules(_ context.Context, in VerifyInput) (VerifyOutput, error) {
	if s.deps != nil && s.deps.TestCommit != nil {
		if err := s.deps.testCommit(in.Root, in.SourceDir, in.WorkDir, in.Tip, in.Store, s.old, s.buildEnv); err != nil {
			return VerifyOutput{}, err
		}
		return VerifyOutput{Verified: true}, nil
	}
	proof, err := ScoreCommit(in.Root, in.SourceDir, in.WorkDir, in.Tip, in.Store, s.live, s.old, s.buildEnv, s.deps)
	if err != nil {
		return VerifyOutput{}, err
	}
	if len(proof.FailedModules) > 0 {
		ok, reason := DecideRatchet(LoadRollProof(s.live), proof)
		if !ok {
			detail := fmt.Sprintf("failing modules: %s; %s", strings.Join(proof.FailedModules, ", "), reason)
			return VerifyOutput{}, &RollFailedError{Step: "verify modules", Cause: errors.New(detail), Detail: detail}
		}
		proof.Partial = true
		fmt.Fprintf(s.deps.stderr(), "tillr-roll: WARNING partial roll (%s); still failing: %s\n", reason, strings.Join(proof.FailedModules, ", "))
	}
	s.proof = &proof
	return VerifyOutput{Verified: true}, nil
}

func (s *rollSession) BuildStagedPrograms(_ context.Context, in BuildInput) (BuildOutput, error) {
	if err := os.MkdirAll(in.StageDir, 0o755); err != nil {
		return BuildOutput{}, err
	}
	webBuilt := false
	if isDir(filepath.Join(in.SourceDir, "tools/tillr-view")) {
		var err error
		webBuilt, err = ensureWebDist(in.Root, in.SourceDir, in.Tip, s.old, s.buildEnv, s.deps)
		if err != nil {
			return BuildOutput{}, err
		}
	}
	hasWatch := isDir(filepath.Join(in.SourceDir, "tools/tillr-watch"))
	var programs []string
	for _, module := range Modules {
		if module == "watch" && !hasWatch {
			continue
		}
		name := "tillr-" + module
		if module == "cli" {
			name = "tillr"
		}
		target := filepath.Join(in.StageDir, name)
		moduleDir := filepath.Join(in.SourceDir, "tools", "tillr-"+module)
		buildArgs := []string{"go", "build", "-buildvcs=true"}
		if module == "view" {
			if !webBuilt && !isFile(filepath.Join(moduleDir, "web/dist/index.html")) {
				return BuildOutput{}, &RollFailedError{Step: "build " + name, Detail: "web/dist/index.html is absent from the checkout"}
			}
			buildArgs = append(buildArgs, "-tags", "observatory")
		}
		buildArgs = append(buildArgs, "-o", target, ".")
		if err := s.deps.stepped("build "+name, func() error {
			_, err := s.deps.run(buildArgs, RunOpts{Dir: moduleDir, Env: s.buildEnv})
			return err
		}); err != nil {
			return BuildOutput{}, err
		}
		programs = append(programs, target)
	}
	for _, cmd := range CmdPrograms {
		pkgDir := filepath.Join(in.SourceDir, "tools", cmd.Module, filepath.FromSlash(cmd.Pkg))
		if !isDir(pkgDir) {
			continue
		}
		target := filepath.Join(in.StageDir, cmd.Name)
		moduleDir := filepath.Join(in.SourceDir, "tools", cmd.Module)
		buildArgs := []string{"go", "build", "-buildvcs=true", "-o", target, cmd.Pkg}
		if err := s.deps.stepped("build "+cmd.Name, func() error {
			_, err := s.deps.run(buildArgs, RunOpts{Dir: moduleDir, Env: s.buildEnv})
			return err
		}); err != nil {
			return BuildOutput{}, err
		}
		programs = append(programs, target)
	}
	s.programs = programs
	s.hasWatch = hasWatch
	return BuildOutput{ProgramCount: len(programs), HasWatch: hasWatch}, nil
}

func (s *rollSession) SmokeStagedPrograms(_ context.Context, _ SmokeInput) (SmokeOutput, error) {
	for _, program := range s.programs {
		prog := program
		if err := s.deps.stepped("smoke "+filepath.Base(prog), func() error {
			_, err := s.deps.run([]string{prog, "--help"}, RunOpts{DiscardStdout: true})
			return err
		}); err != nil {
			return SmokeOutput{}, err
		}
	}
	return SmokeOutput{Smoked: true}, nil
}

func (s *rollSession) CheckLoopCompatibility(_ context.Context, in CheckLoopInput) (CheckLoopOutput, error) {
	checkArgs := []string{filepath.Join(in.StageDir, DrainProgram), "loop", "--check", "--json", "--root", in.SourceDir, "--store", in.Store}
	for _, face := range []string{"gate", "land", "verdict"} {
		checkArgs = append(checkArgs, "--"+face, "tillr-loop "+face)
	}
	checkArgs = append(checkArgs, loopArgsFromEnv(os.Getenv(LoopArgsEnv))...)
	checkEnv := withEnvVar(s.baseEnv, "PATH", in.StageDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var checkedRes CmdResult
	if err := s.deps.stepped("loop check", func() error {
		var err error
		checkedRes, err = s.deps.run(checkArgs, RunOpts{Dir: in.SourceDir, Env: checkEnv})
		return err
	}); err != nil {
		return CheckLoopOutput{}, err
	}
	s.schemaRoll = schemaRollRequired(checkedRes.Stdout)

	scenarioRun, err := s.deps.runScenarios(s.root, in.SourceDir, in.StageDir, s.work, s.tip, in.Store, s.buildEnv)
	if err != nil {
		return CheckLoopOutput{}, err
	}
	if scenarioRun != "" {
		drainDigest, dErr := Digest(filepath.Join(in.StageDir, DrainProgram))
		if dErr != nil {
			return CheckLoopOutput{}, &RollFailedError{Step: "scenario suite", Cause: dErr, Detail: dErr.Error()}
		}
		if err := s.deps.stepped("store check", func() error {
			return s.deps.recordScenarioAdmission(in.Store, drainDigest, s.tip, scenarioRun)
		}); err != nil {
			return CheckLoopOutput{}, err
		}
	}

	if err := s.deps.stepped("store check", func() error {
		var err error
		s.old, err = s.deps.builds(in.Store)
		return err
	}); err != nil {
		return CheckLoopOutput{}, err
	}
	return CheckLoopOutput{SchemaRoll: s.schemaRoll}, nil
}

func (s *rollSession) StageSchemaRollInstall(_ context.Context, in ApplyInstallInput) (ApplyInstallOutput, error) {
	if err := os.MkdirAll(in.LiveDir, 0o755); err != nil {
		return ApplyInstallOutput{}, err
	}
	var pending string
	if err := s.deps.stepped("stage schema roll", func() error {
		var err error
		pending, err = StageSchemaRoll(in.StageDir, in.LiveDir, in.Tip, in.Store)
		return err
	}); err != nil {
		return ApplyInstallOutput{}, err
	}
	if err := removeIgnoringNotExist(s.deps, s.marker); err != nil {
		return ApplyInstallOutput{}, err
	}
	if !in.HasWatch {
		s.retireAfter = pending
	}
	return ApplyInstallOutput{RetireAfter: s.retireAfter}, nil
}

type installedBinary struct {
	source      string
	destination string
	backup      string
	installed   bool
}

func (s *rollSession) ApplyStandardInstall(_ context.Context, in ApplyInstallInput) (ApplyInstallOutput, error) {
	if err := os.MkdirAll(in.LiveDir, 0o755); err != nil {
		return ApplyInstallOutput{}, err
	}

	moved := make([]installedBinary, 0, len(s.programs))
	rollback := func(cause error) error {
		if err := s.rollbackStandardInstall(moved); err != nil {
			return fmt.Errorf("%w (rollback failed: %v)", cause, err)
		}
		return cause
	}
	for _, program := range s.programs {
		entry := installedBinary{source: program, destination: filepath.Join(in.LiveDir, filepath.Base(program))}
		if err := s.deps.stepped("install", func() error {
			if _, err := os.Lstat(entry.destination); err == nil {
				backup, err := reserveInstallBackup(entry.destination)
				if err != nil {
					return err
				}
				if err := s.deps.rename(entry.destination, backup); err != nil {
					return err
				}
				entry.backup = backup
			} else if !os.IsNotExist(err) {
				return err
			}
			if err := s.deps.rename(entry.source, entry.destination); err != nil {
				return err
			}
			entry.installed = true
			return nil
		}); err != nil {
			moved = append(moved, entry)
			return ApplyInstallOutput{}, rollback(err)
		}
		moved = append(moved, entry)
	}
	if !in.HasWatch {
		if err := s.deps.stepped("install", s.retirement.MoveAside); err != nil {
			return ApplyInstallOutput{}, rollback(err)
		}
	}

	stamp := filepath.Join(filepath.Dir(in.LiveDir), Rolled)
	if info, err := os.Stat(stamp); err == nil && info.IsDir() {
		return ApplyInstallOutput{}, rollback(&os.PathError{Op: "rename", Path: stamp, Err: syscall.EISDIR})
	} else if err != nil && !os.IsNotExist(err) {
		return ApplyInstallOutput{}, rollback(err)
	}
	stampTemp, err := prepareAtomicFile(stamp, []byte(in.Tip+"\n"))
	if err != nil {
		return ApplyInstallOutput{}, rollback(err)
	}
	defer func() { _ = os.Remove(stampTemp) }()
	if err := removeIgnoringNotExist(s.deps, s.marker); err != nil {
		return ApplyInstallOutput{}, rollback(err)
	}
	if err := s.deps.rename(stampTemp, stamp); err != nil {
		return ApplyInstallOutput{}, rollback(err)
	}
	for _, entry := range moved {
		if entry.backup != "" {
			_ = os.Remove(entry.backup)
		}
	}
	return ApplyInstallOutput{}, nil
}

func reserveInstallBackup(path string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".backup-")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Remove(name); err != nil {
		return "", err
	}
	return name, nil
}

func (s *rollSession) rollbackStandardInstall(moved []installedBinary) error {
	var rollbackErr error
	for i := len(moved) - 1; i >= 0; i-- {
		entry := moved[i]
		if entry.installed {
			if err := s.deps.remove(entry.destination); err != nil && !os.IsNotExist(err) {
				rollbackErr = errors.Join(rollbackErr, err)
				continue
			}
		}
		if entry.backup != "" {
			if err := s.deps.rename(entry.backup, entry.destination); err != nil {
				rollbackErr = errors.Join(rollbackErr, err)
			}
		}
	}
	return rollbackErr
}

func prepareAtomicFile(path string, payload []byte) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-")
	if err != nil {
		return "", err
	}
	name := file.Name()
	failed := true
	defer func() {
		if failed {
			_ = file.Close()
			_ = os.Remove(name)
		}
	}()
	if err := file.Chmod(0o644); err != nil {
		return "", err
	}
	if _, err := file.Write(payload); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	failed = false
	return name, nil
}

func (s *rollSession) FinalizeNoRestart(_ context.Context, in FinalizeRollInput) (FinalizeRollOutput, error) {
	roles := []string{"drain", "view"}
	answers := map[string]string{
		"drain": "not-requested",
		"view":  "not-requested",
	}
	status, err := Report(s.old, s.old, answers, roles, in.LiveDir, s.deps.stdout())
	if err != nil {
		return FinalizeRollOutput{Status: 1}, err
	}
	if status == 0 && in.RetireAfter != "" {
		if err := PublishWatchRetirement(s.marker, in.Tip, in.RetireAfter); err != nil {
			return FinalizeRollOutput{Status: 1}, err
		}
	}
	s.reportStatus = status
	return FinalizeRollOutput{Status: status}, nil
}

func (s *rollSession) RequestSchemaRollRestarts(ctx context.Context, in RequestRestartInput) (RequestRestartOutput, error) {
	drainAnswer := s.deps.restart(ctx, in.LiveDir, in.Root, "drain")
	viewAnswer := "not-requested"
	if drainAnswer == "restarted" {
		viewAnswer = s.deps.restart(ctx, in.LiveDir, in.Root, "view")
	}
	s.answers = map[string]string{
		"drain": drainAnswer,
		"view":  viewAnswer,
	}
	return RequestRestartOutput{DrainAnswer: drainAnswer, ViewAnswer: viewAnswer}, nil
}

func (s *rollSession) RequestStandardRestarts(ctx context.Context, in RequestRestartInput) (RequestRestartOutput, error) {
	roles := []string{"drain", "view"}
	answers := make(map[string]string, 2)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, role := range roles {
		r := role
		wg.Add(1)
		go func() {
			defer wg.Done()
			ans := s.deps.restart(ctx, in.LiveDir, in.Root, r)
			mu.Lock()
			answers[r] = ans
			mu.Unlock()
		}()
	}
	wg.Wait()
	s.answers = answers
	return RequestRestartOutput{
		DrainAnswer: answers["drain"],
		ViewAnswer:  answers["view"],
	}, nil
}

func (s *rollSession) pollAndReportRestart() error {
	roles := []string{"drain", "view"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		newFacts, err := s.deps.builds(s.store)
		if err != nil {
			return err
		}
		ready := true
		for _, role := range roles {
			if s.answers[role] == "restarted" && newFacts[role].Seq <= s.old[role].Seq {
				ready = false
				break
			}
		}
		if ready || !time.Now().Before(deadline) {
			status, err := Report(s.old, newFacts, s.answers, roles, s.live, s.deps.stdout())
			if err != nil {
				return err
			}
			s.newFacts = newFacts
			s.reportStatus = status
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s *rollSession) FinalizeRestartSuccess(_ context.Context, in ConfirmRestartInput) (ConfirmRestartOutput, error) {
	if in.RetireAfter != "" {
		if pathExists(in.RetireAfter) {
			if err := PublishWatchRetirement(s.marker, in.Tip, in.RetireAfter); err != nil {
				return ConfirmRestartOutput{Status: 1}, err
			}
		} else if StampedCommit(in.LiveDir) == in.Tip {
			if err := s.deps.stepped("install", s.retirement.MoveAside); err != nil {
				return ConfirmRestartOutput{Status: 1}, err
			}
		}
	}
	return ConfirmRestartOutput{Status: 0}, nil
}

func (s *rollSession) FailRestartReport(_ context.Context, _ ConfirmRestartInput) (ConfirmRestartOutput, error) {
	return ConfirmRestartOutput{Status: 1}, nil
}

func (s *rollSession) CaptureRollFailure(_ context.Context, in FailInput) (FailOutput, error) {
	s.failStep = in.Step
	s.failDetail = in.Detail
	return FailOutput(in), nil
}
