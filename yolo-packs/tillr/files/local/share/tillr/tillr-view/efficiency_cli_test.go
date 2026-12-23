package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// TestComputeEfficiencyBucketsAlignAndSum checks the 6h grid over the [10h, 20h) fixture window:
// three UTC-aligned slices clamped to the window, whose wall hours and landings sum to the whole.
func TestComputeEfficiencyBucketsAlignAndSum(t *testing.T) {
	path, _ := effMainFixture(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := resolveEfficiencyWindow(efficiencyWindowInput{
		Since: base.Add(10 * time.Hour).Format(time.RFC3339), Until: base.Add(20 * time.Hour).Format(time.RFC3339),
		Bucket: "6h", Top: 5,
	}, base.Add(20*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rep := effCompute(t, path, w, effAt(20))
	if len(rep.Buckets) != 3 {
		t.Fatalf("buckets = %d, want 3 (edges clamped to the window)", len(rep.Buckets))
	}
	var wall float64
	var landed int
	for _, b := range rep.Buckets {
		wall += b.WallHours
		landed += b.Landed
	}
	if !near(wall, 10) {
		t.Fatalf("bucket wall hours = %v, want 10", wall)
	}
	if landed != rep.Summary.Landing.DistinctLandedItems {
		t.Fatalf("bucket landed sum = %d, want the summary's %d", landed, rep.Summary.Landing.DistinctLandedItems)
	}
	if !rep.Buckets[0].PartialEdge || !rep.Buckets[2].PartialEdge || rep.Buckets[1].PartialEdge {
		t.Fatalf("edge flags = %v %v %v, want partial, full, partial", rep.Buckets[0].PartialEdge, rep.Buckets[1].PartialEdge, rep.Buckets[2].PartialEdge)
	}
	if rep.Buckets[1].From != "2026-01-01T12:00:00Z" {
		t.Fatalf("middle bucket starts %s, want the UTC-aligned 12:00Z", rep.Buckets[1].From)
	}
}

// TestComputeEfficiencyNoBucketsWithoutFlag keeps the report bucket-free unless asked.
func TestComputeEfficiencyNoBucketsWithoutFlag(t *testing.T) {
	path, _ := effMainFixture(t)
	if rep := effCompute(t, path, effWindow(t), effAt(20)); len(rep.Buckets) != 0 {
		t.Fatalf("buckets = %d without --bucket, want none", len(rep.Buckets))
	}
}

func TestEfficiencyFaceExitCodes(t *testing.T) {
	path, _ := effMainFixture(t)
	garbage := filepath.Join(t.TempDir(), "not-a-store")
	if err := os.WriteFile(garbage, []byte("this is not sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"--help"}, 0},
		{"missing store flag", []string{"--window", "1h"}, 2},
		{"bad bucket", []string{"--store", path, "--bucket", "2h"}, 2},
		{"bad window", []string{"--store", path, "--window", "-1h"}, 2},
		{"top out of range", []string{"--store", path, "--top", "0"}, 2},
		{"until without since", []string{"--store", path, "--until", "2026-01-01T00:00:00Z"}, 2},
		{"bucket cap exceeded", []string{"--store", path, "--window", "100d", "--bucket", "1h"}, 2},
		{"missing store path", []string{"--store", filepath.Join(t.TempDir(), "absent.db")}, 2},
		{"unreadable store", []string{"--store", garbage}, 3},
		{"invalid now", []string{"--store", path, "--now", "2026-13-01T00:00:00Z"}, 2},
		{"ok", []string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h"}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "missing store flag" {
				// Outside any repository, so the checkout's own store cannot answer the omitted flag.
				t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(t.TempDir()))
				t.Chdir(t.TempDir())
			}
			var out bytes.Buffer
			if got := efficiencyFace(c.args, &out); got != c.want {
				t.Fatalf("exit = %d, want %d (stdout %q)", got, c.want, out.String())
			}
		})
	}
}

func TestEfficiencyFaceJSONEnvelope(t *testing.T) {
	path, _ := effMainFixture(t)
	var out bytes.Buffer
	code := efficiencyFace([]string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h", "--json"}, &out)
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(out.String(), `"kind":"view.efficiency"`) || !strings.Contains(out.String(), `"buckets"`) {
		t.Fatalf("envelope missing kind or buckets: %s", out.String())
	}
}

func TestEfficiencyFaceTextReport(t *testing.T) {
	path, _ := effMainFixture(t)
	var out bytes.Buffer
	if code := efficiencyFace([]string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z", "--bucket", "6h"}, &out); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, want := range []string{"landing rate", "token goodput", "bucket ", "2026-01-01T12:00:00Z"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("text report missing %q:\n%s", want, out.String())
		}
	}
}

// effJSON runs the face with --json over args and returns the decoded payload.
func effJSON(t *testing.T, args ...string) map[string]any {
	t.Helper()
	var out bytes.Buffer
	if code := efficiencyFace(append(args, "--json"), &out); code != 0 {
		t.Fatalf("exit = %d: %s", code, out.String())
	}
	var env struct {
		Kind    string         `json:"kind"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v\n%s", err, out.String())
	}
	if env.Kind != "view.efficiency" {
		t.Fatalf("kind = %q, want view.efficiency", env.Kind)
	}
	return env.Payload
}

// effPath is the CLI's flags for the main fixture's [10h, 20h) window observed at 20h.
func effPath(path string) []string {
	return []string{"--store", path, "--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z"}
}

// TestEfficiencyBucketsExactSpendTokensAndHours checks the 6h buckets over the main fixture:
// each slice's spend, tokens, run-hours, landings and build view, and that they reconcile
// with the summary.
func TestEfficiencyBucketsExactSpendTokensAndHours(t *testing.T) {
	path, _ := effMainFixture(t)
	p := effJSON(t, append(effPath(path), "--bucket", "6h")...)
	buckets := p["buckets"].([]any)
	if len(buckets) != 3 {
		t.Fatalf("buckets = %d, want 3", len(buckets))
	}
	type want struct {
		from, to string
		hours    float64
		landed   float64
		tokens   float64
		spend    float64
		attempts float64
	}
	wants := []want{
		{"2026-01-01T10:00:00Z", "2026-01-01T12:00:00Z", 2.25, 0, 100, 1.0, 0},
		{"2026-01-01T12:00:00Z", "2026-01-01T18:00:00Z", 2.5, 3, 100, 1.0, 2},
		{"2026-01-01T18:00:00Z", "2026-01-01T20:00:00Z", 2, 0, 0, 0, 0},
	}
	get := func(m map[string]any, path ...string) any {
		var v any = m
		for _, k := range path {
			v = v.(map[string]any)[k]
		}
		return v
	}
	var hours float64
	for i, w := range wants {
		b := buckets[i].(map[string]any)
		if b["from"] != w.from || b["to"] != w.to {
			t.Fatalf("bucket %d spans %v..%v, want %s..%s", i, b["from"], b["to"], w.from, w.to)
		}
		if got := get(b, "utilization", "total_run_hours").(float64); !near(got, w.hours) {
			t.Fatalf("bucket %d run hours = %v, want %v", i, got, w.hours)
		}
		hours += get(b, "utilization", "total_run_hours").(float64)
		if got := b["distinct_landed_items"].(float64); got != w.landed {
			t.Fatalf("bucket %d landed = %v, want %v", i, got, w.landed)
		}
		if got := get(b, "tokens", "total"); w.tokens == 0 && got != nil {
			t.Fatalf("bucket %d tokens = %v, want null (no reported runs)", i, got)
		} else if w.tokens != 0 && got.(float64) != w.tokens {
			t.Fatalf("bucket %d tokens = %v, want %v", i, got, w.tokens)
		}
		if got := get(b, "spend", "total"); w.spend == 0 && got != nil {
			t.Fatalf("bucket %d spend = %v, want null", i, got)
		} else if w.spend != 0 && got.(float64) != w.spend {
			t.Fatalf("bucket %d spend = %v, want %v", i, got, w.spend)
		}
		if got := get(b, "build", "landed_build_attempts").(float64); got != w.attempts {
			t.Fatalf("bucket %d attempts = %v, want %v", i, got, w.attempts)
		}
	}
	sum := p["summary"].(map[string]any)
	if !near(hours, get(sum, "utilization", "total_run_hours").(float64)) {
		t.Fatalf("bucket run hours %v do not reconcile with the summary %v", hours, get(sum, "utilization", "total_run_hours"))
	}
	if got := get(sum, "tokens", "total").(float64); got != 200 {
		t.Fatalf("summary tokens = %v, want 200 (buckets 100 + 100)", got)
	}
}

// TestEfficiencyBucketRetryAndMedianAreBucketLocal checks the second bucket's retry and median
// come from its own landings, not the window's.
func TestEfficiencyBucketRetryAndMedianAreBucketLocal(t *testing.T) {
	path, _ := effMainFixture(t)
	p := effJSON(t, append(effPath(path), "--bucket", "6h")...)
	b := p["buckets"].([]any)[1].(map[string]any)["build"].(map[string]any)
	if got := b["retry_multiplier"].(float64); !near(got, 2.0/3.0) {
		t.Fatalf("bucket retry = %v, want 2/3", got)
	}
	if got := b["median_landed_build_duration_ms"].(float64); got != 2250000 {
		t.Fatalf("bucket median = %v, want 2250000 ms (mean of 3600000 and 900000)", got)
	}
	first := p["buckets"].([]any)[0].(map[string]any)["build"].(map[string]any)
	if first["retry_multiplier"] != nil {
		t.Fatalf("empty bucket retry = %v, want null", first["retry_multiplier"])
	}
}

// TestEfficiencyBucketsReconcileDeepStraddlers checks a >24h straddler is clamped into every
// bucket it crosses, and the buckets' hours still sum to the summary's.
func TestEfficiencyBucketsReconcileDeepStraddlers(t *testing.T) {
	path, db := effFixture(t)
	effCapacity(t, db, effAt(9), 2)
	effDeepStraddle(t, db)
	p := effJSON(t, append(effPath(path), "--bucket", "6h")...)
	var hours float64
	for _, raw := range p["buckets"].([]any) {
		hours += raw.(map[string]any)["utilization"].(map[string]any)["total_run_hours"].(float64)
	}
	// deep-in: 1h in [10h, 12h). span-out: 2h + 6h + 2h across the three slices.
	if !near(hours, 11) {
		t.Fatalf("bucket run hours = %v, want 11", hours)
	}
	sum := p["summary"].(map[string]any)["utilization"].(map[string]any)["total_run_hours"].(float64)
	if !near(hours, sum) {
		t.Fatalf("bucket hours %v != summary %v", hours, sum)
	}
}

// effBucketUtil returns each bucket's run hours and lane utilization, and the summary's run hours.
func effBucketUtil(t *testing.T, p map[string]any) (hours, util []float64, summary float64) {
	t.Helper()
	for _, raw := range p["buckets"].([]any) {
		u := raw.(map[string]any)["utilization"].(map[string]any)
		hours = append(hours, u["total_run_hours"].(float64))
		lu, ok := u["lane_utilization"].(float64)
		if !ok {
			t.Fatalf("bucket lane_utilization = %v, want a number", u["lane_utilization"])
		}
		util = append(util, lu)
	}
	summary = p["summary"].(map[string]any)["utilization"].(map[string]any)["total_run_hours"].(float64)
	return hours, util, summary
}

// TestEfficiencyBucketsLegacyDeepStraddlers checks the >24h straddlers in 6h buckets on an
// unmigrated store: without runs_finished_at, and without the optional legacy run columns
// either. Each clamped bucket keeps its hours and lane utilization, the hours sum to 11h,
// and the buckets reconcile with the summary and match the migrated store.
func TestEfficiencyBucketsLegacyDeepStraddlers(t *testing.T) {
	wantHours := []float64{3, 6, 2}
	wantUtil := []float64{0.75, 0.5, 0.5}
	migratedPath, migratedDB := effFixture(t)
	effCapacity(t, migratedDB, effAt(9), 2)
	effDeepStraddle(t, migratedDB)
	mHours, mUtil, mSum := effBucketUtil(t, effJSON(t, append(effPath(migratedPath), "--bucket", "6h")...))
	if len(mHours) != 3 || !near(mSum, 11) {
		t.Fatalf("migrated buckets = %v, summary = %v, want 3 buckets and 11h", mHours, mSum)
	}
	for i := range wantHours {
		if !near(mHours[i], wantHours[i]) || !near(mUtil[i], wantUtil[i]) {
			t.Fatalf("migrated bucket %d = %v h / %v, want %v h / %v", i, mHours[i], mUtil[i], wantHours[i], wantUtil[i])
		}
	}
	variants := []struct {
		name  string
		stmts []string
	}{
		{"no runs_finished_at", []string{`DROP INDEX IF EXISTS runs_finished_at`}},
		{"no runs_finished_at and legacy columns", effDropStmts},
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			path, db := effFixture(t)
			effCapacity(t, db, effAt(9), 2)
			effDeepStraddle(t, db)
			effExec(t, db, v.stmts...)
			hours, util, sum := effBucketUtil(t, effJSON(t, append(effPath(path), "--bucket", "6h")...))
			if len(hours) != 3 {
				t.Fatalf("buckets = %d, want 3", len(hours))
			}
			var total float64
			for i := range wantHours {
				if !near(hours[i], wantHours[i]) || !near(util[i], wantUtil[i]) {
					t.Fatalf("bucket %d = %v h / %v, want %v h / %v", i, hours[i], util[i], wantHours[i], wantUtil[i])
				}
				if !near(hours[i], mHours[i]) || !near(util[i], mUtil[i]) {
					t.Fatalf("bucket %d differs from the migrated store: %v h / %v", i, hours[i], util[i])
				}
				total += hours[i]
			}
			if !near(total, 11) || !near(total, sum) {
				t.Fatalf("bucket hours = %v, summary = %v, want both 11", total, sum)
			}
		})
	}
}

// TestEfficiencyNowOverrideAnchorsActiveRuns checks --now moves the end of the in-flight run.
func TestEfficiencyNowOverrideAnchorsActiveRuns(t *testing.T) {
	path, _ := effMainFixture(t)
	base := effPath(path)
	at20 := effJSON(t, base...)["summary"].(map[string]any)["utilization"].(map[string]any)["total_run_hours"].(float64)
	args19 := append([]string{}, base...)
	args19[len(args19)-1] = "2026-01-01T19:00:00Z"
	at19 := effJSON(t, args19...)["summary"].(map[string]any)["utilization"].(map[string]any)["total_run_hours"].(float64)
	if !near(at20, 6.75) || !near(at19, 5.75) {
		t.Fatalf("run hours at 20h = %v and at 19h = %v, want 6.75 and 5.75", at20, at19)
	}
}

// TestEfficiencyRunDispatchesToFace checks the top-level dispatcher routes the efficiency face.
func TestEfficiencyRunDispatchesToFace(t *testing.T) {
	path, _ := effMainFixture(t)
	if code := run(append([]string{"efficiency"}, effPath(path)...)); code != 0 {
		t.Fatalf("run(efficiency) exit = %d, want 0", code)
	}
}

// TestEfficiencyDiscoveryRegistersCommand checks the discovery schema lists the face.
func TestEfficiencyDiscoveryRegistersCommand(t *testing.T) {
	for _, c := range tillrViewSchema().Commands {
		if c.Name == "efficiency" {
			if c.Group != "History" || !strings.Contains(c.Usage, "--store PATH") {
				t.Fatalf("efficiency registered as %+v", c)
			}
			return
		}
	}
	t.Fatal("efficiency missing from the discovery schema")
}

// TestEfficiencyFaceIncompatibleSchemaExits3 checks a store whose schema this binary does not
// read is refused with exit 3, as the other read-only faces refuse it.
func TestEfficiencyFaceIncompatibleSchemaExits3(t *testing.T) {
	path, db := effMainFixture(t)
	if _, err := db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, store.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := efficiencyFace(effPath(path), &out); code != 3 {
		t.Fatalf("exit = %d, want 3 for an unsupported schema", code)
	}
	out.Reset()
	if code := efficiencyFace(append(effPath(path), "--json"), &out); code != 3 {
		t.Fatalf("json exit = %d, want 3", code)
	}
	if !strings.Contains(out.String(), `"kind":"view.efficiency"`) {
		t.Fatalf("json refusal missing the view.efficiency kind: %s", out.String())
	}
}

// effRepoStore makes a git repository under a temp dir with the main fixture's store moved to
// <repo>/.tillr/state.db, and answers the repository root.
func effRepoStore(t *testing.T) (root, store string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	root = filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	path, db := effMainFixture(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = filepath.Join(root, ".tillr", "state.db")
	if err := os.Rename(path, store); err != nil {
		t.Fatal(err)
	}
	return root, store
}

// effWindowArgs is the main fixture's [10h, 20h) window at 20h, without a --store.
func effWindowArgs() []string {
	return []string{"--since", "2026-01-01T10:00:00Z", "--until", "2026-01-01T20:00:00Z", "--now", "2026-01-01T20:00:00Z"}
}

// An explicit --store is authoritative: a missing explicit path refuses with exit 2 and does
// not fall back to the repository store that discovery would otherwise find.
func TestEfficiencyDefaultStoreExplicitIsAuthoritative(t *testing.T) {
	root, _ := effRepoStore(t)
	t.Chdir(root)
	absent := filepath.Join(t.TempDir(), "absent.db")
	var out bytes.Buffer
	if code := efficiencyFace(append([]string{"--store", absent}, effWindowArgs()...), &out); code != 2 {
		t.Fatalf("explicit missing --store exited %d, want usage 2", code)
	}
	p := effJSON(t, append(effPath(filepath.Join(root, ".tillr", "state.db")), "--bucket", "6h")...)
	if _, ok := p["buckets"]; !ok {
		t.Fatalf("explicit --store payload missing buckets")
	}
}

func TestEfficiencyDefaultStoreRepoRootDiscovery(t *testing.T) {
	root, _ := effRepoStore(t)
	t.Chdir(root)
	p := effJSON(t, effWindowArgs()...)
	if _, ok := p["summary"]; !ok {
		t.Fatalf("repo-root discovery payload missing summary")
	}
}

func TestEfficiencyDefaultStoreSubdirectoryDiscovery(t *testing.T) {
	root, _ := effRepoStore(t)
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	p := effJSON(t, effWindowArgs()...)
	if _, ok := p["summary"]; !ok {
		t.Fatalf("subdirectory discovery payload missing summary")
	}
}

func TestEfficiencyDefaultStoreMissingRepoStoreNamesExpectedPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(root)
	stderr := captureStderr(t, func() {
		var out bytes.Buffer
		if code := efficiencyFace(effWindowArgs(), &out); code != 2 {
			t.Fatalf("exit = %d, want usage 2", code)
		}
	})
	want := filepath.Join(root, ".tillr", "state.db")
	if !strings.Contains(stderr, want) {
		t.Fatalf("refusal does not name %q: %q", want, stderr)
	}
}

func TestEfficiencyDefaultStoreOutsideRepoRefuses(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	outside := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	t.Chdir(outside)
	stderr := captureStderr(t, func() {
		var out bytes.Buffer
		if code := efficiencyFace(effWindowArgs(), &out); code != 2 {
			t.Fatalf("exit = %d, want usage 2", code)
		}
	})
	if !strings.Contains(stderr, "not inside a git repository") {
		t.Fatalf("outside-repo refusal unclear: %q", stderr)
	}
}

// captureStderr runs fn and answers what it wrote to stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = saved }()
	fn()
	w.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}
