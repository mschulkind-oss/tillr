package main_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbin"
)

var (
	builtMu           sync.Mutex
	builtUtilities    = map[string]*testbin.Binary{}
	ownerFixtures     = map[bool]*ownerFixture{}
	ownerFixtureTemps []string
)

type ownerFixture struct {
	once sync.Once
	path string
	err  error
}

func utilityBinary(name string) *testbin.Binary {
	builtMu.Lock()
	defer builtMu.Unlock()
	u := builtUtilities[name]
	if u == nil {
		u = testbin.New("tillr-"+name, filepath.Join("..", "tillr-"+name), ".")
		builtUtilities[name] = u
	}
	return u
}

func buildUtility(t *testing.T, _ string, name string) string {
	t.Helper()
	return utilityBinary(name).Path(t)
}

func buildUtilities(t *testing.T, names ...string) map[string]string {
	t.Helper()
	bins := make([]*testbin.Binary, len(names))
	for i, name := range names {
		bins[i] = utilityBinary(name)
	}
	paths := make([]string, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, b := range bins {
		wg.Add(1)
		go func(idx int, b *testbin.Binary) {
			defer wg.Done()
			paths[idx], errs[idx] = b.Resolve()
		}(i, b)
	}
	wg.Wait()
	out := make(map[string]string, len(names))
	for i, name := range names {
		if errs[i] != nil {
			t.Fatalf("building tillr-%s: %v", name, errs[i])
		}
		out[name] = paths[i]
	}
	return out
}

func cleanupBuiltUtilities() {
	builtMu.Lock()
	defer builtMu.Unlock()
	for _, u := range builtUtilities {
		u.Cleanup()
	}
	for _, dir := range ownerFixtureTemps {
		_ = os.RemoveAll(dir)
	}
	ownerFixtureTemps = nil
}

func invokeUtility(t *testing.T, binary string, want int, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(binary, args...)
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "BOARD_DB=") ||
			strings.HasPrefix(kv, "XDG_STATE_HOME=") ||
			strings.HasPrefix(kv, "XDG_DATA_HOME=") ||
			strings.HasPrefix(kv, "TILLR_INSTALL_ROOT=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env,
		"BOARD_DB=",
		"XDG_STATE_HOME="+t.TempDir(),
		"XDG_DATA_HOME="+t.TempDir(),
		"TILLR_INSTALL_ROOT=",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	if code != want || strings.Contains(stderr.String(), "no such table") {
		t.Fatalf("%s %v: exit %d, want %d; stdout: %s; stderr: %s", binary, args, code, want, out, stderr.String())
	}
	return out
}

func assertEmptyArray(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var rows []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &rows) != nil || len(rows) != 0 {
		t.Fatalf("want an empty answer, got %s", raw)
	}
}

// Build and run the real read faces, not package calls whose imports might accidentally
// register the missing tables. Their logical fingerprints must not change either.
func TestInitAloneSupportsEveryReadFace(t *testing.T) {
	dir := t.TempDir()
	binaries := buildUtilities(t, "drain", "view", "run")
	path := filepath.Join(dir, "store.db")
	invokeUtility(t, storeBin.Path(t), 0, "init", "--store", path)
	before, err := store.Fingerprint(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, utility string
		args          []string
		code          int
	}{
		{"why", "drain", []string{"why", "--json"}, 0},
		{"waiting", "view", []string{"waiting", "--json", "--tillr-drain", binaries["drain"]}, 0},
		{"status", "view", []string{"status"}, 0},
		{"lanes", "run", []string{"lanes"}, 0},
		{"absent-run", "run", []string{"status", "--run", "absent"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(append([]string{}, tc.args...), "--store", path)
			out := invokeUtility(t, binaries[tc.utility], tc.code, args...)
			if tc.name == "waiting" {
				assertEmptyArray(t, out)
			} else {
				var answer map[string]json.RawMessage
				if err := json.Unmarshal(out, &answer); err != nil {
					t.Fatalf("decode answer: %v: %s", err, out)
				}
				if tc.name == "why" {
					assertEmptyArray(t, answer["rows"])
				} else {
					var payload map[string]json.RawMessage
					if err := json.Unmarshal(answer["payload"], &payload); err != nil {
						t.Fatal(err)
					}
					switch tc.name {
					case "status":
						if string(answer["kind"]) != `"view.status"` {
							t.Fatalf("wrong record: %s", out)
						}
						for _, key := range []string{"items", "candidates", "runs"} {
							assertEmptyArray(t, payload[key])
						}
					case "lanes":
						if string(answer["kind"]) != `"run.lanes"` {
							t.Fatalf("wrong record: %s", out)
						}
						assertEmptyArray(t, payload["lanes"])
					case "absent-run":
						if string(answer["kind"]) != `"run.status"` || string(payload["run_id"]) != `"absent"` || string(payload["found"]) != "false" || string(payload["run"]) != "null" {
							t.Fatalf("want absent-run record: %s", out)
						}
					}
				}
			}
			after, err := store.Fingerprint(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatal("read face changed the schema or stored rows")
			}
		})
	}
}

// schemaColumns includes every pragma field (name, type, default, nullability and key),
// not just a table count that could hide a missing registered column.
func schemaColumns(t *testing.T, path string) map[string][]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	result := map[string][]string{}
	for _, table := range tables {
		columns, err := db.Query(`SELECT cid, name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		for columns.Next() {
			var cid, notnull, pk int
			var name, kind string
			var def sql.NullString
			if err := columns.Scan(&cid, &name, &kind, &notnull, &def, &pk); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal([]any{cid, name, kind, notnull, def, pk})
			result[table] = append(result[table], string(raw))
		}
		if err := columns.Err(); err != nil {
			t.Fatal(err)
		}
		columns.Close()
	}
	return result
}

func ownerFixtureBinary(all bool) (string, error) {
	builtMu.Lock()
	f := ownerFixtures[all]
	if f == nil {
		f = &ownerFixture{}
		ownerFixtures[all] = f
	}
	builtMu.Unlock()

	f.once.Do(func() {
		imports := ""
		if all {
			for _, owner := range []string{"drain", "item", "land", "run"} {
				imports += `_ "github.com/mschulkind-oss/tillr-` + owner + `/` + owner + `"` + "\n"
			}
		}
		source := `package main
import (
 "context"
 "os"
 "github.com/mschulkind-oss/tillr/store"
` + imports + `)
func main() {
 s, err := store.Open(context.Background(), os.Args[1], true)
 if err != nil { panic(err) }
 if err := s.Close(); err != nil { panic(err) }
}
`
		buildInto := func(srcDir, outPath string) error {
			file := filepath.Join(srcDir, "create.go")
			if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
				return err
			}
			cmd := exec.Command("go", "build", "-o", outPath, file)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("build owner fixture: %v: %s", err, out)
			}
			return nil
		}

		if cacheDir := os.Getenv(testbin.CacheDirEnv); cacheDir != "" {
			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				f.err = err
				return
			}
			sum := sha256.Sum256([]byte(source + "\x00" + os.Getenv(testbin.EdgeInputsEnv)))
			cachedBin := filepath.Join(cacheDir, fmt.Sprintf("owner-fixture-%v-%s", all, hex.EncodeToString(sum[:8])))
			lockFile, err := os.OpenFile(cachedBin+".lock", os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				f.err = err
				return
			}
			defer lockFile.Close()
			if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
				f.err = err
				return
			}
			defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()
			if info, err := os.Stat(cachedBin); err == nil && !info.IsDir() {
				f.path = cachedBin
				return
			}
			srcDir, err := os.MkdirTemp("", "owner-fixture-src-")
			if err != nil {
				f.err = err
				return
			}
			defer os.RemoveAll(srcDir)
			tmpOut := cachedBin + fmt.Sprintf(".tmp.%d", os.Getpid())
			if err := buildInto(srcDir, tmpOut); err != nil {
				_ = os.Remove(tmpOut)
				f.err = err
				return
			}
			if err := os.Rename(tmpOut, cachedBin); err != nil {
				_ = os.Remove(tmpOut)
				f.err = err
				return
			}
			f.path = cachedBin
			return
		}

		tmpDir, err := os.MkdirTemp("", "owner-fixture-")
		if err != nil {
			f.err = err
			return
		}
		outPath := filepath.Join(tmpDir, "create")
		if err := buildInto(tmpDir, outPath); err != nil {
			_ = os.RemoveAll(tmpDir)
			f.err = err
			return
		}
		builtMu.Lock()
		ownerFixtureTemps = append(ownerFixtureTemps, tmpDir)
		builtMu.Unlock()
		f.path = outPath
	})
	return f.path, f.err
}

// Build a separate process with exactly the requested owners. The core-only form
// reproduces a store made by the old store binary; the all-owner form provides an
// independent schema reference without relying on the imports of the binary under test.
func createWithOwners(t *testing.T, _ string, path string, all bool) {
	t.Helper()
	binary, err := ownerFixtureBinary(all)
	if err != nil {
		t.Fatal(err)
	}
	invokeUtility(t, binary, 0, path)
}

func emptyStoreStepArgs(t *testing.T, dir string) []string {
	t.Helper()
	// The empty loop validates the adapter even though no item will run.
	noop := filepath.Join(dir, "noop")
	if err := os.WriteFile(noop, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter, err := json.Marshal(noop)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	data := fmt.Sprintf(`{"default_backend":"fixture","preference":["fixture"],"backends":{"fixture":{"adapter":%s,"model":"fixture"}}}`, adapter)
	if err := os.WriteFile(policy, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"--policy", policy, "--heavy-gate", noop, "--gate", noop, "--land", noop, "--verdict", noop}
}

func TestEmptyStoreStepsUseFixtureExecutable(t *testing.T) {
	dir := t.TempDir()
	args := emptyStoreStepArgs(t, dir)
	flags := map[string]string{}
	for i := 0; i < len(args); i += 2 {
		flags[args[i]] = args[i+1]
	}
	raw, err := os.ReadFile(flags["--policy"])
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Backends map[string]struct{ Adapter string }
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	noop := policy.Backends["fixture"].Adapter
	if filepath.Dir(noop) != dir {
		t.Fatalf("adapter %q must belong to fixture %q", noop, dir)
	}
	for _, flag := range []string{"--heavy-gate", "--gate", "--land", "--verdict"} {
		if flags[flag] != noop {
			t.Errorf("%s = %q, want fixture adapter %q", flag, flags[flag], noop)
		}
	}
	if out, err := exec.Command(noop, "--fixture").CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("fixture executable: %v, output %q", err, out)
	}
}

// The real empty loop opens and drains a fixture repository, using freshly built
// siblings. No installed tool or real board state participates in these tests.
func drainEmptyStore(t *testing.T, dir, path string) {
	t.Helper()
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", ".gitignore"}, {"commit", "-m", "fixture"}} {
		if args[0] == "add" {
			if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".tillr/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git %v: %v: %s", args, err, out)
		}
	}
	bins := buildUtilities(t, "drain", "item", "run")
	args := []string{"loop", "--root", root, "--store", path,
		"--lane-root", filepath.Join(dir, "lanes"), "--lanes", "1",
		"--item-bin", bins["item"], "--run-bin", bins["run"],
		"--rolling=", "--replay=", "--exit-when-drained"}
	args = append(args, emptyStoreStepArgs(t, dir)...)
	out := invokeUtility(t, bins["drain"], 0, args...)
	if !strings.Contains(string(out), "queue-drained") || !strings.Contains(string(out), "dispatched 0") {
		t.Fatalf("empty store did not drain: %s", out)
	}
}

func TestInitSchemaMatchesEveryOwnerAndTheLoop(t *testing.T) {
	dir := t.TempDir()
	fresh, reference := filepath.Join(dir, "init.db"), filepath.Join(dir, "loop.db")
	invokeUtility(t, storeBin.Path(t), 0, "init", "--store", fresh)
	createWithOwners(t, dir, reference, true)
	drainEmptyStore(t, dir, reference)
	assertSameSchema(t, fresh, reference)
}

func TestAnOldCoreOnlyStoreStillOpensAndDrains(t *testing.T) {
	dir := t.TempDir()
	legacy, fresh := filepath.Join(dir, "old.db"), filepath.Join(dir, "init.db")
	createWithOwners(t, dir, legacy, false)
	before := schemaColumns(t, legacy)
	if len(before) != 4 || before["meta"] == nil || before["schema_migrations"] == nil || before["events"] == nil || before["sqlite_sequence"] == nil {
		t.Fatalf("old fixture must hold only meta, schema_migrations, events and SQLite's sequence table: %v", before)
	}
	invokeUtility(t, storeBin.Path(t), 0, "check", "--store", legacy)
	drainEmptyStore(t, dir, legacy)
	invokeUtility(t, storeBin.Path(t), 0, "init", "--store", legacy)
	invokeUtility(t, storeBin.Path(t), 0, "init", "--store", fresh)
	assertSameSchema(t, legacy, fresh)
}

func assertSameSchema(t *testing.T, a, b string) {
	t.Helper()
	got, want := schemaColumns(t, a), schemaColumns(t, b)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("schema differs: init %v; owners/loop %v", got, want)
	}
	if gi, wi := schemaIndexes(t, a), schemaIndexes(t, b); !reflect.DeepEqual(gi, wi) {
		t.Fatalf("indexes differ: init %v; owners/loop %v", gi, wi)
	}
}

// schemaIndexes lists every named index with its table and SQL, so a registered index
// that one process links and another does not is caught.
func schemaIndexes(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name, tbl_name, sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, table, def string
		if err := rows.Scan(&name, &table, &def); err != nil {
			t.Fatal(err)
		}
		out = append(out, name+"|"+table+"|"+def)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestStoreProgramDoesNotLinkTheDrainLoopOrTheLander pins the reason the schema leaf
// packages exist: tillr-store needs the four utilities' tables, and linking their
// implementation packages would make every edit to the drain loop or the landing
// transaction select this module's tests.
func TestStoreProgramDoesNotLinkTheDrainLoopOrTheLander(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v: %s", err, out)
	}
	deps := map[string]bool{}
	for _, line := range strings.Fields(string(out)) {
		deps[line] = true
	}
	for _, banned := range []string{
		"github.com/mschulkind-oss/tillr-drain/drain",
		"github.com/mschulkind-oss/tillr-land/land",
	} {
		if deps[banned] {
			t.Errorf("tillr-store links %s; link its schema package instead", banned)
		}
	}
	for _, want := range []string{
		"github.com/mschulkind-oss/tillr-drain/schema",
		"github.com/mschulkind-oss/tillr-item/schema",
		"github.com/mschulkind-oss/tillr-land/schema",
		"github.com/mschulkind-oss/tillr-run/schema",
	} {
		if !deps[want] {
			t.Errorf("tillr-store does not link %s", want)
		}
	}
}
