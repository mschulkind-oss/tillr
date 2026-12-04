// Package benchfixture builds the synthetic repository, store and loop records the
// benchmark tests run against. It never reaches a live repository or a model.
package benchfixture

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	_ "modernc.org/sqlite"
)

// Repo is a Git repository with a recorded drain. Its history is
//
//	Base ── Concurrent ── Squash        (the trunk)
//	  └──── Head                        (the lane's own commit, pinned by a run ref)
//
// Squash applies Head's change onto Concurrent, so Squash's tree differs from Head's and
// Head's tree is the gated tree.
type Repo struct {
	Root       string
	DB         *sql.DB
	Base       string
	Concurrent string
	Squash     string
	Head       string
	GatedTree  string
	seq        int
}

// Run says how one recorded run looks. Zero values give a run the shortlist admits.
type Run struct {
	ID, Lane, Seat string
	Brief          string
	Fence          string
	ExitCode       int
	Finishes       int  // run.finish events written; 0 means 1
	NoUsage        bool // no usage on run.finish or run.record.json
	VerdictResult  string
	LandingResult  string
	HeadSHA        string // landings.head_sha; empty means the real Head
	SkipFile       string // a loop file left out
	SkipLanding    bool
	SkipReport     bool // no report file anywhere
	NoLog          bool
	NoRequest      bool
}

func run(t testing.TB, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cleanEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

func write(t testing.TB, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// template is the fixture built once per test process and copied for each New, because
// building it costs about fifteen git processes and every test wanted its own copy.
var template struct {
	once sync.Once
	dir  string
	repo Repo
	err  string
}

// New creates the repository and an empty store in t.TempDir().
func New(t testing.TB) *Repo {
	t.Helper()
	template.once.Do(buildTemplate)
	if template.err != "" {
		t.Fatal(template.err)
	}
	root := t.TempDir()
	if err := copyTree(template.dir, root); err != nil {
		t.Fatal(err)
	}
	r := template.repo
	r.Root = root
	db, err := sql.Open("sqlite", filepath.Join(root, ".tillr", "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.DB = db
	return &r
}

// buildTemplate builds the repository once. It records a failure rather than failing
// the first test alone, so every test sees the same refusal.
func buildTemplate() {
	root, err := os.MkdirTemp("", "benchfixture-template-")
	if err != nil {
		template.err = err.Error()
		return
	}
	template.dir = root
	rec := &recorder{}
	defer func() {
		if x := recover(); x != nil && x != errRecorded {
			panic(x)
		}
		template.err = rec.msg
	}()
	buildRepo(rec, root, &template.repo)
}

var errRecorded = &struct{ s string }{"recorded"}

// recorder is a testing.TB that records a fatal message instead of failing a test.
type recorder struct {
	testing.TB
	msg string
}

func (r *recorder) Helper() {}
func (r *recorder) Fatal(args ...any) {
	r.msg = fmt.Sprint(args...)
	panic(errRecorded)
}
func (r *recorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)
	panic(errRecorded)
}

func buildRepo(t testing.TB, root string, r *Repo) {
	run(t, root, nil, "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "a.txt"), "one\ntwo\nthree\n")
	write(t, filepath.Join(root, "d.txt"), "d\n")
	run(t, root, nil, "add", "-A")
	run(t, root, nil, "commit", "-q", "-m", "base")
	r.Base = run(t, root, nil, "rev-parse", "HEAD")

	run(t, root, nil, "checkout", "-q", "-b", "lane")
	write(t, filepath.Join(root, "a.txt"), "one\nTWO\nthree\n")
	write(t, filepath.Join(root, "b.txt"), "new\n")
	run(t, root, nil, "add", "-A")
	run(t, root, nil, "commit", "-q", "-m", "lane change")
	r.Head = run(t, root, nil, "rev-parse", "HEAD")
	r.GatedTree = run(t, root, nil, "rev-parse", "HEAD^{tree}")

	run(t, root, nil, "checkout", "-q", "main")
	write(t, filepath.Join(root, "d.txt"), "d\nconcurrent\n")
	run(t, root, nil, "commit", "-q", "-am", "concurrent landing")
	r.Concurrent = run(t, root, nil, "rev-parse", "HEAD")
	run(t, root, nil, "merge", "-q", "--squash", "lane")
	run(t, root, nil, "commit", "-q", "-m", "squash lane")
	r.Squash = run(t, root, nil, "rev-parse", "HEAD")
	run(t, root, nil, "branch", "-q", "-D", "lane")
	run(t, root, nil, "update-ref", "refs/tillr/green", r.Squash)

	if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".tillr", "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{event.EventsDDL, `CREATE TABLE landings (
	  landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, verdict_id TEXT NOT NULL,
	  result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', base_sha TEXT NOT NULL, head_sha TEXT NOT NULL,
	  trunk_before TEXT NOT NULL, trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '',
	  landed_tree TEXT NOT NULL DEFAULT '', conflict_paths TEXT NOT NULL DEFAULT '[]',
	  gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0)`} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}
}

// copyTree copies the regular files and directories under src into the existing dst.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, info.Mode().Perm())
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(to, body, info.Mode().Perm())
	})
}

// AddRun records one run: its events, landing and loop directory.
func (r *Repo) AddRun(t testing.TB, s Run) {
	t.Helper()
	if s.ID == "" {
		t.Fatal("benchfixture: a run needs an id")
	}
	if s.Lane == "" {
		s.Lane = "item-" + s.ID
	}
	if s.Seat == "" {
		s.Seat = "build"
	}
	if s.Brief == "" {
		s.Brief = "# " + s.ID + "\n\nChange a.txt as the item says.\n"
	}
	if s.Fence == "" {
		s.Fence = "a.txt\nb.txt\n"
	}
	if s.VerdictResult == "" {
		s.VerdictResult = "pass"
	}
	if s.LandingResult == "" {
		s.LandingResult = "landed"
	}
	if s.HeadSHA == "" {
		s.HeadSHA = r.Head
	}
	loop := filepath.Join(r.Root, ".tillr", "loop", s.ID)
	files := map[string]string{
		"brief.md": s.Brief, "fence.txt": s.Fence, "base_sha": r.Base + "\n",
		"gate.verdict.json": mustJSON(t, map[string]any{"record_version": 1, "kind": "gate.verdict", "payload": map[string]any{
			"verdict_id": "v-" + s.ID, "registry_digest": "digest-1", "base_sha": r.Base, "tree_sha": r.GatedTree, "result": s.VerdictResult}}),
	}
	usage := map[string]any{"tokens": 1200, "cost_usd": 0.42}
	record := map[string]any{"run_id": s.ID, "usage": usage, "spend_status": "ok"}
	if s.NoUsage {
		usage, record = nil, map[string]any{"run_id": s.ID}
	}
	files["run.record.json"] = mustJSON(t, map[string]any{"kind": "run.record", "payload": record})
	for name, body := range files {
		if name != s.SkipFile {
			write(t, filepath.Join(loop, name), body)
		}
	}
	if !s.NoRequest {
		write(t, filepath.Join(r.Root, ".tillr", "lanes", ".requests", s.ID+".request.json"), mustJSON(t, map[string]any{
			"run_id": s.ID, "seat": s.Seat, "backend": "claude-build",
			"command": []string{"/bin/run-pi", "--backend", "claude-build", "--model", "model-x", "--effort", "high"}}))
	}
	lane := filepath.Join(r.Root, ".tillr", "lanes", s.Lane)
	if !s.NoLog {
		write(t, filepath.Join(lane, s.ID+".log"), "{\"log\":\""+s.ID+"\"}\n")
	}
	if !s.SkipReport {
		write(t, filepath.Join(lane, "scratch", s.ID, "report.md"), "# report "+s.ID+"\n")
	}

	n := s.Finishes
	if n == 0 {
		n = 1
	}
	for i := 0; i < n; i++ {
		payload := map[string]any{"run_id": s.ID, "item_id": "item-" + s.ID, "lane_id": s.Lane, "backend": "claude-build",
			"route": "model-x", "harness": "pi 1.2", "seat": s.Seat, "extension_set": "ext-1", "exit_code": s.ExitCode, "spend_status": "ok"}
		if usage != nil {
			payload["usage"] = usage
		}
		r.event(t, "run.finish", "run", s.ID, payload)
	}
	if !s.SkipLanding {
		if _, err := r.DB.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, gated_tree, event_seq)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`, "land-"+s.ID, "item-"+s.ID, s.ID, "v-"+s.ID, s.LandingResult, r.Base, s.HeadSHA, r.Concurrent, r.Squash, r.GatedTree, r.seq); err != nil {
			t.Fatal(err)
		}
	}
	run(t, r.Root, nil, "update-ref", "refs/tillr/runs/"+s.ID, r.Head)
}

func (r *Repo) event(t testing.TB, kind, objType, objID string, payload any) {
	t.Helper()
	r.seq++
	if _, err := r.DB.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?,?,?,?,?)`,
		r.seq, kind, objType, objID, mustJSON(t, payload)); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Git runs a Git command in the repository and answers its trimmed output.
func (r *Repo) Git(t testing.TB, args ...string) string {
	t.Helper()
	return run(t, r.Root, nil, args...)
}

// Refs answers the repository's ref names, sorted.
func (r *Repo) Refs(t testing.TB) string {
	t.Helper()
	return r.Git(t, "for-each-ref", "--format=%(refname)")
}
