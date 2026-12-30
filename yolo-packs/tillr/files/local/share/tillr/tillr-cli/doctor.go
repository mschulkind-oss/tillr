package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	// Match tillr-watch's producer registry so watch.LoadRules recognizes
	// shipped drain/item/run/land/gate event kinds.
	_ "github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-gate/checkdecl"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/reviewrules"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/siblings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
	"github.com/mschulkind-oss/tillr/workflow"
)

type doctorCheckResult struct {
	name   string
	ok     bool
	detail string
	fix    string
}

func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", ".", "repository root directory")
	storeFlag := fs.String("store", "", "path to the tillr state database (default <root>/.tillr/state.db)")
	policyFlag := fs.String("policy", "", "path to the seat policy JSON (default <root>/config/tillr/backend-policy.json)")
	profileFlag := fs.String("profile", "", "named seat profile, read from <config-dir>/backend-policy.<name>.json (mutually exclusive with --policy)")
	briefFlag := fs.String("brief-template", "", "path to the brief template (default resolved from installation)")
	rulesFlag := fs.String("rules", "", "path to the watch rules directory (default <root>/config/tillr/watch)")
	checksFlag := fs.String("checks", "", "path to the gate checks directory (default <root>/tools/gate/checks)")

	if parseErr := fs.Parse(args); parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr doctor [--root <dir>] [--store <path>] [--policy <path> | --profile <name>] [--brief-template <path>] [--rules <dir>] [--checks <dir>]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr doctor: %v\n", parseErr)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr doctor: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}

	root := strings.TrimSpace(*rootFlag)
	if root == "" {
		fmt.Fprintln(stderr, "tillr doctor: --root must not be empty")
		return record.ExitUsage
	}

	storePath := strings.TrimSpace(*storeFlag)
	if storePath == "" {
		storePath = filepath.Join(root, ".tillr", "state.db")
	}
	policyPath, err := resolveDoctorPolicyPath(root, strings.TrimSpace(*policyFlag), strings.TrimSpace(*profileFlag))
	if err != nil {
		fmt.Fprintf(stderr, "tillr doctor: %v\n", err)
		return record.ExitUsage
	}
	briefPath := strings.TrimSpace(*briefFlag)
	rulesDir := strings.TrimSpace(*rulesFlag)
	if rulesDir == "" {
		rulesDir = filepath.Join(root, "config", "tillr", "watch")
	}
	checksDir := strings.TrimSpace(*checksFlag)
	if checksDir == "" {
		checksDir = filepath.Join(root, "tools", "gate", "checks")
	}

	cfg, settingsRes := checkDoctorSettings(root)
	results := []doctorCheckResult{
		checkDoctorStore(storePath),
		settingsRes,
		checkDoctorPolicy(root, policyPath),
		checkDoctorBriefTemplate(root, briefPath, cfg, settingsRes.ok),
		checkDoctorCharter(root, cfg, settingsRes.ok),
		checkDoctorDefaultWorkflow(root, cfg, settingsRes.ok),
		checkDoctorReview(root, cfg, settingsRes.ok),
		checkDoctorWatchRules(rulesDir),
		checkDoctorGateChecks(checksDir),
	}
	if settingsRes.ok && cfg.Tickets.Enabled() {
		results = append(results, checkDoctorTicketBridges(root))
	}
	if settingsRes.ok && cfg.Push.What != "" && cfg.Push.What != settings.PushNone {
		results = append(results, checkDoctorPushTarget(root, cfg))
	}

	allOK := true
	for _, r := range results {
		detail := singleLine(r.detail)
		if r.ok {
			fmt.Fprintf(stdout, "ok   %s: %s\n", r.name, detail)
			continue
		}
		allOK = false
		fix := singleLine(r.fix)
		fmt.Fprintf(stdout, "FAIL %s: %s — fix: %s\n", r.name, detail, fix)
	}
	if warning := doctorGatePolicyWarning(root, storePath); warning != "" {
		fmt.Fprintf(stdout, "WARN gate-policy: %s\n", warning)
	}
	if warning := doctorCoarseHeavyReadsWarning(root); warning != "" {
		fmt.Fprintf(stdout, "WARN heavy-reads: %s\n", warning)
	}
	if warning := doctorCharterStoreWarning(root, storePath, cfg, settingsRes.ok); warning != "" {
		fmt.Fprintf(stdout, "WARN charter-store: %s\n", warning)
	}
	if warning := doctorCargoCacheWarning(root); warning != "" {
		fmt.Fprintf(stdout, "WARN cargo-cache: %s\n", warning)
	}
	if rolledCheck := doctorRolledBinaryCheck(root); rolledCheck != "" {
		fmt.Fprintln(stdout, rolledCheck)
	}
	if !allOK {
		return record.ExitNegative
	}
	return record.ExitOK
}

func checkDoctorPushTarget(root string, cfg settings.Settings) doctorCheckResult {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	remote, ref := cfg.Push.Remote, cfg.Push.Ref
	if remote == "" || ref == "" {
		cmd := exec.CommandContext(ctx, "git", "-C", root, "for-each-ref", "--format=%(upstream:remotename)%09%(upstream:remoteref)", "refs/heads/"+cfg.TrunkBranch())
		out, err := cmd.Output()
		if err != nil {
			return doctorCheckResult{
				name:   "push-target",
				detail: fmt.Sprintf("push.what=%s could not resolve trunk %q upstream: %v", cfg.Push.What, cfg.TrunkBranch(), err),
				fix:    fmt.Sprintf("set [push] remote/ref in .tillr.toml or configure upstream for branch %s", cfg.TrunkBranch()),
			}
		}
		pair := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 2)
		if len(pair) != 2 || pair[0] == "" || pair[1] == "" {
			return doctorCheckResult{
				name:   "push-target",
				detail: fmt.Sprintf("push.what=%s but trunk %q has no configured git upstream", cfg.Push.What, cfg.TrunkBranch()),
				fix:    fmt.Sprintf("set [push] remote/ref in .tillr.toml or run git branch --set-upstream-to=<remote>/<branch> %s", cfg.TrunkBranch()),
			}
		}
		if remote == "" {
			remote = pair[0]
		}
		if ref == "" {
			ref = pair[1]
		}
	}
	if err := exec.CommandContext(ctx, "git", "-C", root, "remote", "get-url", remote).Run(); err != nil {
		return doctorCheckResult{
			name:   "push-target",
			detail: fmt.Sprintf("push.what=%s remote %q does not exist in git remote", cfg.Push.What, remote),
			fix:    fmt.Sprintf("add git remote %q or update [push].remote in .tillr.toml", remote),
		}
	}
	return doctorCheckResult{
		name:   "push-target",
		ok:     true,
		detail: fmt.Sprintf("%s -> %s (%s)", cfg.Push.What, remote, ref),
	}
}

func checkDoctorTicketBridges(root string) doctorCheckResult {
	bridgeBin, err := siblings.Resolve("", os.Args[0], "tillr-bridge", exec.LookPath)
	if err != nil {
		return doctorCheckResult{name: "tickets-bridge", detail: err.Error(), fix: "install tillr-bridge on PATH or beside the tillr binary"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bridgeBin, "doctor", "--repo", root, "--json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, runErr := cmd.Output()
	var report struct {
		Bridges []struct {
			Name    string `json:"name"`
			Healthy bool   `json:"healthy"`
			Error   string `json:"error"`
		} `json:"bridges"`
		Healthy bool `json:"healthy"`
	}
	decodeErr := json.Unmarshal(stdout, &report)
	if ctx.Err() != nil {
		return doctorCheckResult{name: "tickets-bridge", detail: "tillr-bridge doctor timed out", fix: "run tillr-bridge doctor --json"}
	}
	if decodeErr != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = "invalid tillr-bridge doctor JSON"
		}
		return doctorCheckResult{name: "tickets-bridge", detail: detail, fix: "run tillr-bridge doctor --json"}
	}
	if runErr != nil || !report.Healthy {
		var failures []string
		for _, bridge := range report.Bridges {
			if bridge.Healthy {
				continue
			}
			if bridge.Error == "" {
				bridge.Error = "unhealthy"
			}
			failures = append(failures, bridge.Name+": "+bridge.Error)
		}
		if len(failures) == 0 {
			failures = append(failures, "unhealthy")
		}
		return doctorCheckResult{name: "tickets-bridge", detail: strings.Join(failures, "; "), fix: "run tillr-bridge doctor --json"}
	}
	return doctorCheckResult{name: "tickets-bridge", ok: true, detail: fmt.Sprintf("%d bridge(s) healthy", len(report.Bridges))}
}

func doctorRolledBinaryCheck(root string) string {
	if info, err := os.Stat(filepath.Join(root, "tools", "tillr-drain")); err != nil || !info.IsDir() {
		return ""
	}

	rolledDir := strings.TrimSpace(os.Getenv("TILLR_ROLLED_BIN_DIR"))
	if rolledDir == "" {
		rolledDir = filepath.Join(root, ".yolo", "durable", "bin")
	}
	if _, err := os.Stat(filepath.Join(rolledDir, "tillr-drain")); err != nil {
		return ""
	}

	headOut, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	head := strings.ToLower(strings.TrimSpace(string(headOut)))
	if !doctorCommitSHA(head) {
		return ""
	}

	rolled := doctorRolledBinaryRevision(rolledDir)
	if !doctorCommitSHA(rolled) {
		return ""
	}

	if head == rolled || strings.HasPrefix(head, rolled) || strings.HasPrefix(rolled, head) {
		return fmt.Sprintf("ok   rolled-binary: tillr-drain revision %s matches HEAD %s", rolled, head)
	}
	return fmt.Sprintf("WARN rolled-binary: rolled tillr-drain revision %s lags HEAD %s — fix: just tillr-roll --no-request && just tillr-restart", rolled, head)
}

func doctorRolledBinaryRevision(rolledDir string) string {
	out, err := exec.Command(filepath.Join(rolledDir, "tillr-drain"), "--version").Output()
	if err == nil {
		fields := strings.Fields(strings.TrimSpace(string(out)))
		if len(fields) > 0 {
			if revision := doctorRolledBinaryVersionField(fields[0]); revision != "" {
				return revision
			}
		}
	}

	for _, stamp := range []string{
		filepath.Join(filepath.Dir(rolledDir), "tillr-roll.commit"),
		filepath.Join(rolledDir, "tillr-roll.commit"),
		filepath.Join(rolledDir, ".rolled-rev"),
		filepath.Join(filepath.Dir(rolledDir), ".rolled-rev"),
	} {
		if b, err := os.ReadFile(stamp); err == nil {
			candidate := strings.ToLower(strings.TrimSpace(string(b)))
			if doctorCommitSHA(candidate) {
				return candidate
			}
		}
	}
	return ""
}

func doctorRolledBinaryVersionField(field string) string {
	field = strings.ToLower(strings.Trim(field, "(),"))
	if strings.HasSuffix(field, "+dirty") {
		prefix := strings.TrimSuffix(field, "+dirty")
		if doctorCommitSHA(prefix) {
			return prefix
		}
		return ""
	}
	if doctorCommitSHA(field) {
		return field
	}
	return ""
}

func doctorCommitSHA(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func doctorGatePolicyWarning(root, storePath string) string {
	gatePolicyPath := filepath.Join(root, "config", "tillr", "gate-policy.json")
	if _, err := os.Stat(gatePolicyPath); err == nil || !errors.Is(err, os.ErrNotExist) {
		return ""
	}

	// Avoid onboarding advice in an arbitrary directory; the store or settings
	// file is the marker that this root is an initialized tillr repository.
	settingsPath := filepath.Join(root, ".tillr.toml")
	_, storeErr := os.Stat(storePath)
	_, settingsErr := os.Stat(settingsPath)
	if storeErr != nil && settingsErr != nil {
		return ""
	}
	return `built-in gate defaults run before-merge against green; add config/tillr/gate-policy.json with landing_strategy: "after-merge", lane_base: "tip", and a heavy cadence (for example 120 minutes / 30 commits) for multi-lane throughput, e.g. {"landing_strategy":"after-merge","lane_base":"tip","heavy_cadence":{"interval_minutes":120,"commit_threshold":30},"decouple_trunk":true}`
}

func doctorCoarseHeavyReadsWarning(root string) string {
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		return ""
	}
	var flagged []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			continue
		}
		var decl struct {
			ID    string   `json:"id"`
			Tier  string   `json:"tier"`
			Reads []string `json:"reads"`
		}
		if json.Unmarshal(raw, &decl) != nil || decl.Tier != "heavy" || decl.ID == "" {
			continue
		}
		var coarse []string
		if len(decl.Reads) == 0 {
			coarse = append(coarse, "<whole-tree>")
		} else {
			for _, r := range decl.Reads {
				trimmed := strings.Trim(strings.TrimSpace(r), "/")
				if trimmed == "" || trimmed == "." || !strings.Contains(trimmed, "/") {
					coarse = append(coarse, r)
				}
			}
		}
		if len(coarse) > 0 {
			flagged = append(flagged, fmt.Sprintf("%s (%s)", decl.ID, strings.Join(coarse, ", ")))
		}
	}
	if len(flagged) == 0 {
		return ""
	}
	return fmt.Sprintf("heavy check(s) with coarse reads %s can stall unrelated lanes behind a red trunk; narrow reads to specific subtrees, split oversized suites, or enable decouple_trunk: true in config/tillr/gate-policy.json", strings.Join(flagged, "; "))
}

func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

func checkDoctorStore(storePath string) doctorCheckResult {
	info, err := os.Stat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doctorCheckResult{
				name:   "store",
				detail: fmt.Sprintf("%s does not exist", storePath),
				fix:    fmt.Sprintf("tillr store init --store %s", storePath),
			}
		}
		return doctorCheckResult{
			name:   "store",
			detail: err.Error(),
			fix:    storePath,
		}
	}
	if info.IsDir() {
		return doctorCheckResult{
			name:   "store",
			detail: fmt.Sprintf("%s is a directory, not a store file", storePath),
			fix:    fmt.Sprintf("tillr store init --store %s", storePath),
		}
	}

	var version int
	var integrity string
	err = store.ReadWithoutCreating(context.Background(), storePath, func(s *store.Store) error {
		var err error
		version, err = s.SchemaVersion()
		if err != nil {
			return err
		}
		if version <= 0 || version > store.SchemaVersion {
			return fmt.Errorf("schema version %d is outside supported range 1..%d", version, store.SchemaVersion)
		}
		integrity, err = s.Integrity()
		if err != nil {
			return err
		}
		if integrity != "ok" {
			return fmt.Errorf("integrity check returned %q", integrity)
		}
		return nil
	})
	if err != nil {
		fix := fmt.Sprintf("tillr store check --store %s", storePath)
		if store.NeedsRecovery(err) {
			fix = fmt.Sprintf("tillr store recover --store %s", storePath)
		}
		return doctorCheckResult{
			name:   "store",
			detail: fmt.Sprintf("%s: %v", storePath, err),
			fix:    fix,
		}
	}

	return doctorCheckResult{
		name:   "store",
		ok:     true,
		detail: fmt.Sprintf("%s (schema v%d, integrity %s)", storePath, version, integrity),
	}
}

func checkDoctorSettings(root string) (settings.Settings, doctorCheckResult) {
	settingsPath := filepath.Join(root, ".tillr.toml")
	cfg, err := settings.Read(root)
	if err != nil {
		return settings.Settings{}, doctorCheckResult{
			name:   "settings",
			detail: err.Error(),
			fix:    settingsPath,
		}
	}
	if _, statErr := os.Stat(settingsPath); errors.Is(statErr, os.ErrNotExist) {
		return cfg, doctorCheckResult{
			name:   "settings",
			ok:     true,
			detail: fmt.Sprintf("%s (not present; using defaults)", settingsPath),
		}
	}
	return cfg, doctorCheckResult{
		name:   "settings",
		ok:     true,
		detail: settingsPath,
	}
}

type doctorPolicyDoc struct {
	DefaultBackend string                     `json:"default_backend"`
	Seats          map[string]json.RawMessage `json:"seats"`
	Backends       map[string]struct {
		Adapter string   `json:"adapter"`
		Model   string   `json:"model"`
		Models  []string `json:"models"`
	} `json:"backends"`
}

func checkDoctorPolicy(root, policyPath string) doctorCheckResult {
	info, err := os.Stat(policyPath)
	if err != nil {
		fix := policyPath
		if errors.Is(err, os.ErrNotExist) {
			fix = fmt.Sprintf("--policy <path> or create %s", policyPath)
		}
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: %v", policyPath, err),
			fix:    fix,
		}
	}
	if info.IsDir() {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s is a directory, not a policy file", policyPath),
			fix:    fmt.Sprintf("--policy <path> or replace %s", policyPath),
		}
	}

	raw, err := os.ReadFile(policyPath)
	if err != nil {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("reading %s: %v", policyPath, err),
			fix:    policyPath,
		}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	var doc doctorPolicyDoc
	if err := dec.Decode(&doc); err != nil {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: invalid JSON: %v", policyPath, err),
			fix:    policyPath,
		}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: must be a single JSON object", policyPath),
			fix:    policyPath,
		}
	}

	if len(doc.Backends) == 0 {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: backends must not be empty", policyPath),
			fix:    policyPath,
		}
	}
	if strings.TrimSpace(doc.DefaultBackend) == "" {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: default_backend must not be empty", policyPath),
			fix:    policyPath,
		}
	}
	if _, ok := doc.Backends[doc.DefaultBackend]; !ok {
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: default_backend %q is not declared in backends", policyPath, doc.DefaultBackend),
			fix:    policyPath,
		}
	}

	if res, bad := checkDoctorSeatCatalog(root, policyPath, doc.Seats); bad {
		return res
	}

	seatNames := make([]string, 0, len(doc.Seats))
	for seat := range doc.Seats {
		seatNames = append(seatNames, seat)
	}
	sort.Strings(seatNames)
	for _, seat := range seatNames {
		if strings.TrimSpace(seat) == "" {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: seat name must not be empty", policyPath),
				fix:    policyPath,
			}
		}
		backends, err := parseDoctorSeatBackends(doc.Seats[seat])
		if err != nil {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: seat %q: %v", policyPath, seat, err),
				fix:    policyPath,
			}
		}
		if len(backends) == 0 {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: seat %q has no backends", policyPath, seat),
				fix:    policyPath,
			}
		}
		for _, bname := range backends {
			if _, ok := doc.Backends[bname]; !ok {
				return doctorCheckResult{
					name:   "policy",
					detail: fmt.Sprintf("%s: seat %q references unknown backend %q", policyPath, seat, bname),
					fix:    policyPath,
				}
			}
		}
	}

	backendNames := make([]string, 0, len(doc.Backends))
	for name := range doc.Backends {
		backendNames = append(backendNames, name)
	}
	sort.Strings(backendNames)
	for _, name := range backendNames {
		if strings.TrimSpace(name) == "" {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: backend name must not be empty", policyPath),
				fix:    policyPath,
			}
		}
		b := doc.Backends[name]
		if strings.TrimSpace(b.Adapter) == "" {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: backend %q names no adapter", policyPath, name),
				fix:    policyPath,
			}
		}
		hasModel := strings.TrimSpace(b.Model) != ""
		if !hasModel {
			for _, m := range b.Models {
				if strings.TrimSpace(m) != "" {
					hasModel = true
					break
				}
			}
		}
		if !hasModel {
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: backend %q must set model or models", policyPath, name),
				fix:    policyPath,
			}
		}
		if _, err := setupcheck.CheckAdapter(root, b.Adapter); err != nil {
			fix := b.Adapter
			if strings.Contains(err.Error(), "is not executable") {
				fix = fmt.Sprintf("chmod +x %s", b.Adapter)
			}
			return doctorCheckResult{
				name:   "policy",
				detail: fmt.Sprintf("%s: backend %q: %v", policyPath, name, err),
				fix:    fix,
			}
		}
	}

	return doctorCheckResult{
		name:   "policy",
		ok:     true,
		detail: fmt.Sprintf("%s (%d backend(s), all adapters executable)", policyPath, len(doc.Backends)),
	}
}

func parseDoctorSeatBackends(raw json.RawMessage) ([]string, error) {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		if strings.TrimSpace(single) == "" {
			return nil, fmt.Errorf("backend name must not be empty")
		}
		return []string{single}, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var cfg struct {
			Backends json.RawMessage `json:"backends"`
			Pick     string          `json:"pick"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
		if len(cfg.Backends) == 0 {
			return nil, fmt.Errorf("seat object requires backends")
		}
		return parseDoctorSeatBackends(cfg.Backends)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("expected backend string, list, or {backends, pick}")
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("backend list must not be empty")
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		var name string
		if json.Unmarshal(entry, &name) == nil {
			if strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("backend name must not be empty")
			}
			names = append(names, name)
			continue
		}
		var weighted struct {
			Backend string `json:"backend"`
		}
		if err := json.Unmarshal(entry, &weighted); err != nil || strings.TrimSpace(weighted.Backend) == "" {
			return nil, fmt.Errorf("expected backend string or {backend, share} object")
		}
		names = append(names, weighted.Backend)
	}
	return names, nil
}

func checkDoctorBriefTemplate(root, briefPath string, cfg settings.Settings, settingsOK bool) doctorCheckResult {
	if briefPath != "" {
		info, err := os.Stat(briefPath)
		if err != nil {
			return doctorCheckResult{
				name:   "brief-template",
				detail: fmt.Sprintf("%s: %v", briefPath, err),
				fix:    fmt.Sprintf("--brief-template <path> (checked %s)", briefPath),
			}
		}
		if !info.Mode().IsRegular() {
			return doctorCheckResult{
				name:   "brief-template",
				detail: fmt.Sprintf("%s is not a regular file", briefPath),
				fix:    fmt.Sprintf("--brief-template <path> (checked %s)", briefPath),
			}
		}
		return doctorCheckResult{
			name:   "brief-template",
			ok:     true,
			detail: briefPath,
		}
	}

	if settingsOK {
		if resolved, ok, err := setupcheck.ResolveCharterBriefTemplate(root, cfg); ok {
			if err != nil {
				return doctorCheckResult{
					name:   "brief-template",
					detail: err.Error(),
					fix:    "set TILLR_INSTALL_ROOT or pass --brief-template <path>",
				}
			}
			return doctorCheckResult{
				name:   "brief-template",
				ok:     true,
				detail: resolved,
			}
		}
	}

	resolved, err := setupcheck.ResolveBriefTemplate()
	if err != nil {
		return doctorCheckResult{
			name:   "brief-template",
			detail: err.Error(),
			fix:    "set TILLR_INSTALL_ROOT or pass --brief-template <path>",
		}
	}
	return doctorCheckResult{
		name:   "brief-template",
		ok:     true,
		detail: resolved,
	}
}

func doctorCharterStoreWarning(root, storePath string, cfg settings.Settings, settingsOK bool) string {
	if !settingsOK {
		return ""
	}
	resolved, err := setupcheck.ResolveCharter(root, cfg)
	if err != nil {
		return ""
	}
	cfgCharter := definition.GitLeanName
	if resolved.Configured {
		if resolved.Builtin {
			cfgDef, ok, readErr := definition.BuiltinDefinition(resolved.Name)
			if !ok || readErr != nil {
				return ""
			}
			cfgCharter = cfgDef.Name
		} else {
			definitionFile, err := os.Open(resolved.DefinitionPath)
			if err != nil {
				return ""
			}
			cfgDef, readErr := definition.Read(definitionFile)
			closeErr := definitionFile.Close()
			if readErr != nil || closeErr != nil {
				return ""
			}
			cfgCharter = cfgDef.Name
		}
	}
	info, err := os.Stat(storePath)
	if err != nil || info.IsDir() {
		return ""
	}

	var storeRec definition.Record
	err = store.ReadWithoutCreating(context.Background(), storePath, func(s *store.Store) error {
		var err error
		storeRec, err = definition.ForStore(context.Background(), s)
		return err
	})
	if err != nil || storeRec.Name == "" || cfgCharter == "" || storeRec.Name == cfgCharter {
		return ""
	}
	if !resolved.Configured {
		return fmt.Sprintf("store .tillr/state.db uses charter %s, but .tillr.toml uses the built-in %s charter — re-initialize or migrate the store", storeRec.Name, cfgCharter)
	}
	return fmt.Sprintf("store .tillr/state.db uses charter %s, but .tillr.toml configures %s — re-initialize or migrate the store", storeRec.Name, cfgCharter)
}

func checkDoctorCharter(root string, cfg settings.Settings, settingsOK bool) doctorCheckResult {
	if !settingsOK {
		return doctorCheckResult{
			name:   "charter",
			detail: "cannot inspect charter because .tillr.toml failed to parse",
			fix:    filepath.Join(root, ".tillr.toml"),
		}
	}

	name := strings.TrimSpace(cfg.CharterName)
	charterPath := strings.TrimSpace(cfg.CharterPath)
	workflowsDir := strings.TrimSpace(cfg.CharterWorkflowsDir)
	if workflowsDir != "" && name == "" && charterPath == "" {
		return doctorCheckResult{
			name:   "charter",
			detail: "[charter] workflows is configured without charter name or path; set [charter].name or [charter].path",
			fix:    filepath.Join(root, ".tillr.toml"),
		}
	}
	resolved, err := setupcheck.ResolveCharter(root, cfg)
	if err != nil {
		return doctorCheckResult{
			name:   "charter",
			detail: fmt.Sprintf("charter %q: %v", charterLabel(name, charterPath), err),
			fix:    filepath.Join(root, ".tillr.toml"),
		}
	}
	if !resolved.Configured {
		return doctorCheckResult{
			name:   "charter",
			ok:     true,
			detail: "no custom charter configured (using the built-in default charter)",
		}
	}

	if resolved.Builtin {
		if _, ok, readErr := definition.BuiltinDefinition(resolved.Name); !ok || readErr != nil {
			return doctorCheckResult{
				name:   "charter",
				detail: fmt.Sprintf("built-in charter %q: invalid definition: %v", resolved.Name, readErr),
				fix:    filepath.Join(root, ".tillr.toml"),
			}
		}
		if resolved.WorkflowsDir == "" {
			return doctorCheckResult{
				name:   "charter",
				ok:     true,
				detail: fmt.Sprintf("%s (built-in)", resolved.Name),
			}
		}
		jsonWorkflowCount, workflowCount, wfErr := validateDoctorCharterWorkflows(charterLabel(name, charterPath), resolved.WorkflowsDir)
		if wfErr != nil {
			return *wfErr
		}
		return doctorCheckResult{
			name:   "charter",
			ok:     true,
			detail: fmt.Sprintf("%s (built-in; %d JSON workflow(s) valid; %d total workflow definition(s))", resolved.Name, jsonWorkflowCount, workflowCount),
		}
	}

	charterDir := resolved.CharterDir
	definitionPath := resolved.DefinitionPath
	info, err := os.Stat(charterDir)
	if err != nil {
		return doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q directory %s: %v", charterLabel(name, charterPath), charterDir, err), fix: charterDir}
	}
	if !info.IsDir() {
		return doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q directory %s is not a directory", charterLabel(name, charterPath), charterDir), fix: charterDir}
	}

	definitionFile, err := os.Open(definitionPath)
	if err != nil {
		return doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q definition %s: %v", charterLabel(name, charterPath), definitionPath, err), fix: definitionPath}
	}
	_, readErr := definition.Read(definitionFile)
	closeErr := definitionFile.Close()
	if readErr != nil {
		return doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q definition %s: invalid definition: %v", charterLabel(name, charterPath), definitionPath, readErr), fix: definitionPath}
	}
	if closeErr != nil {
		return doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q definition %s: %v", charterLabel(name, charterPath), definitionPath, closeErr), fix: definitionPath}
	}

	jsonWorkflowCount, workflowCount, wfErr := validateDoctorCharterWorkflows(charterLabel(name, charterPath), resolved.WorkflowsDir)
	if wfErr != nil {
		return *wfErr
	}

	return doctorCheckResult{
		name:   "charter",
		ok:     true,
		detail: fmt.Sprintf("%s (%s; %d JSON workflow(s) valid; %d total workflow definition(s))", charterLabel(name, charterPath), definitionPath, jsonWorkflowCount, workflowCount),
	}
}

func validateDoctorCharterWorkflows(label, wfDir string) (int, int, *doctorCheckResult) {
	wfInfo, err := os.Stat(wfDir)
	if err != nil {
		return 0, 0, &doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q workflow directory %s: %v", label, wfDir, err), fix: wfDir}
	}
	if !wfInfo.IsDir() {
		return 0, 0, &doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q workflow directory %s is not a directory", label, wfDir), fix: wfDir}
	}
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		return 0, 0, &doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q workflow directory %s: %v", label, wfDir, err), fix: wfDir}
	}
	workflowCount := 0
	jsonWorkflowCount := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".json" && ext != ".toml" {
			continue
		}
		workflowCount++
		if ext == ".json" {
			jsonWorkflowCount++
		}
		wfPath := filepath.Join(wfDir, entry.Name())
		ref := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		if _, err := workflow.CompileFile(wfPath, workflow.CompileOptions{Ref: ref}); err != nil {
			return 0, 0, &doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q workflow %s: invalid %s: %v", label, wfPath, strings.TrimPrefix(ext, "."), err), fix: wfPath}
		}
	}
	if jsonWorkflowCount == 0 {
		return 0, 0, &doctorCheckResult{name: "charter", detail: fmt.Sprintf("charter %q workflow directory %s contains no JSON workflow definitions", label, wfDir), fix: wfDir}
	}
	return jsonWorkflowCount, workflowCount, nil
}

func charterLabel(name, charterPath string) string {
	if name != "" {
		return name
	}
	return charterPath
}

func checkDoctorDefaultWorkflow(root string, cfg settings.Settings, settingsOK bool) doctorCheckResult {
	if !settingsOK {
		return doctorCheckResult{
			name:   "default-workflow",
			detail: "cannot inspect [workflows.default] because .tillr.toml failed to parse",
			fix:    filepath.Join(root, ".tillr.toml"),
		}
	}

	if len(cfg.WorkflowDefaults) == 0 {
		ref := "planned-build@v1"
		wfPath, _, err := setupcheck.ResolveWorkflowFile(root, ref)
		if err != nil {
			return doctorCheckResult{
				name:   "default-workflow",
				detail: fmt.Sprintf("%s: %v", ref, err),
				fix:    fmt.Sprintf("config/tillr/workflows/%s.json or set TILLR_INSTALL_ROOT", ref),
			}
		}
		if err := validateJSONObjectFile(wfPath); err != nil {
			return doctorCheckResult{
				name:   "default-workflow",
				detail: fmt.Sprintf("%s (%s): %v", ref, wfPath, err),
				fix:    wfPath,
			}
		}
		return doctorCheckResult{
			name:   "default-workflow",
			ok:     true,
			detail: fmt.Sprintf("%s (%s)", ref, wfPath),
		}
	}

	seats := make([]string, 0, len(cfg.WorkflowDefaults))
	for seat := range cfg.WorkflowDefaults {
		seats = append(seats, seat)
	}
	sort.Strings(seats)

	for _, seat := range seats {
		ref := cfg.WorkflowDefaults[seat]
		if ref == "single-worker@v1" {
			continue
		}
		wfPath, _, err := setupcheck.ResolveWorkflowFile(root, ref)
		if err != nil {
			return doctorCheckResult{
				name:   "default-workflow",
				detail: fmt.Sprintf("seat %s workflow %q: %v", seat, ref, err),
				fix:    fmt.Sprintf("config/tillr/workflows/%s.json or %s ([workflows.default])", ref, filepath.Join(root, ".tillr.toml")),
			}
		}
		if err := validateJSONObjectFile(wfPath); err != nil {
			return doctorCheckResult{
				name:   "default-workflow",
				detail: fmt.Sprintf("seat %s workflow %q (%s): %v", seat, ref, wfPath, err),
				fix:    wfPath,
			}
		}
	}

	return doctorCheckResult{
		name:   "default-workflow",
		ok:     true,
		detail: fmt.Sprintf("%d configured seat default(s) valid", len(seats)),
	}
}

// checkDoctorReview validates the [review] table (already parsed by settings) and loads
// the built-in rulebooks layered with <root>/<compliance_dir>/*.toml.
func checkDoctorReview(root string, cfg settings.Settings, settingsOK bool) doctorCheckResult {
	if !settingsOK {
		return doctorCheckResult{
			name:   "review-rules",
			detail: "cannot inspect [review] because .tillr.toml failed to parse",
			fix:    filepath.Join(root, ".tillr.toml"),
		}
	}
	dir := cfg.ComplianceRulebookDir()
	books, err := reviewrules.LoadLayered(root, dir)
	if err != nil {
		return doctorCheckResult{
			name:   "review-rules",
			detail: err.Error(),
			fix:    filepath.Join(root, filepath.FromSlash(dir)),
		}
	}
	repo := 0
	for _, b := range books {
		if b.Origin == reviewrules.OriginRepository {
			repo++
		}
	}
	return doctorCheckResult{
		name:   "review-rules",
		ok:     true,
		detail: fmt.Sprintf("%d rulebook(s), %d from %s", len(books), repo, dir),
	}
}

func validateJSONObjectFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return err
	}
	if obj == nil {
		return fmt.Errorf("expected a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("must contain a single JSON object")
	}
	return nil
}

func checkDoctorWatchRules(rulesDir string) doctorCheckResult {
	info, err := os.Stat(rulesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return doctorCheckResult{
				name:   "watch-rules",
				ok:     true,
				detail: fmt.Sprintf("%s (not present; using shipped rules only)", rulesDir),
			}
		}
		return doctorCheckResult{
			name:   "watch-rules",
			detail: fmt.Sprintf("%s: %v", rulesDir, err),
			fix:    rulesDir,
		}
	}
	if !info.IsDir() {
		return doctorCheckResult{
			name:   "watch-rules",
			detail: fmt.Sprintf("%s is not a directory", rulesDir),
			fix:    rulesDir,
		}
	}
	rules, err := watch.LoadRules(rulesDir)
	if err != nil {
		return doctorCheckResult{
			name:   "watch-rules",
			detail: err.Error(),
			fix:    rulesDir,
		}
	}
	return doctorCheckResult{
		name:   "watch-rules",
		ok:     true,
		detail: fmt.Sprintf("%s (%d rule(s))", rulesDir, len(rules)),
	}
}

func checkDoctorGateChecks(checksDir string) doctorCheckResult {
	info, err := os.Stat(checksDir)
	if err != nil {
		fix := checksDir
		if errors.Is(err, os.ErrNotExist) {
			fix = fmt.Sprintf("create %s or configure a custom gate ([gate] checks_dir in .tillr.toml or --checks <dir>)", checksDir)
		}
		return doctorCheckResult{
			name:   "gate-checks",
			detail: fmt.Sprintf("%s: %v", checksDir, err),
			fix:    fix,
		}
	}
	if !info.IsDir() {
		return doctorCheckResult{
			name:   "gate-checks",
			detail: fmt.Sprintf("%s is not a directory", checksDir),
			fix:    checksDir,
		}
	}

	entries, err := os.ReadDir(checksDir)
	if err != nil {
		return doctorCheckResult{
			name:   "gate-checks",
			detail: fmt.Sprintf("reading %s: %v", checksDir, err),
			fix:    checksDir,
		}
	}

	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".json") {
			files = append(files, filepath.Join(checksDir, entry.Name()))
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return doctorCheckResult{
			name:   "gate-checks",
			detail: fmt.Sprintf("%s contains no *.json check declarations", checksDir),
			fix:    checksDir,
		}
	}

	seenIDs := make(map[string]string, len(files))
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return doctorCheckResult{
				name:   "gate-checks",
				detail: fmt.Sprintf("reading %s: %v", file, err),
				fix:    file,
			}
		}
		decl, err := checkdecl.Parse(raw)
		if err != nil {
			return doctorCheckResult{
				name:   "gate-checks",
				detail: fmt.Sprintf("%s: %v", file, err),
				fix:    file,
			}
		}
		for _, arg := range decl.Command {
			if strings.TrimSpace(arg) == "" {
				return doctorCheckResult{
					name:   "gate-checks",
					detail: fmt.Sprintf("%s: command entries must not be empty", file),
					fix:    file,
				}
			}
		}
		if prev, dup := seenIDs[decl.ID]; dup {
			return doctorCheckResult{
				name:   "gate-checks",
				detail: fmt.Sprintf("%s: duplicate check id %q (first in %s)", file, decl.ID, prev),
				fix:    file,
			}
		}
		seenIDs[decl.ID] = file
	}

	return doctorCheckResult{
		name:   "gate-checks",
		ok:     true,
		detail: fmt.Sprintf("%s (%d check(s))", checksDir, len(files)),
	}
}

// checkDoctorSeatCatalog requires the policy to map every seat in
// <root>/config/tillr/seats.json when that catalog exists. Without a catalog the policy's
// inline seat_purposes stand and doctor checks nothing here. The bool reports a refusal.
func checkDoctorSeatCatalog(root, policyPath string, seats map[string]json.RawMessage) (doctorCheckResult, bool) {
	catalogPath := filepath.Join(root, "config", "tillr", "seats.json")
	raw, err := os.ReadFile(catalogPath)
	if errors.Is(err, os.ErrNotExist) {
		return doctorCheckResult{}, false
	}
	refuse := func(detail string) (doctorCheckResult, bool) {
		return doctorCheckResult{name: "policy", detail: detail, fix: catalogPath}, true
	}
	if err != nil {
		return refuse(fmt.Sprintf("reading seat catalog %s: %v", catalogPath, err))
	}
	var catalog struct {
		SeatPurposes map[string]string `json:"seat_purposes"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return refuse(fmt.Sprintf("%s: invalid JSON: %v", catalogPath, err))
	}
	missing := make([]string, 0)
	for seat := range catalog.SeatPurposes {
		if _, ok := seats[seat]; !ok {
			missing = append(missing, seat)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return doctorCheckResult{
			name:   "policy",
			detail: fmt.Sprintf("%s: seats omits catalog seat(s) %s declared in %s", policyPath, strings.Join(missing, ", "), catalogPath),
			fix:    policyPath,
		}, true
	}
	return doctorCheckResult{}, false
}

func doctorCargoCacheWarning(root string) string {
	info, err := os.Stat(filepath.Join(root, "Cargo.toml"))
	if err != nil || info.IsDir() {
		return ""
	}
	if strings.TrimSpace(os.Getenv("RUSTC_WRAPPER")) != "" {
		return ""
	}
	if _, err := exec.LookPath("sccache"); err == nil {
		return ""
	}
	return "Cargo.toml present without RUSTC_WRAPPER or sccache on PATH; lane builds will compile cold target/ directories"
}
