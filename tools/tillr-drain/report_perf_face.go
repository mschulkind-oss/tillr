package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

type perfReport struct {
	Build           string                   `json:"build"`
	CaptureDir      string                   `json:"capture_dir,omitempty"`
	Metrics         *pprofsock.CaptureMeta   `json:"metrics,omitempty"`
	ActivePressure  *pprofsock.PressureBreach `json:"active_pressure,omitempty"`
	CPUTop          string                   `json:"cpu_top,omitempty"`
	AllocTop        string                   `json:"alloc_top,omitempty"`
	SlowPassSteps   []perfPassStepSummary    `json:"slow_pass_steps,omitempty"`
	TicketFiled     string                   `json:"ticket_filed,omitempty"`
	AlertSettled    string                   `json:"alert_settled,omitempty"`
}

type perfPassStepSummary struct {
	TS         int64  `json:"ts"`
	Kind       string `json:"kind"`
	Step       string `json:"step,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

func reportPerfFace(args []string) int {
	fs := newFlagSet("report-perf")
	root := fs.String("root", ".", "the repository whose loop is being reported")
	storePath := fs.String("store", "", "path to state.db (defaults to <root>/.tillr/state.db)")
	profilesDir := fs.String("profiles", "", "flight-recorder profiles directory (defaults to <root>/.tillr/loop/profiles)")
	asJSON := fs.Bool("json", false, "output JSON")
	fileFlapboard := fs.Bool("file-flapboard", false, "file a new Flapboard ticket with the report")
	ticket := fs.String("ticket", "", "append the report as a comment on an existing Flapboard ticket")
	project := fs.String("project", "tillr", "Flapboard project slug when filing a new ticket")
	settleAlert := fs.String("settle-alert", "", "watch alert ID to settle after reporting")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return fail(err)
	}
	profDir := *profilesDir
	if profDir == "" {
		profDir = filepath.Join(absRoot, ".tillr", "loop", "profiles")
	}
	stPath := *storePath
	if stPath == "" {
		stPath = filepath.Join(absRoot, ".tillr", "state.db")
	}

	rep, err := buildPerfReport(context.Background(), absRoot, stPath, profDir)
	if err != nil {
		return fail(err)
	}
	markdown := formatPerfReportMarkdown(rep)

	if *ticket != "" {
		if err := commentFlapboardPerf(*ticket, markdown); err != nil {
			return fail(err)
		}
		rep.TicketFiled = *ticket
	} else if *fileFlapboard {
		created, err := createFlapboardPerfTicket(*project, rep, markdown)
		if err != nil {
			return fail(err)
		}
		rep.TicketFiled = created
	}
	if *settleAlert != "" {
		note := "reported via tillr-drain report-perf"
		if rep.TicketFiled != "" {
			note += " (" + rep.TicketFiled + ")"
		}
		if err := settleWatchAlert(stPath, *settleAlert, note); err != nil {
			return fail(err)
		}
		rep.AlertSettled = *settleAlert
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return fail(err)
		}
		return 0
	}
	fmt.Print(markdown)
	return 0
}

func buildPerfReport(ctx context.Context, root, storePath, profilesDir string) (perfReport, error) {
	rep := perfReport{
		Build: drain.ReadBuildStamp().String(),
	}
	if captureDir, err := latestPerfCaptureDir(profilesDir); err == nil && captureDir != "" {
		rep.CaptureDir = captureDir
		if raw, err := os.ReadFile(filepath.Join(captureDir, "metrics.json")); err == nil {
			var meta pprofsock.CaptureMeta
			if json.Unmarshal(raw, &meta) == nil {
				rep.Metrics = &meta
			}
		}
		if cpuTop := runPprofTop(ctx, filepath.Join(captureDir, "cpu.pprof"), false); cpuTop != "" {
			rep.CPUTop = cpuTop
		}
		allocPath := filepath.Join(captureDir, "allocs.pprof")
		if _, err := os.Stat(allocPath); err != nil {
			allocPath = filepath.Join(captureDir, "heap.pprof")
		}
		if allocTop := runPprofTop(ctx, allocPath, true); allocTop != "" {
			rep.AllocTop = allocTop
		}
	}
	if raw, err := os.ReadFile(filepath.Join(profilesDir, "active-pressure.json")); err == nil {
		var breach pprofsock.PressureBreach
		if json.Unmarshal(raw, &breach) == nil {
			rep.ActivePressure = &breach
		}
	}
	if steps, err := readSlowPassStepsFromTelemetry(ctx, storePath, 10); err == nil {
		rep.SlowPassSteps = steps
	}
	return rep, nil
}

func latestPerfCaptureDir(profilesDir string) (string, error) {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return "", err
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || strings.HasPrefix(name, ".staging-") || strings.HasPrefix(name, ".") {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", nil
	}
	sort.Strings(names)
	return filepath.Join(profilesDir, names[len(names)-1]), nil
}

func runPprofTop(ctx context.Context, profilePath string, allocSpace bool) string {
	if _, err := os.Stat(profilePath); err != nil {
		return ""
	}
	args := []string{"tool", "pprof", "-top", "-nodecount=15"}
	if allocSpace {
		args = append(args, "-alloc_space")
	}
	args = append(args, profilePath)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(pctx, "go", args...).CombinedOutput()
	if err != nil {
		return fmt.Sprintf("pprof unavailable (%v): %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func readSlowPassStepsFromTelemetry(ctx context.Context, storePath string, limit int) ([]perfPassStepSummary, error) {
	if storePath == "" {
		return nil, nil
	}
	telPath := telemetrydb.SiblingPath(storePath)
	if telPath == "" {
		return nil, nil
	}
	if _, err := os.Stat(telPath); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", telPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT ts, kind, payload FROM telemetry_samples WHERE kind IN ('drain.pass-step-slow', 'drain.loop-pass') ORDER BY seq DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []perfPassStepSummary
	for rows.Next() {
		var ts int64
		var kind, payload string
		if err := rows.Scan(&ts, &kind, &payload); err != nil {
			return out, err
		}
		item := perfPassStepSummary{TS: ts, Kind: kind}
		var parsed struct {
			Step       string `json:"step"`
			DurationMS int64  `json:"duration_ms"`
			TotalMS    int64  `json:"total_ms"`
			Detail     string `json:"detail"`
		}
		if json.Unmarshal([]byte(payload), &parsed) == nil {
			item.Step = parsed.Step
			if parsed.DurationMS > 0 {
				item.DurationMS = parsed.DurationMS
			} else {
				item.DurationMS = parsed.TotalMS
			}
			item.Detail = parsed.Detail
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func formatPerfReportMarkdown(rep perfReport) string {
	var b strings.Builder
	b.WriteString("# tillr-drain Flight-Recorder Performance Report\n\n")
	fmt.Fprintf(&b, "- **Build:** `%s`\n", rep.Build)
	if rep.CaptureDir != "" {
		fmt.Fprintf(&b, "- **Capture:** `%s`\n", rep.CaptureDir)
	}
	if rep.Metrics != nil {
		fmt.Fprintf(&b, "- **Trigger:** `%s` at %s\n", rep.Metrics.Trigger, rep.Metrics.Timestamp)
		fmt.Fprintf(&b, "- **Metrics:** CPU %.1f%%, Alloc %.1f MB/s, Heap %.1f MiB, RSS %.1f MiB, Goroutines %d, WAL %.1f MiB\n",
			rep.Metrics.CPUPercent, rep.Metrics.AllocMBPerSec,
			float64(rep.Metrics.HeapBytes)/(1<<20), float64(rep.Metrics.RSSBytes)/(1<<20),
			rep.Metrics.Goroutines, float64(rep.Metrics.WALBytes)/(1<<20))
	} else if rep.ActivePressure != nil {
		fmt.Fprintf(&b, "- **Active Pressure:** %d consecutive captures at %s (CPU %.1f%%, Alloc %.1f MB/s, IO %.1f MB/s)\n",
			rep.ActivePressure.ConsecutiveCaptures, rep.ActivePressure.Timestamp,
			rep.ActivePressure.CPUPct, rep.ActivePressure.AllocMBPerSec, rep.ActivePressure.IORCharMBPerSec)
	} else {
		b.WriteString("- **Capture:** none found\n")
	}
	if rep.CPUTop != "" {
		b.WriteString("\n## Top 15 CPU\n\n```\n" + rep.CPUTop + "\n```\n")
	}
	if rep.AllocTop != "" {
		b.WriteString("\n## Top 15 Alloc Space\n\n```\n" + rep.AllocTop + "\n```\n")
	}
	if len(rep.SlowPassSteps) > 0 {
		b.WriteString("\n## Recent Pass Latency Samples (telemetry.db)\n\n")
		for _, s := range rep.SlowPassSteps {
			fmt.Fprintf(&b, "- `%s` step=%q duration_ms=%d ts=%d\n", s.Kind, s.Step, s.DurationMS, s.TS)
		}
	}
	return b.String()
}

func commentFlapboardPerf(ticket, body string) error {
	cmd := exec.Command("flapboard", "comment", ticket, "--as", "project:tillr/agent", "--body-file", "-")
	cmd.Stdin = strings.NewReader(body)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("flapboard comment %s: %w: %s", ticket, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func createFlapboardPerfTicket(project string, rep perfReport, body string) (string, error) {
	title := "tillr-drain flight-recorder performance pressure report"
	if rep.Metrics != nil {
		title = fmt.Sprintf("tillr-drain perf pressure (%s, cpu %.0f%%, alloc %.0f MB/s)", rep.Metrics.Trigger, rep.Metrics.CPUPercent, rep.Metrics.AllocMBPerSec)
	} else if rep.ActivePressure != nil {
		title = fmt.Sprintf("tillr-drain perf pressure (cpu %.0f%%, alloc %.0f MB/s)", rep.ActivePressure.CPUPct, rep.ActivePressure.AllocMBPerSec)
	}
	cmd := exec.Command("flapboard", "create", "--project", project, "--title", title, "--priority", "high", "--as", "project:tillr/agent", "--body-file", "-")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("flapboard create: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func settleWatchAlert(storePath, alertID, resolution string) error {
	cmd := exec.Command("tillr", "watch", "settle", "--store", storePath, "--alert", alertID, "--resolution", resolution)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("tillr watch settle %s: %w: %s", alertID, err, strings.TrimSpace(string(out)))
	}
	return nil
}
