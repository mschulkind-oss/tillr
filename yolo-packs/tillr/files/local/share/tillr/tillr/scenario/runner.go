package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/fakes"
)

// ScenarioProvider is the loopback HTTP server that serves both native
// LoopbackProvider / Bedrock ConverseStream requests (routing per run/seat)
// and claude-quota GET requests for a throwaway world.
type ScenarioProvider struct {
	world      *World
	ln         net.Listener
	srv        *http.Server
	url        string
	mu         sync.Mutex
	providers  map[string]*fakes.Provider
	anonScouts int
}

// StartScenarioProvider starts a loopback ScenarioProvider for w.
func StartScenarioProvider(w *World) (*ScenarioProvider, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	sp := &ScenarioProvider{
		world:     w,
		ln:        ln,
		url:       "http://" + ln.Addr().String(),
		providers: make(map[string]*fakes.Provider),
	}
	sp.srv = &http.Server{
		Handler:           http.HandlerFunc(sp.serve),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = sp.srv.Serve(ln) }()
	_ = os.WriteFile(filepath.Join(w.FakeStateDir, "provider.addr"), []byte(ln.Addr().String()+"\n"), 0o644)
	return sp, nil
}

// URL returns the base loopback URL (http://127.0.0.1:<port>).
func (sp *ScenarioProvider) URL() string { return sp.url }

// QuotaURL returns the loopback URL for TILLR_CLAUDE_QUOTA_URL.
func (sp *ScenarioProvider) QuotaURL() string { return sp.url + "/claude-quota" }

// Close stops the loopback HTTP server.
func (sp *ScenarioProvider) Close() {
	if sp != nil && sp.srv != nil {
		_ = sp.srv.Close()
	}
}

func (sp *ScenarioProvider) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		sp.serveQuota(w)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	meta := parseBriefMeta(extractFirstPromptText(body))
	if meta.seat == "" {
		meta.seat = "build"
	}
	if meta.node == "" {
		meta.node = "work"
	}
	key := meta.runID
	if key == "" {
		key = meta.itemID + "-" + meta.seat + "-" + meta.node
		if meta.seat == "scout" {
			// A scout brief with no run ID is an independent side run (a compaction digest). Key it by
			// its own session, so one scout's turns never advance another's scripted turn counter.
			var turn struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(body, &turn)
			sp.mu.Lock()
			if turn.SessionID != "" {
				key = key + "#session-" + turn.SessionID
			} else {
				sp.anonScouts++
				key = fmt.Sprintf("%s#%d", key, sp.anonScouts)
			}
			sp.mu.Unlock()
		}
	}
	p, err := sp.providerFor(key, meta)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	p.Handler().ServeHTTP(w, r2)
}

func (sp *ScenarioProvider) serveQuota(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	quotaPath := filepath.Join(sp.world.FakeStateDir, "quota.json")
	if raw, err := os.ReadFile(quotaPath); err == nil {
		_, _ = w.Write(raw)
		return
	}
	now := time.Now().UTC()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"five_hour": map[string]any{"utilization": 0.0, "resets_at": now.Add(5 * time.Hour).Format(time.RFC3339)},
		"seven_day": map[string]any{"utilization": 0.0, "resets_at": now.Add(7 * 24 * time.Hour).Format(time.RFC3339)},
	})
}

func (sp *ScenarioProvider) providerFor(key string, meta briefMeta) (*fakes.Provider, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if p, ok := sp.providers[key]; ok {
		return p, nil
	}
	scriptPath := filepath.Join(sp.world.FakeStateDir, "scripts", meta.seat+".json")
	if _, err := os.Stat(scriptPath); os.IsNotExist(err) && meta.isJudge {
		cand := filepath.Join(sp.world.FakeStateDir, "scripts", "verify.json")
		if _, err2 := os.Stat(cand); err2 == nil {
			scriptPath = cand
		}
	}
	if _, err := os.Stat(scriptPath); os.IsNotExist(err) {
		scriptPath = filepath.Join(sp.world.FakeStateDir, "scripts", "script.json")
	}
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		return nil, fmt.Errorf("loading script for seat %q: %w", meta.seat, err)
	}
	script, err := fakes.ParseScript(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing script %s: %w", scriptPath, err)
	}
	endCap := "call-suspends"
	if meta.access == "read_only" {
		endCap = "footer"
	}
	if meta.runID != "" && sp.world != nil && sp.world.RepoDir != "" {
		if capBytes, err := os.ReadFile(filepath.Join(sp.world.RepoDir, ".tillr", "loop", meta.runID, "ending-capability")); err == nil {
			if trimmed := strings.TrimSpace(string(capBytes)); trimmed != "" {
				endCap = trimmed
			}
		}
	}
	var pauseReqPath string
	if meta.workDir != "" && meta.runID != "" {
		pauseReqPath = filepath.Join(filepath.Dir(meta.workDir), "scratch", meta.runID, "pause-request")
	}
	p, err := fakes.NewProvider(fakes.ProviderOptions{
		Script:           script,
		StateDir:         sp.world.FakeStateDir,
		Key:              "provider-" + sanitizeKey(key),
		Seat:             meta.seat,
		Node:             meta.node,
		ItemID:           meta.itemID,
		RunID:            meta.runID,
		EndingCapability: endCap,
		OutputsDir:       meta.outputsDir,
		WorkDir:          meta.workDir,
		PauseRequestPath: pauseReqPath,
	})
	if err != nil {
		return nil, err
	}
	sp.providers[key] = p
	return p, nil
}

type briefMeta struct {
	itemID     string
	runID      string
	workDir    string
	seat       string
	node       string
	access     string
	outputsDir string
	isJudge    bool
}

// topicOverviewBriefPrefix opens every bespoke topic-overview compaction brief
// (contextdag.renderTopicOverviewBrief); it carries no "Run only node" line.
const topicOverviewBriefPrefix = "Generate a concise topic-overview digest."

var (
	reItem       = regexp.MustCompile(`(?m)^- \*\*Item:\*\*\s*(\S+)`)
	reRun        = regexp.MustCompile(`(?m)^- \*\*Run:\*\*\s*(\S+)`)
	reTarget     = regexp.MustCompile(`(?m)^- \*\*Target:\*\*\s*(\S+)`)
	reJudgeHdr   = regexp.MustCompile(`(?m)^Item:\s*([^;]+);\s*run:\s*([^;]+);\s*seat:\s*([^;]+);(?:\s*node:\s*([^;]+);)?\s*target:\s*(\S+)`)
	reNodeSeat   = regexp.MustCompile(`Run only node (\S+) on the (\S+) seat;\s*access:\s*(\S+?)\.`)
	reOutputsDir = regexp.MustCompile(`Write declared outputs only in your output directory:\s*(\S+)\.\s`)
)

func parseBriefMeta(text string) briefMeta {
	var m briefMeta
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, topicOverviewBriefPrefix) {
		// A bespoke topic-overview compaction brief names no workflow node; it is a read-only scout.
		m.seat = "scout"
		m.access = "read_only"
	}
	if strings.HasPrefix(trimmed, "# Judge candidate") || strings.HasPrefix(trimmed, "# Split Closing Check") {
		m.isJudge = true
		m.access = "read_only"
	}
	if g := reJudgeHdr.FindStringSubmatch(text); len(g) == 6 {
		m.itemID = strings.TrimSpace(g[1])
		m.runID = strings.TrimSpace(g[2])
		m.seat = strings.TrimSpace(g[3])
		if n := strings.TrimSpace(g[4]); n != "" {
			m.node = n
		}
		m.workDir = strings.TrimSpace(g[5])
	}
	if strings.Contains(text, "split-statement.json") {
		m.seat = "design"
		m.node = "split-call"
		m.access = "read_only"
	}
	if g := reItem.FindStringSubmatch(text); len(g) == 2 {
		m.itemID = g[1]
	}
	if g := reRun.FindStringSubmatch(text); len(g) == 2 {
		m.runID = g[1]
	}
	if g := reTarget.FindStringSubmatch(text); len(g) == 2 {
		m.workDir = g[1]
	}
	if g := reNodeSeat.FindStringSubmatch(text); len(g) == 4 {
		m.node = g[1]
		m.seat = g[2]
		m.access = g[3]
	}
	if g := reOutputsDir.FindStringSubmatch(text); len(g) == 2 {
		m.outputsDir = g[1]
	}
	return m
}

func extractFirstPromptText(body []byte) string {
	var doc struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return ""
	}
	var out strings.Builder
	for _, msg := range doc.Messages {
		if msg.Role != "user" {
			continue
		}
		for _, b := range msg.Content {
			if b.Text != "" {
				out.WriteString(b.Text)
				out.WriteByte('\n')
			}
		}
		break
	}
	return out.String()
}

func sanitizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

// RunOptions configures RunScenario.
type RunOptions struct {
	BundlePath    string
	TargetBackend string
	Dir           string
	Keep          bool
	SourceRoot    string
	BinDir        string
	Lanes         int
}

// RunResult summarizes a completed RunScenario execution.
type RunResult struct {
	WorldDir      string
	TargetBackend string
	Keep          bool
	DrainOutput   string
	Check         *CheckResult
}

// RunScenario creates a throwaway world, starts the loopback fake provider,
// runs tillr drain loop --exit-when-drained, and validates CheckWorld.
func RunScenario(ctx context.Context, opts RunOptions) (*RunResult, error) {
	w, err := CreateWorld(ctx, WorldOptions{
		Dir:           opts.Dir,
		BundlePath:    opts.BundlePath,
		TargetBackend: opts.TargetBackend,
		SourceRoot:    opts.SourceRoot,
		BinDir:        opts.BinDir,
	})
	if err != nil {
		return nil, err
	}
	sp, err := StartScenarioProvider(w)
	if err != nil {
		if !opts.Keep && opts.Dir == "" {
			_ = w.Cleanup()
		}
		return nil, err
	}
	defer sp.Close()

	if err := w.WriteEnvFile(sp.URL(), sp.QuotaURL()); err != nil {
		return nil, err
	}
	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		return nil, err
	}

	lanes := opts.Lanes
	if lanes <= 0 {
		lanes = 1
	}
	args := []string{
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", fmt.Sprintf("%d", lanes),
		"--exit-when-drained",
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"), args...)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, runErr := cmd.CombinedOutput()

	checkRes, checkErr := CheckWorld(ctx, w.Dir)
	res := &RunResult{
		WorldDir:      w.Dir,
		TargetBackend: opts.TargetBackend,
		Keep:          opts.Keep || opts.Dir != "" || runErr != nil || checkErr != nil,
		DrainOutput:   string(out),
		Check:         checkRes,
	}
	if !res.Keep {
		_ = w.Cleanup()
	}
	if runErr != nil {
		return res, fmt.Errorf("tillr drain loop failed (world kept at %s): %w\n%s", w.Dir, runErr, out)
	}
	if checkErr != nil {
		return res, fmt.Errorf("scenario check failed (world kept at %s): %w\ndrain output:\n%s", w.Dir, checkErr, out)
	}
	return res, nil
}

// StageOptions configures StageScenario.
type StageOptions struct {
	BundlePath    string
	TargetBackend string
	Dir           string
	SourceRoot    string
	BinDir        string
}

// StageResult summarizes a staged throwaway world ready for manual inspection.
type StageResult struct {
	WorldDir      string
	EnvPath       string
	ProviderURL   string
	QuotaURL      string
	ProviderPID   int
	TargetBackend string
}

// StageScenario creates the throwaway world and intakes items, stopping before
// starting tillr drain loop.
func StageScenario(ctx context.Context, opts StageOptions) (*StageResult, *ScenarioProvider, error) {
	w, err := CreateWorld(ctx, WorldOptions{
		Dir:           opts.Dir,
		BundlePath:    opts.BundlePath,
		TargetBackend: opts.TargetBackend,
		SourceRoot:    opts.SourceRoot,
		BinDir:        opts.BinDir,
	})
	if err != nil {
		return nil, nil, err
	}
	sp, err := StartScenarioProvider(w)
	if err != nil {
		return nil, nil, err
	}
	if err := w.WriteEnvFile(sp.URL(), sp.QuotaURL()); err != nil {
		sp.Close()
		return nil, nil, err
	}
	_ = os.WriteFile(filepath.Join(w.FakeStateDir, "provider.pid"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)
	return &StageResult{
		WorldDir:      w.Dir,
		EnvPath:       w.EnvPath,
		ProviderURL:   sp.URL(),
		QuotaURL:      sp.QuotaURL(),
		ProviderPID:   os.Getpid(),
		TargetBackend: opts.TargetBackend,
	}, sp, nil
}

// ScenarioSummary describes one built-in scenario bundle discovered by ListScenarios.
type ScenarioSummary struct {
	Name        string
	Path        string
	Description string
}

// ListScenarios discovers scenario.json bundles under testdataDir.
func ListScenarios(testdataDir string) ([]ScenarioSummary, error) {
	entries, err := os.ReadDir(testdataDir)
	if err != nil {
		return nil, err
	}
	var out []ScenarioSummary
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(testdataDir, e.Name())
		b, _, err := LoadScenarioBundle(p)
		if err != nil {
			continue
		}
		out = append(out, ScenarioSummary{
			Name:        b.Name,
			Path:        p,
			Description: b.Description,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
