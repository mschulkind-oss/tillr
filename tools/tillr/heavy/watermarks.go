package heavy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// CheckWatermarksFile is the authoritative per-check watermark ledger under tillr-gate/.
	CheckWatermarksFile = "check-watermarks.json"
	// CheckWatermarksVersion is the current schema version of CheckWatermarks.
	CheckWatermarksVersion = 1
)

// CheckWatermark records the proof state and effective scope of one named check.
type CheckWatermark struct {
	CheckID          string    `json:"check_id"`
	Status           string    `json:"status"`
	GreenCommit      string    `json:"green_commit,omitempty"`
	GreenTreeSHA     string    `json:"green_tree_sha,omitempty"`
	ProvedAt         time.Time `json:"proved_at,omitempty"`
	CarriedFrom      string    `json:"carried_from,omitempty"`
	LastJudgedCommit string    `json:"last_judged_commit,omitempty"`
	RedSinceCommit   string    `json:"red_since_commit,omitempty"`
	RedSinceAt       time.Time `json:"red_since_at,omitempty"`
	Reads            []string  `json:"reads,omitempty"`
	ObservedReads    []string  `json:"observed_reads,omitempty"`
	EffectiveReads   []string  `json:"effective_reads,omitempty"`
	Remember         *bool     `json:"remember,omitempty"`
	FailingUnits     []string  `json:"failing_units,omitempty"`
	FixerItem        string    `json:"fixer_item,omitempty"`
}

// CheckWatermarks is the versioned ledger stored in check-watermarks.json.
type CheckWatermarks struct {
	Version   int                       `json:"version"`
	UpdatedAt time.Time                 `json:"updated_at"`
	Checks    map[string]CheckWatermark `json:"checks"`
	Trunk     Trunk                     `json:"trunk,omitempty"`
}

// Trunk is the canonical current-tip verdict stored with per-check watermarks.
type Trunk struct {
	TipSHA        string    `json:"tip_sha,omitempty"`
	GreenSHA      string    `json:"green_sha,omitempty"`
	Green         bool      `json:"green"`
	RedSinceAt    time.Time `json:"red_since_at,omitempty"`
	FailingChecks []string  `json:"failing_checks,omitempty"`
}

// TrunkHealth is the resolved projection of the persisted trunk verdict and current tip.
type TrunkHealth struct {
	TipSHA        string
	GreenSHA      string
	Green         bool
	RedSinceAt    time.Time
	FailingChecks []string
}

// RedAge reports the observed age of this tip's red episode.
func (h TrunkHealth) RedAge(now time.Time) (time.Duration, bool) {
	if h.Green || h.TipSHA == "" || h.RedSinceAt.IsZero() {
		return 0, false
	}
	age := now.Sub(h.RedSinceAt)
	if age < 0 {
		age = 0
	}
	return age, true
}

// ReadTrunkHealth reads the canonical watermark snapshot and resolves the configured trunk tip.
// A moved or unproved tip is unknown rather than red; malformed persisted state is an error.
func ReadTrunkHealth(ctx context.Context, root, storePath, trunkBranch string) (TrunkHealth, error) {
	ref := trunkBranch
	if ref == "" {
		cfg, err := settings.Read(root)
		if err != nil {
			return TrunkHealth{}, err
		}
		ref = cfg.TrunkRef()
	} else if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	tip, tipErr := GitOutput(ctx, root, "rev-parse", ref+"^{commit}")
	if tipErr != nil {
		tip = ""
	}
	dir, err := Directory(ctx, root)
	if err != nil {
		return TrunkHealth{}, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, CheckWatermarksFile))
	if os.IsNotExist(err) {
		return TrunkHealth{TipSHA: tip}, nil
	}
	if err != nil {
		return TrunkHealth{}, err
	}
	var snapshot CheckWatermarks
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return TrunkHealth{}, fmt.Errorf("corrupt %s: %w", CheckWatermarksFile, err)
	}
	if snapshot.Version != CheckWatermarksVersion || snapshot.Checks == nil {
		return TrunkHealth{}, fmt.Errorf("invalid %s: version=%d", CheckWatermarksFile, snapshot.Version)
	}
	if storePath != "" {
		if err := translateWatermarkSHAs(ctx, storePath, &snapshot); err != nil {
			return TrunkHealth{}, err
		}
	}
	t := snapshot.Trunk
	emptyTrunk := t.TipSHA == "" && t.GreenSHA == "" && !t.Green && t.RedSinceAt.IsZero() && len(t.FailingChecks) == 0
	if !emptyTrunk && (t.TipSHA == "" || t.GreenSHA == "" && t.Green || t.Green && !t.RedSinceAt.IsZero() || t.Green && len(t.FailingChecks) != 0) {
		return TrunkHealth{}, fmt.Errorf("invalid trunk record in %s", CheckWatermarksFile)
	}
	if !t.RedSinceAt.IsZero() && t.RedSinceAt.Location() != time.UTC {
		return TrunkHealth{}, fmt.Errorf("invalid trunk red_since_at in %s", CheckWatermarksFile)
	}
	if !slices.IsSorted(t.FailingChecks) {
		return TrunkHealth{}, fmt.Errorf("unsorted trunk failing_checks in %s", CheckWatermarksFile)
	}
	if tip == "" || t.TipSHA != tip {
		return TrunkHealth{TipSHA: tip, GreenSHA: t.GreenSHA}, nil
	}
	return TrunkHealth{TipSHA: tip, GreenSHA: t.GreenSHA, Green: t.Green, RedSinceAt: t.RedSinceAt, FailingChecks: slices.Clone(t.FailingChecks)}, nil
}

// WatermarkVerdict describes one check outcome passed to AdvanceWatermark.
// When Outcome is empty, AdvanceWatermark evaluates carry-forward across changedSincePrior.
type WatermarkVerdict struct {
	CheckID       string
	Outcome       checkresult.Outcome
	Reads         []string
	ObservedReads []string
	Remember      *bool
	FailingUnits  []string
	FixerItem     string
}

// CheckDeclaration carries the active declaration metadata needed for migration and pruning.
type CheckDeclaration struct {
	CheckID  string
	Reads    []string
	Remember *bool
}

// ReadsCoverPath answers whether any declared read path covers path.
func ReadsCoverPath(reads []string, path string) bool {
	path = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(path)), "./")
	for _, r := range reads {
		r = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r)), "./")
		if r == "." || r == "" || path == r || strings.HasPrefix(path, r+"/") {
			return true
		}
	}
	return false
}

// EffectiveCheckReads resolves the effective scope for a check: observed_reads when
// non-empty on a red check, otherwise declared reads, falling back to ["."] when empty.
func EffectiveCheckReads(status string, reads, observedReads []string) []string {
	if status == "red" && len(observedReads) > 0 {
		return slices.Clone(observedReads)
	}
	if len(reads) > 0 {
		return slices.Clone(reads)
	}
	return []string{"."}
}

func isWholeTreeReads(reads []string) bool {
	if len(reads) == 0 {
		return true
	}
	for _, r := range reads {
		cleaned := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r)), "./")
		if cleaned == "." || cleaned == "" {
			return true
		}
	}
	return false
}

// ScopesOverlap reports whether any path in candidatePaths overlaps checkReads using
// ReadsCoverPath prefix semantics. Empty candidatePaths returns (false, nil).
// Empty checkReads falls back to whole-tree ["."].
func ScopesOverlap(candidatePaths, checkReads []string) (bool, []string) {
	if len(candidatePaths) == 0 {
		return false, nil
	}
	effective := checkReads
	if len(effective) == 0 {
		effective = []string{"."}
	}
	seen := make(map[string]struct{}, len(candidatePaths))
	var matched []string
	for _, raw := range candidatePaths {
		p := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(raw)), "./")
		if p == "" || p == "." {
			continue
		}
		if ReadsCoverPath(effective, p) {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				matched = append(matched, p)
			}
		}
	}
	if len(matched) == 0 {
		return false, nil
	}
	slices.Sort(matched)
	return true, matched
}

// WatermarkScopesOverlap resolves observed_reads vs declared reads on wm and calls ScopesOverlap.
func WatermarkScopesOverlap(candidatePaths []string, wm CheckWatermark) (bool, []string) {
	if len(candidatePaths) == 0 {
		return false, nil
	}
	reads := wm.Reads
	if len(reads) == 0 {
		reads = wm.EffectiveReads
	}
	effective := EffectiveCheckReads(wm.Status, reads, wm.ObservedReads)
	return ScopesOverlap(candidatePaths, effective)
}

// AdvanceWatermark is the pure state transition for one check's watermark,
// routed through the statemap-generated Step router.
func AdvanceWatermark(prior CheckWatermark, tip, tipTree string, changedSincePrior []string, verdict WatermarkVerdict, now time.Time) CheckWatermark {
	in := AdvanceWatermarkInput{Prior: prior, Tip: tip, TipTree: tipTree, ChangedSincePrior: changedSincePrior, Verdict: verdict, NowUnixNano: now.UTC().UnixNano()}
	ctx := context.Background()
	var tr TransitionResult
	var err error
	switch WatermarkStateForStatus(prior.Status) {
	case StateWmGreen:
		tr, err = Step(ctx, StateWmGreen, EventAdvanceWatermark, in, DefaultHandlers{})
	case StateWmRed:
		tr, err = Step(ctx, StateWmRed, EventAdvanceWatermark, in, DefaultHandlers{})
	default:
		tr, err = Step(ctx, StateWmUnknown, EventAdvanceWatermark, in, DefaultHandlers{})
	}
	if err != nil {
		return prior
	}
	out, ok := tr.Output.(AdvanceWatermarkOutput)
	if !ok {
		return prior
	}
	return out.Next
}

// ReadActiveHeavyDeclarations reads active scope="tree", tier="heavy" check declarations.
// If the configured checks directory does not exist, it returns (nil, nil).
func ReadActiveHeavyDeclarations(root string) (map[string]CheckDeclaration, error) {
	if root == "" {
		return nil, nil
	}
	configured, err := settings.ReadChecksDir(root)
	if err != nil {
		return nil, nil
	}
	checksDir := filepath.Join(root, filepath.FromSlash(configured))
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	decls := make(map[string]CheckDeclaration)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		if err := addActiveHeavyDeclaration(decls, raw); err != nil {
			return nil, err
		}
	}
	return decls, nil
}

// ReadActiveHeavyDeclarationsAtCommit reads settings and declarations from the same Git tree.
func ReadActiveHeavyDeclarationsAtCommit(ctx context.Context, root, commit string) (map[string]CheckDeclaration, error) {
	const config = ".tillr.toml"
	entry, err := GitOutput(ctx, root, "ls-tree", "--full-tree", "-z", commit, "--", config)
	if err != nil {
		return nil, err
	}
	checksDir := settings.DefaultChecksDir
	if entry != "" {
		raw, err := GitOutput(ctx, root, "show", commit+":"+config)
		if err != nil {
			return nil, err
		}
		checksDir, err = settings.ParseChecksDir(commit+":"+config, []byte(raw))
		if err != nil {
			return nil, err
		}
	}
	entry, err = GitOutput(ctx, root, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", checksDir)
	if err != nil || entry == "" {
		return nil, err
	}
	if !strings.HasPrefix(entry, "040000 tree ") {
		return nil, fmt.Errorf("%s:%s: expected a checks directory", commit, checksDir)
	}
	entries, err := GitOutput(ctx, root, "ls-tree", "-z", commit+":"+checksDir)
	if err != nil {
		return nil, err
	}
	var objects strings.Builder
	var paths []string
	for _, entry := range strings.Split(entries, "\x00") {
		meta, name, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(meta, "040000 tree ") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := commit + ":" + checksDir + "/" + name
		fields := strings.Fields(meta)
		if len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755") {
			return nil, fmt.Errorf("%s: expected a check declaration file", path)
		}
		objects.WriteString(fields[2] + "\n")
		paths = append(paths, path)
	}
	decls := make(map[string]CheckDeclaration)
	if len(paths) == 0 {
		return decls, nil
	}
	// One batch reads all declaration blobs; the floor is evaluated after each check.
	cmd := gitCommandContext(ctx, root, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(objects.String())
	batch, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading check declarations at %s: %w", commit, err)
	}
	for _, path := range paths {
		header, payload, ok := bytes.Cut(batch, []byte{'\n'})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("%s: unexpected git cat-file header %q", path, header)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(payload) || payload[size] != '\n' {
			return nil, fmt.Errorf("%s: invalid git cat-file payload", path)
		}
		if err := addActiveHeavyDeclaration(decls, payload[:size]); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		batch = payload[size+1:]
	}
	return decls, nil
}

func addActiveHeavyDeclaration(decls map[string]CheckDeclaration, raw []byte) error {
	var check struct {
		ID       string   `json:"id"`
		Scope    string   `json:"scope"`
		Tier     string   `json:"tier"`
		Reads    []string `json:"reads"`
		Remember *bool    `json:"remember"`
	}
	if err := json.Unmarshal(raw, &check); err != nil {
		return err
	}
	if check.Scope == "tree" && check.Tier == "heavy" && check.ID != "" {
		decls[check.ID] = CheckDeclaration{
			CheckID:  check.ID,
			Reads:    check.Reads,
			Remember: check.Remember,
		}
	}
	return nil
}

// ReadCheckWatermarks loads check-watermarks.json, migrating from legacy files on first read,
// pruning deleted/renamed checks when activeChecks is non-nil, translating SHAs across
// trunk_rewrites when storePath is non-empty, and falling back to status="unknown" on corrupt JSON.
func ReadCheckWatermarks(ctx context.Context, root, dir, storePath string, activeChecks map[string]CheckDeclaration) (CheckWatermarks, error) {
	path := filepath.Join(dir, CheckWatermarksFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			wm := migrateCheckWatermarks(ctx, root, dir, activeChecks)
			if storePath != "" {
				if trErr := translateWatermarkSHAs(ctx, storePath, &wm); trErr != nil {
					return wm, trErr
				}
			}
			return wm, nil
		}
		return fallbackUnknownWatermarks(activeChecks), err
	}
	var wm CheckWatermarks
	if err := json.Unmarshal(raw, &wm); err != nil {
		return fallbackUnknownWatermarks(activeChecks), fmt.Errorf("corrupt %s: %w", CheckWatermarksFile, err)
	}
	if wm.Version != CheckWatermarksVersion || wm.Checks == nil {
		return fallbackUnknownWatermarks(activeChecks), fmt.Errorf("invalid %s: version=%d", CheckWatermarksFile, wm.Version)
	}
	applyActiveDeclarations(&wm, activeChecks)
	if storePath != "" {
		if trErr := translateWatermarkSHAs(ctx, storePath, &wm); trErr != nil {
			return wm, trErr
		}
	}
	return wm, nil
}

func fallbackUnknownWatermarks(activeChecks map[string]CheckDeclaration) CheckWatermarks {
	wm := CheckWatermarks{
		Version: CheckWatermarksVersion,
		Checks:  make(map[string]CheckWatermark, len(activeChecks)),
	}
	for id, decl := range activeChecks {
		wm.Checks[id] = CheckWatermark{
			CheckID:        id,
			Status:         "unknown",
			Reads:          slices.Clone(decl.Reads),
			EffectiveReads: EffectiveCheckReads("unknown", decl.Reads, nil),
			Remember:       decl.Remember,
		}
	}
	return wm
}

func applyActiveDeclarations(wm *CheckWatermarks, activeChecks map[string]CheckDeclaration) {
	if activeChecks == nil {
		return
	}
	for id := range wm.Checks {
		if _, ok := activeChecks[id]; !ok && !isNamedGoTestSelectorID(id) {
			delete(wm.Checks, id)
		}
	}
	for id, decl := range activeChecks {
		c, ok := wm.Checks[id]
		if !ok {
			wm.Checks[id] = CheckWatermark{
				CheckID:        id,
				Status:         "unknown",
				Reads:          slices.Clone(decl.Reads),
				EffectiveReads: EffectiveCheckReads("unknown", decl.Reads, nil),
				Remember:       decl.Remember,
			}
			continue
		}
		c.CheckID = id
		if decl.Reads != nil {
			c.Reads = slices.Clone(decl.Reads)
		}
		if decl.Remember != nil {
			c.Remember = decl.Remember
		}
		c.EffectiveReads = EffectiveCheckReads(c.Status, c.Reads, c.ObservedReads)
		wm.Checks[id] = c
	}
}

// isNamedGoTestSelectorID reports whether id is a go-test:<module>:<pkg>:<TestName>
// selector. Targeted replay writes one watermark per selector; these keys are not
// declared checks, so activeChecks pruning must keep them. They never count toward
// DeriveGlobalGreen, which reads only declared checks.
func isNamedGoTestSelectorID(id string) bool {
	rest, ok := strings.CutPrefix(id, "go-test:")
	if !ok {
		return false
	}
	parts := strings.SplitN(rest, ":", 3)
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
}

func migrateCheckWatermarks(ctx context.Context, root, dir string, activeChecks map[string]CheckDeclaration) CheckWatermarks {
	wm := CheckWatermarks{
		Version: CheckWatermarksVersion,
		Checks:  make(map[string]CheckWatermark),
	}

	// 1. Seed from green-<commit>.json or green.json.
	var greenProof GreenProof
	var greenCommit string
	if root != "" {
		greenCommit, _ = Green(ctx, root)
	}
	if greenCommit != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "green-"+greenCommit+".json")); err == nil {
			_ = json.Unmarshal(raw, &greenProof)
		}
	}
	if greenProof.Commit == "" {
		if raw, err := os.ReadFile(filepath.Join(dir, "green.json")); err == nil {
			_ = json.Unmarshal(raw, &greenProof)
		}
	}
	if greenProof.Commit != "" {
		for _, id := range greenProof.Passed {
			wm.Checks[id] = CheckWatermark{
				CheckID:          id,
				Status:           "green",
				GreenCommit:      greenProof.Commit,
				GreenTreeSHA:     greenProof.TreeSHA,
				ProvedAt:         greenProof.ProvedAt,
				CarriedFrom:      greenProof.CarriedFrom,
				LastJudgedCommit: greenProof.Commit,
			}
		}
	}

	// 2. Seed from heavy-progress.json.
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy-progress.json")); err == nil {
		var prog struct {
			TipSHA   string                `json:"tip_sha"`
			Checks   map[string]HeavyCheck `json:"checks"`
			PassedAt map[string]time.Time  `json:"passed_at"`
		}
		if json.Unmarshal(raw, &prog) == nil && prog.TipSHA != "" {
			for id, chk := range prog.Checks {
				if classifyCheck(checkresult.Observation{Check: chk.CheckID, Source: checkresult.CachedRecord, Word: chk.Result}).Outcome != checkresult.Pass {
					continue
				}
				c := wm.Checks[id]
				c.CheckID = id
				c.Status = "green"
				c.GreenCommit = prog.TipSHA
				c.LastJudgedCommit = prog.TipSHA
				c.CarriedFrom = ""
				if at, ok := prog.PassedAt[id]; ok {
					c.ProvedAt = at
				}
				if len(chk.Reads) > 0 {
					c.Reads = slices.Clone(chk.Reads)
				}
				if chk.Remember != nil {
					c.Remember = chk.Remember
				}
				c.EffectiveReads = EffectiveCheckReads("green", c.Reads, nil)
				wm.Checks[id] = c
			}
		}
	}

	// 3. Overlay from heavy.json (preserving green_commit on red/unknown).
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
		var run HeavyRun
		if json.Unmarshal(raw, &run) == nil {
			for _, chk := range run.Checks {
				if chk.CheckID == "" {
					continue
				}
				c := wm.Checks[chk.CheckID]
				c.CheckID = chk.CheckID
				if len(chk.Reads) > 0 {
					c.Reads = slices.Clone(chk.Reads)
				}
				if chk.Remember != nil {
					c.Remember = chk.Remember
				}
				judged := run.TipSHA
				if chk.CarriedRedFrom != "" {
					judged = chk.CarriedRedFrom
				}
				if judged != "" {
					c.LastJudgedCommit = judged
				}
				switch classifyCheck(checkresult.Observation{Check: chk.CheckID, Source: checkresult.HeavyCheckWord, Word: chk.Result}).Outcome {
				case checkresult.Pass:
					c.Status = "green"
					if run.TipSHA != "" {
						c.GreenCommit = run.TipSHA
					}
					c.RedSinceCommit = ""
					c.RedSinceAt = time.Time{}
					c.FailingUnits = nil
					c.ObservedReads = nil
				case checkresult.Fail:
					c.Status = "red"
					if chk.FirstRedLanding != "" {
						c.RedSinceCommit = chk.FirstRedLanding
					} else if c.RedSinceCommit == "" && judged != "" {
						c.RedSinceCommit = judged
					}
					c.ObservedReads = slices.Clone(chk.ObservedReads)
					c.FailingUnits = slices.Clone(chk.FailingUnits)
				default:
					c.Status = "unknown"
					c.ObservedReads = nil
				}
				c.EffectiveReads = EffectiveCheckReads(c.Status, c.Reads, c.ObservedReads)
				wm.Checks[chk.CheckID] = c
			}
		}
	}

	applyActiveDeclarations(&wm, activeChecks)
	return wm
}

func translateWatermarkSHAs(ctx context.Context, storePath string, wm *CheckWatermarks) error {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error {
		if wm.Trunk.TipSHA != "" {
			if wm.Trunk.TipSHA, err = RewriteResolve(r, wm.Trunk.TipSHA); err != nil {
				return err
			}
		}
		if wm.Trunk.GreenSHA != "" {
			if wm.Trunk.GreenSHA, err = RewriteResolve(r, wm.Trunk.GreenSHA); err != nil {
				return err
			}
		}
		for id, c := range wm.Checks {
			var err error
			if c.GreenCommit != "" {
				if c.GreenCommit, err = RewriteResolve(r, c.GreenCommit); err != nil {
					return err
				}
			}
			if c.LastJudgedCommit != "" {
				if c.LastJudgedCommit, err = RewriteResolve(r, c.LastJudgedCommit); err != nil {
					return err
				}
			}
			if c.RedSinceCommit != "" {
				if c.RedSinceCommit, err = RewriteResolve(r, c.RedSinceCommit); err != nil {
					return err
				}
			}
			if c.CarriedFrom != "" {
				if c.CarriedFrom, err = RewriteResolve(r, c.CarriedFrom); err != nil {
					return err
				}
			}
			wm.Checks[id] = c
		}
		return nil
	})
}
