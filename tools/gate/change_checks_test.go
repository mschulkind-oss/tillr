package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

func TestMain(m *testing.M) {
	if os.Getenv("REPO_GATE_TEST_AS_MAIN") == "1" {
		main()
		return
	}
	// Fixtures allocate from the capacity-checked storage root; publish it as TMPDIR and
	// GOTMPDIR (read by t.TempDir) so t.TempDir and every test process use the same root the
	// fixtures check.
	if root := changeFixtureTempTarget(); root != "" {
		_ = os.Setenv("TMPDIR", root)
		_ = os.Setenv("GOTMPDIR", root)
	}
	code := m.Run()
	cleanupTestBinaries()
	cleanupTillrGateTestBin()
	cleanupWorkflowToolTestBins()
	os.Exit(code)
}

var (
	repoRootOnce sync.Once
	repoRootPath string
	identities   [2][2]string
)

func loadTestContext(t *testing.T) (string, [2][2]string) {
	t.Helper()
	repoRootOnce.Do(func() {
		wd, err := os.Getwd()
		if err != nil {
			panic(err)
		}
		repoRootPath = filepath.Clean(filepath.Join(wd, "..", ".."))
		raw, err := os.ReadFile(filepath.Join(repoRootPath, "tools", "gate", "allowed-commit-identities.json"))
		if err != nil {
			panic(err)
		}
		var pairs [][]string
		if err := json.Unmarshal(raw, &pairs); err != nil {
			panic(err)
		}
		identities[0] = [2]string{pairs[0][0], pairs[0][1]}
		identities[1] = [2]string{pairs[1][0], pairs[1][1]}
	})
	return repoRootPath, identities
}

type changeFixture struct {
	t         *testing.T
	repo      string
	base      string
	bin       string
	env       []string
	envMap    map[string]string
	gateBin   string
	renderLog string
}

var (
	vantageCheckOnce sync.Once
	vantageCheckBin  string
	uvxBinPath       string
)

func resolveVantageCheck() (string, string) {
	vantageCheckOnce.Do(func() {
		if p, err := exec.LookPath("vantage-check"); err == nil {
			vantageCheckBin = p
		}
		if p, err := exec.LookPath("uvx"); err == nil {
			uvxBinPath = p
			if vantageCheckBin == "" {
				out, err := exec.Command(p, "--offline", "--from", "vantage-check", "sh", "-c", "command -v vantage-check").Output()
				if err != nil {
					out, err = exec.Command(p, "--from", "vantage-check", "sh", "-c", "command -v vantage-check").Output()
				}
				if err == nil {
					cand := strings.TrimSpace(string(out))
					if cand != "" {
						if _, statErr := os.Stat(cand); statErr == nil {
							vantageCheckBin = cand
						}
					}
				}
			}
		}
	})
	return vantageCheckBin, uvxBinPath
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

var (
	changeFixtureTmplOnce sync.Once
	changeFixtureTmplDir  string
	changeFixtureTmplBase string
	changeFixtureTmplErr  error
)

func getChangeFixtureTemplate(root string, personal [2]string) (string, string, error) {
	changeFixtureTmplOnce.Do(func() {
		var dir string
		dir, changeFixtureTmplErr = os.MkdirTemp("", "change-fixture-tmpl-*")
		if changeFixtureTmplErr != nil {
			return
		}
		registerTestBinDir(dir)
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Fixture\n"), 0o644); err != nil {
			changeFixtureTmplErr = err
			return
		}
		allowedDst := filepath.Join(dir, "tools", "gate", "allowed-commit-identities.json")
		if err := os.MkdirAll(filepath.Dir(allowedDst), 0o755); err != nil {
			changeFixtureTmplErr = err
			return
		}
		allowedSrc, err := os.ReadFile(filepath.Join(root, "tools", "gate", "allowed-commit-identities.json"))
		if err != nil {
			changeFixtureTmplErr = err
			return
		}
		if err := os.WriteFile(allowedDst, allowedSrc, 0o644); err != nil {
			changeFixtureTmplErr = err
			return
		}
		gitEnv := append(os.Environ(),
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=user.name",
			"GIT_CONFIG_VALUE_0="+personal[0],
			"GIT_CONFIG_KEY_1=user.email",
			"GIT_CONFIG_VALUE_1="+personal[1],
		)
		runGit := func(args ...string) (string, error) {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = gitEnv
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("git %v: %w: %s", args, err, out)
			}
			return strings.TrimSpace(string(out)), nil
		}
		if _, err := runGit("init", "-q"); err != nil {
			changeFixtureTmplErr = err
			return
		}
		for _, kv := range [][2]string{
			{"maintenance.auto", "false"},
			{"maintenance.autoDetach", "false"},
			{"gc.auto", "0"},
			{"gc.autoDetach", "false"},
		} {
			if _, err := runGit("config", kv[0], kv[1]); err != nil {
				changeFixtureTmplErr = err
				return
			}
		}
		if _, err := runGit("add", "-A"); err != nil {
			changeFixtureTmplErr = err
			return
		}
		if _, err := runGit("commit", "-qm", "chore: fixture"); err != nil {
			changeFixtureTmplErr = err
			return
		}
		base, err := runGit("rev-parse", "HEAD")
		if err != nil {
			changeFixtureTmplErr = err
			return
		}
		changeFixtureTmplDir = dir
		changeFixtureTmplBase = base
	})
	return changeFixtureTmplDir, changeFixtureTmplBase, changeFixtureTmplErr
}

func newChangeFixture(t *testing.T, withStubUVX bool) *changeFixture {
	t.Helper()
	var directVantageCheck, realUVX string
	if !withStubUVX {
		directVantageCheck, realUVX = resolveVantageCheck()
		if directVantageCheck == "" && realUVX == "" {
			t.Skip("uvx not installed on PATH; skipping real vantage-check renderer test")
		}
	}
	root, id := loadTestContext(t)
	personal := id[0]

	repo := t.TempDir()
	bin := filepath.Join(repo, "stubs")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}

	gateBin := buildRepoGateForTest(t)

	envMap := make(map[string]string)
	for _, e := range os.Environ() {
		k, v, ok := strings.Cut(e, "=")
		if ok {
			envMap[k] = v
		}
	}
	delete(envMap, "TILLR_RUN_ID")
	// Landlock's shards runner may inject a GOCACHEPROG overlay scoped to the
	// outer test binary. A fixture gate starts a separate sandboxed command tree;
	// carrying that helper across the boundary makes Go fail before the adapter runs.
	envMap["GOCACHEPROG"] = ""
	envMap["GIT_CONFIG_COUNT"] = "2"
	envMap["GIT_CONFIG_KEY_0"] = "user.name"
	envMap["GIT_CONFIG_VALUE_0"] = personal[0]
	envMap["GIT_CONFIG_KEY_1"] = "user.email"
	envMap["GIT_CONFIG_VALUE_1"] = personal[1]
	renderLog := filepath.Join(t.TempDir(), "render.log")
	envMap["RENDER_LOG"] = renderLog
	// Subprocesses (gate checks, go test) take their temporary files from the same
	// capacity-checked root that t.TempDir uses.
	for _, k := range changeFixtureTempEnv {
		envMap[k] = changeFixtureTempRoot()
	}

	if withStubUVX {
		uvx := filepath.Join(bin, "uvx")
		uvxScript := `#!/bin/sh
set -eu
shift 1 2>/dev/null || true
if [ "$#" -eq 1 ] && [ "$1" = "version" ]; then
    printf 'vantage-check %s\n' "${RENDER_VERSION-0.0.0}"
    exit "${RENDER_VERSION_RC:-0}"
fi
files=""
for arg in "$@"; do
    case "$arg" in
        check|--format|json) continue ;;
    esac
    printf 'vantage-check %s\n' "$arg" >> "$RENDER_LOG"
    if [ -z "$files" ]; then
        files="$arg"
    else
        files="$files,$arg"
    fi
done
rc="${RENDER_RC:-0}"
if [ -n "${RENDER_ERR:-}" ]; then
    printf '%s' "$RENDER_ERR" >&2
fi
if [ "$rc" -eq 127 ]; then
    exit "$rc"
fi
failing="${RENDER_FAIL:-$files}"
spell="${RENDER_FINDING_FILE:-{}}"
findings=""
if [ -n "${RENDER_FINDING:-}" ] && [ -n "$failing" ]; then
    old_ifs="$IFS"
    IFS=","
    for name in $failing; do
        [ -z "$name" ] && continue
        case "$spell" in
            *"{}"*) file="${spell%%\{\}*}${name}${spell#*\{\}}" ;;
            *) file="$spell" ;;
        esac
        item=$(printf '{"rule":"stub/finding","severity":"error","message":"%s","file":"%s","line":1,"column":1}' "$RENDER_FINDING" "$file")
        if [ -z "$findings" ]; then
            findings="$item"
        else
            findings="$findings,$item"
        fi
    done
    IFS="$old_ifs"
fi
failures=""
if [ -n "${RENDER_UNCHECKED:-}" ]; then
    old_ifs="$IFS"
    IFS=","
    for name in $RENDER_UNCHECKED; do
        [ -z "$name" ] && continue
        item=$(printf '{"file":"%s","message":"stub"}' "$name")
        if [ -z "$failures" ]; then
            failures="$item"
        else
            failures="$failures,$item"
        fi
    done
    IFS="$old_ifs"
fi
printf '{"tool":"vantage-check","version":"%s","findings":[%s],"failures":[%s]}\n' "${RENDER_VERSION-0.0.0}" "$findings" "$failures"
exit "$rc"
`
		if err := os.WriteFile(uvx, []byte(uvxScript), 0o755); err != nil {
			t.Fatal(err)
		}
		envMap["PATH"] = bin + string(os.PathListSeparator) + envMap["PATH"]
	} else if directVantageCheck != "" {
		uvx := filepath.Join(bin, "uvx")
		fallback := "exit 127\n"
		if realUVX != "" {
			fallback = "exec " + shellSingleQuote(realUVX) + " \"$@\"\n"
		}
		uvxScript := "#!/bin/sh\nif [ \"${1:-}\" = \"vantage-check\" ]; then\n    shift\n    exec " + shellSingleQuote(directVantageCheck) + " \"$@\"\nfi\n" + fallback
		if err := os.WriteFile(uvx, []byte(uvxScript), 0o755); err != nil {
			t.Fatal(err)
		}
		envMap["PATH"] = bin + string(os.PathListSeparator) + envMap["PATH"]
	}

	f := &changeFixture{
		t:         t,
		repo:      repo,
		bin:       bin,
		envMap:    envMap,
		gateBin:   gateBin,
		renderLog: renderLog,
	}
	f.rebuildEnv()

	tmplDir, tmplBase, err := getChangeFixtureTemplate(root, personal)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyDirRecursive(tmplDir, repo); err != nil {
		t.Fatal(err)
	}
	f.base = tmplBase
	return f
}

func (f *changeFixture) rebuildEnv() {
	f.env = make([]string, 0, len(f.envMap))
	for k, v := range f.envMap {
		f.env = append(f.env, k+"="+v)
	}
}

func (f *changeFixture) setEnv(k, v string) {
	f.envMap[k] = v
	f.rebuildEnv()
}

func (f *changeFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *changeFixture) readHeadSHA() string {
	f.t.Helper()
	headBytes, err := os.ReadFile(filepath.Join(f.repo, ".git", "HEAD"))
	if err == nil {
		headStr := strings.TrimSpace(string(headBytes))
		if strings.HasPrefix(headStr, "ref: ") {
			ref := strings.TrimPrefix(headStr, "ref: ")
			if shaBytes, err := os.ReadFile(filepath.Join(f.repo, ".git", filepath.FromSlash(ref))); err == nil {
				if sha := strings.TrimSpace(string(shaBytes)); len(sha) == 40 {
					return sha
				}
			}
		} else if len(headStr) == 40 {
			return headStr
		}
	}
	return f.git("rev-parse", "HEAD")
}

func (f *changeFixture) commit() string {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-qm", "chore: fixture")
	return f.readHeadSHA()
}

func (f *changeFixture) check(kind, base, head string) (int, string, string) {
	f.t.Helper()
	if base == "" {
		base = f.base
	}
	if head == "" {
		head = "HEAD"
	}
	cmd := exec.Command(f.gateBin, kind, base, head)
	cmd.Dir = f.repo
	cmd.Env = f.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			f.t.Fatalf("run %s: %v", kind, err)
		}
	}
	return code, stdout.String(), stderr.String()
}

func (f *changeFixture) roadmap(text string) string {
	f.t.Helper()
	p := filepath.Join(f.repo, "docs", "roadmap.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return f.commit()
}

func (f *changeFixture) renders() []string {
	data, err := os.ReadFile(f.renderLog)
	if err != nil {
		return nil
	}
	return splitLines(string(data))
}

func TestDocumentsRoadmapRemembersUnchangedSectionsButNotChangedHeadings(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	text := "# Roadmap\n\n## First\n\nOne.\n\n## Second\n\nTwo.\n"
	f.roadmap(text)
	if code, out, errOut := f.check("documents", "", ""); code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	if got := len(f.renders()); got != 3 {
		t.Fatalf("expected 3 renders, got %d", got)
	}
	f.roadmap(strings.ReplaceAll(text, "Two.", "Changed."))
	if code, out, errOut := f.check("documents", "", ""); code != 0 {
		t.Fatalf("second: code=%d out=%s err=%s", code, out, errOut)
	}
	if got := len(f.renders()); got != 4 {
		t.Fatalf("expected 4 renders, got %d", got)
	}
	f.roadmap(strings.ReplaceAll(text, "## Second", "## Renamed"))
	if code, out, errOut := f.check("documents", "", ""); code != 0 {
		t.Fatalf("third: code=%d out=%s err=%s", code, out, errOut)
	}
	if got := len(f.renders()); got != 5 {
		t.Fatalf("expected 5 renders, got %d", got)
	}
	matches, _ := filepath.Glob(filepath.Join(f.repo, "docs", ".gate-roadmap-*"))
	if len(matches) != 0 {
		t.Fatalf("leftover temp files: %v", matches)
	}
}

func TestDocumentsRoadmapCrossSectionMarkupGetsFullRenderer(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	f.roadmap("# Roadmap\n\n## First\n\n[shared][ref]\n\n## Second\n\n[ref]: target.md\n")
	code, _, errOut := f.check("documents", "", "")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut)
	}
	if !strings.Contains(errOut, "checking the full file") {
		t.Fatalf("expected 'checking the full file', got %q", errOut)
	}
	renders := f.renders()
	if len(renders) != 1 || renders[0] != "vantage-check docs/roadmap.md" {
		t.Fatalf("renders = %v", renders)
	}
}

func TestDocumentsRealRendererCatchesBrokenRoadmapLinkAndChangedTarget(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	target := filepath.Join(f.repo, "docs", "target.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("# Target\n\n## Live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text := "# Roadmap\n\n## First\n\n[Target](target.md#live).\n\n## Second\n\nTwo.\n"
	f.roadmap(text)
	if code, out, errOut := f.check("documents", "", ""); code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	f.roadmap(strings.ReplaceAll(text, "Two.", "[Broken](missing-roadmap-target.md)."))
	code, out, errOut := f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "link/missing-target") || !strings.Contains(out, "docs/roadmap.md:9:") {
		t.Fatalf("broken: code=%d out=%s err=%s", code, out, errOut)
	}
	f.roadmap(text)
	if err := os.WriteFile(target, []byte("# Target\n\n## Renamed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.roadmap(text)
	code, out, errOut = f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "link/dead-section-anchor") {
		t.Fatalf("renamed: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRoadmapDoesNotRememberMutableSymlinkTarget(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	target := filepath.Join(t.TempDir(), "target.md")
	if err := os.WriteFile(target, []byte("# Target\n\n## Live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(f.repo, "docs", "linked.md")
	if err := os.MkdirAll(filepath.Dir(linked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	base := f.commit()
	text := "# Roadmap\n\n## First\n\n[Target](linked.md#live).\n\n## Second\n\nTwo.\n"
	f.roadmap(text)
	if code, out, errOut := f.check("documents", base, ""); code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := os.WriteFile(target, []byte("# Target\n\n## Removed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.roadmap(strings.ReplaceAll(text, "Two.", "Changed."))
	code, out, errOut := f.check("documents", base, "")
	if code != 1 || !strings.Contains(out, "link/dead-section-anchor") {
		t.Fatalf("symlink changed: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRealRendererCatchesHeaderOnlyInvalidFrontmatter(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	f.roadmap("---\ntitle: [\n---\n")
	code, out, errOut := f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "frontmatter/parse") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRealRendererInvalidatesIndentedAndTabbedHeadingLinks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		prefix string
	}{
		{name: "indented", prefix: "  ### "},
		{name: "tabbed", prefix: "###\t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newChangeFixture(t, false)
			text := "# Roadmap\n\n## First\n\n[Hidden](#hidden).\n\n## Second\n\n" + tc.prefix + "Hidden\n"
			f.roadmap(text)
			if code, out, errOut := f.check("documents", "", ""); code != 0 {
				t.Fatalf("prefix %q first: code=%d out=%s err=%s", tc.prefix, code, out, errOut)
			}
			f.roadmap(strings.ReplaceAll(text, tc.prefix+"Hidden", tc.prefix+"Renamed"))
			code, out, errOut := f.check("documents", "", "")
			if code != 1 || !strings.Contains(out, "link/dead-section-anchor") {
				t.Fatalf("prefix %q renamed: code=%d out=%s err=%s", tc.prefix, code, out, errOut)
			}
		})
	}
}

func TestDocumentsRealRendererDoesNotSplitCrossSectionMath(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	f.roadmap("# Roadmap\n\n## First\n\n$$\nx\n## Second\ny\n$$\n")
	code, out, errOut := f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "katex/parse") || !strings.Contains(errOut, "checking the full file") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRealRendererInvalidatesSelfLineLinksWhenPageLengthChanges(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	text := "# Roadmap\n\n## First\n\n[Tail](#L25).\n\n## Second\n\n" + strings.Repeat("Padding.\n\n", 15)
	f.roadmap(text)
	if code, out, errOut := f.check("documents", "", ""); code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	f.roadmap(strings.ReplaceAll(text, strings.Repeat("Padding.\n\n", 15), "Short.\n"))
	code, out, errOut := f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "link/line-anchor-range") {
		t.Fatalf("short: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRealRendererInvalidatesHeaderOnlyDependencyTargets(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, false)
	target := filepath.Join(f.repo, "docs", "design", "target.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("# Target\n\n<!-- vantage: question id=OQ-X1 -->\n\n## Choice\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := f.commit()
	text := "---\nstatus: draft\nstage: DESIGN\ndepends-on: [design/target.md#OQ-X1]\n---\n\n# Roadmap\n\n## First\n\nOne.\n"
	f.roadmap(text)
	if code, out, errOut := f.check("documents", base, ""); code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	if err := os.WriteFile(target, []byte("# Target\n\n## Removed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.roadmap(text)
	code, out, errOut := f.check("documents", base, "")
	if code != 1 || !strings.Contains(out, "planning/depends-on-missing") {
		t.Fatalf("removed: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestChangeRequiresBaseAndAncestor(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Future\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := f.commit()
	for _, kind := range []string{"commit-identity", "citations", "documents", "file-size"} {
		code, out, errOut := f.check(kind, future, f.base)
		if code != 4 || !strings.Contains(errOut, "ancestor") {
			t.Fatalf("%s future->base: code=%d out=%s err=%s", kind, code, out, errOut)
		}
		cmd := exec.Command(f.gateBin, kind)
		cmd.Dir = f.repo
		cmd.Env = f.env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 4 || !strings.Contains(stderr.String(), "base") {
			t.Fatalf("%s missing args: err=%v stderr=%s", kind, err, stderr.String())
		}
	}
}

func TestFileSizeAddedRefusalAndTreeDebt(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	giant := filepath.Join(f.repo, "tools", "giant.ts")
	if err := os.WriteFile(giant, []byte(strings.Repeat("line\n", 3001)), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()
	code, out, _ := f.check("file-size", "", "")
	if code != 1 || !strings.Contains(out, "3,001 lines added") {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, out, errOut := f.check("file-size", head, ""); code != 0 {
		t.Fatalf("after: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestCitationsMarkersFencesAndUpstreamPins(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	f.git("checkout", "-qb", "lane-only")
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	side := f.commit()
	f.git("checkout", "-q", "-")
	for _, tc := range []struct {
		text string
		rc   int
	}{
		{"Evidence " + side + "\n", 1},
		{"[unlanded] Evidence " + side + "\n", 0},
		{"```\nEvidence " + side + "\n```\n", 0},
		{"Evidence " + f.base + "\n", 0},
	} {
		if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\n"+tc.text), 0o644); err != nil {
			t.Fatal(err)
		}
		f.commit()
		code, out, errOut := f.check("citations", "", "")
		if code != tc.rc {
			t.Fatalf("%q: code=%d want %d out=%s err=%s", tc.text, code, tc.rc, out, errOut)
		}
	}
	f.git("update-ref", "refs/remotes/upstream/main", side)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEvidence "+side+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, out, errOut := f.check("citations", "", ""); code != 0 {
		t.Fatalf("upstream pin: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestCommitIdentityPolicyForEachRole(t *testing.T) {
	t.Parallel()
	_, id := loadTestContext(t)
	personal, professional := id[0], id[1]
	unrelated := [2]string{"Fixture", "fixture@example.invalid"}
	wrongName := [2]string{unrelated[0], personal[1]}
	wrongEmail := [2]string{professional[0], unrelated[1]}

	f := newChangeFixture(t, true)
	f.setEnv("GIT_CONFIG_VALUE_0", unrelated[0])
	f.setEnv("GIT_CONFIG_VALUE_1", unrelated[1])

	commitWith := func(author, committer [2]string) string {
		cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", "chore: identity fixture")
		cmd.Dir = f.repo
		cmd.Env = append(append([]string(nil), f.env...),
			"GIT_AUTHOR_NAME="+author[0], "GIT_AUTHOR_EMAIL="+author[1],
			"GIT_COMMITTER_NAME="+committer[0], "GIT_COMMITTER_EMAIL="+committer[1],
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit: %v: %s", err, out)
		}
		return f.git("rev-parse", "HEAD")
	}

	cases := []struct {
		author, committer [2]string
		rejectedRole      string
	}{
		{personal, personal, ""},
		{professional, professional, ""},
		{personal, professional, ""},
		{professional, personal, ""},
		{unrelated, professional, "author"},
		{personal, unrelated, "committer"},
		{wrongName, personal, "author"},
		{professional, wrongName, "committer"},
		{wrongEmail, personal, "author"},
		{professional, wrongEmail, "committer"},
	}
	for _, tc := range cases {
		base := f.git("rev-parse", "HEAD")
		sha := commitWith(tc.author, tc.committer)
		code, out, errOut := f.check("commit-identity", base, sha)
		want := 0
		if tc.rejectedRole != "" {
			want = 1
		}
		if code != want {
			t.Fatalf("author=%v committer=%v: code=%d want=%d out=%s err=%s", tc.author, tc.committer, code, want, out, errOut)
		}
		if tc.rejectedRole != "" {
			if !strings.Contains(out, sha+": "+tc.rejectedRole+" ") {
				t.Fatalf("expected %s rejection in %q", tc.rejectedRole, out)
			}
			other := "committer"
			if tc.rejectedRole == "committer" {
				other = "author"
			}
			if strings.Contains(out, sha+": "+other+" ") {
				t.Fatalf("unexpected %s rejection in %q", other, out)
			}
		}
	}
}

func TestCommitIdentityLocalAndWorktreeOverridesRefused(t *testing.T) {
	t.Parallel()
	_, id := loadTestContext(t)
	personal := id[0]
	f := newChangeFixture(t, true)
	f.git("config", "extensions.worktreeConfig", "true")
	f.git("commit", "-q", "--allow-empty", "-m", "chore: empty")
	for _, scope := range []string{"local", "worktree"} {
		for _, kv := range [][2]string{
			{"user.name", "Wrong"},
			{"user.name", personal[0]},
			{"user.email", personal[1]},
			{"user.email", ""},
		} {
			f.git("config", "--"+scope, kv[0], kv[1])
			code, out, errOut := f.check("commit-identity", "", "")
			if code != 1 || !strings.Contains(out, scope+" "+kv[0]+" overrides") {
				t.Fatalf("scope=%s key=%s val=%q: code=%d out=%s err=%s", scope, kv[0], kv[1], code, out, errOut)
			}
			f.git("config", "--"+scope, "--unset-all", kv[0])
		}
	}
}

func TestCommitIdentityUnreadableIsCouldNotJudge(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	actualGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	stubGit := filepath.Join(f.bin, "git")
	script := "#!/bin/sh\nif [ \"$1\" = \"config\" ] || [ \"$3\" = \"config\" ]; then echo \"cannot read config\" >&2; exit 2; fi\nexec " + actualGit + " \"$@\"\n"
	if err := os.WriteFile(stubGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := f.check("commit-identity", "", "")
	if code != 4 || !strings.Contains(errOut, "could not judge") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsRendererFindingsAndUnavailableToolDistinct(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	for _, tc := range []struct {
		rc, finding, stderr string
		expected            int
	}{
		{"1", "missing document target", "", 1},
		{"1", "", "resolver failed\n", 4},
		{"3", "diagnostic", "", 4},
		{"127", "", "uvx missing\n", 4},
	} {
		f.setEnv("RENDER_RC", tc.rc)
		f.setEnv("RENDER_FINDING", tc.finding)
		f.setEnv("RENDER_ERR", tc.stderr)
		code, out, errOut := f.check("documents", "", "")
		if code != tc.expected {
			t.Fatalf("rc=%s: code=%d want=%d out=%s err=%s", tc.rc, code, tc.expected, out, errOut)
		}
	}
}

func TestDocumentsUnchangedPassIsRemembered(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "other.md"), []byte("# Other\n\n## Target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nSee [other](other.md#target).\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	code, out, errOut := f.check("documents", "", "")
	if code != 0 {
		t.Fatalf("first: code=%d out=%s err=%s", code, out, errOut)
	}
	if len(f.renders()) != 2 {
		t.Fatalf("renders = %v", f.renders())
	}
	code, out, errOut = f.check("documents", "", "")
	if code != 0 {
		t.Fatalf("second: code=%d out=%s err=%s", code, out, errOut)
	}
	if len(f.renders()) != 2 {
		t.Fatalf("remembered pass was rendered again: %v", f.renders())
	}
	if !strings.Contains(errOut, "documents: README.md: remembered pass at ") || !strings.Contains(errOut, "2 document(s): 0 rendered, 2 remembered") {
		t.Fatalf("stderr = %q", errOut)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "unrelated.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 2 {
		t.Fatalf("unrelated commit forgot remembered pass")
	}
}

func TestDocumentsChangedOrChangedTargetRenderedAgain(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "other.md"), []byte("# Other\n\n## Target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nSee [other](other.md#target).\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 2 {
		t.Fatalf("initial")
	}
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nSee [other](other.md#target), again.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 3 {
		t.Fatalf("changed README: renders=%v", f.renders())
	}
	if err := os.WriteFile(filepath.Join(f.repo, "other.md"), []byte("# Other\n\n## Renamed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 5 {
		t.Fatalf("changed target: renders=%v", f.renders())
	}
}

func TestDocumentsRememberedFailNeverReusedAsPass(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nBroken.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	f.setEnv("RENDER_RC", "1")
	f.setEnv("RENDER_FINDING", "missing target")
	if code, _, _ := f.check("documents", "", ""); code != 1 {
		t.Fatalf("expected fail")
	}
	f.setEnv("RENDER_RC", "0")
	f.setEnv("RENDER_FINDING", "")
	for i := 0; i < 2; i++ {
		code, _, errOut := f.check("documents", "", "")
		if code != 0 || strings.Contains(errOut, "remembered") {
			t.Fatalf("attempt %d: code=%d err=%s", i, code, errOut)
		}
	}
	if len(f.renders()) != 3 {
		t.Fatalf("renders=%v", f.renders())
	}
}

func TestDocumentsPassFromAnotherRendererVersionJudgedAgain(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	f.setEnv("RENDER_VERSION", "1.0.0")
	if code, _, _ := f.check("documents", "", ""); code != 0 {
		t.Fatalf("first")
	}
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 1 {
		t.Fatalf("second: renders=%v", f.renders())
	}
	f.setEnv("RENDER_VERSION", "2.0.0")
	code, _, errOut := f.check("documents", "", "")
	if code != 0 || !strings.Contains(errOut, "not from renderer 2.0.0") || len(f.renders()) != 2 {
		t.Fatalf("version change: code=%d err=%s renders=%v", code, errOut, f.renders())
	}
	f.setEnv("RENDER_VERSION_RC", "3")
	if code, _, _ := f.check("documents", "", ""); code != 0 || len(f.renders()) != 3 {
		t.Fatalf("unknown version: renders=%v", f.renders())
	}
}

func TestDocumentsReportWithoutVersionRemembersNothing(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	f.setEnv("RENDER_VERSION", "")
	for i := 0; i < 2; i++ {
		if code, _, _ := f.check("documents", "", ""); code != 0 {
			t.Fatalf("attempt %d", i)
		}
	}
	if len(f.renders()) != 2 {
		t.Fatalf("renders=%v", f.renders())
	}
}

func TestDocumentsFailingRunRemembersOnlyWhatItJudged(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	for name, body := range map[string]string{
		"other.md":  "# Other\n",
		"third.md":  "# Third\n",
		"README.md": "# Fixture\n\nEdited.\n",
	} {
		if err := os.WriteFile(filepath.Join(f.repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.commit()
	f.setEnv("RENDER_RC", "1")
	f.setEnv("RENDER_FINDING", "finding")
	f.setEnv("RENDER_FAIL", "README.md")
	f.setEnv("RENDER_UNCHECKED", "other.md")
	code, out, _ := f.check("documents", "", "")
	if code != 1 || !strings.Contains(out, "could not check") || len(f.renders()) != 3 {
		t.Fatalf("first: code=%d out=%s renders=%v", code, out, f.renders())
	}
	f.setEnv("RENDER_RC", "0")
	f.setEnv("RENDER_FINDING", "")
	f.setEnv("RENDER_FAIL", "")
	f.setEnv("RENDER_UNCHECKED", "")
	code, _, errOut := f.check("documents", "", "")
	if code != 0 || len(f.renders()) != 5 || !strings.Contains(errOut, "documents: third.md: remembered pass at ") {
		t.Fatalf("second: code=%d err=%s renders=%v", code, errOut, f.renders())
	}
}

func TestDocumentsFailingRunAttributesFindingsBeforeRemembering(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	for _, spelling := range []string{"./{}", "elsewhere.md"} {
		_ = os.RemoveAll(filepath.Join(f.repo, ".git", "tillr-gate"))
		f.setEnv("RENDER_RC", "1")
		f.setEnv("RENDER_FINDING", "finding")
		f.setEnv("RENDER_FINDING_FILE", spelling)
		before := len(f.renders())
		for attempt := 1; attempt <= 2; attempt++ {
			code, _, errOut := f.check("documents", "", "")
			if code != 1 || strings.Contains(errOut, "remembered pass") {
				t.Fatalf("spelling %s attempt %d: code=%d err=%s", spelling, attempt, code, errOut)
			}
		}
		if len(f.renders())-before != 2 {
			t.Fatalf("spelling %s: expected 2 renders", spelling)
		}
	}
}

func TestDocumentsPassRestingOnWorkingTreeNotRemembered(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, ".gitignore"), []byte("scratch/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "docs", "b.md"), []byte("# B\n\n## Yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := f.commit()
	if err := os.WriteFile(filepath.Join(f.repo, "docs", "a.md"), []byte("# A\n\nSee [b](b.md#yes) and [n](../scratch/n.md).\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()

	cases := []struct {
		name string
		make func()
		undo func()
	}{
		{
			"ignored file on disk",
			func() {
				_ = os.MkdirAll(filepath.Join(f.repo, "scratch"), 0o755)
				_ = os.WriteFile(filepath.Join(f.repo, "scratch", "n.md"), []byte("# N\n"), 0o644)
			},
			func() { _ = os.RemoveAll(filepath.Join(f.repo, "scratch")) },
		},
		{
			"tracked file edited on disk",
			func() { _ = os.WriteFile(filepath.Join(f.repo, "docs", "b.md"), []byte("# B\n"), 0o644) },
			func() { f.git("checkout", "--", "docs/b.md") },
		},
		{
			"vantage config on disk",
			func() { _ = os.WriteFile(filepath.Join(f.repo, "docs", ".vantage.toml"), []byte("[rules]\n"), 0o644) },
			func() { _ = os.Remove(filepath.Join(f.repo, "docs", ".vantage.toml")) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.RemoveAll(filepath.Join(f.repo, ".git", "tillr-gate"))
			tc.make()
			before := len(f.renders())
			if code, _, _ := f.check("documents", base, ""); code != 0 {
				t.Fatalf("dirty run failed")
			}
			tc.undo()
			code, _, errOut := f.check("documents", base, "")
			if code != 0 || strings.Contains(errOut, "remembered pass") || len(f.renders())-before != 2 {
				t.Fatalf("clean run after dirty: code=%d err=%s renders=%v", code, errOut, f.renders())
			}
			if _, _, errOut := f.check("documents", base, ""); !strings.Contains(errOut, "remembered pass") {
				t.Fatalf("expected remembered pass on third run, got %q", errOut)
			}
		})
	}
}

var (
	tillrGateBuildOnce sync.Once
	tillrGateBin       *testbin.Binary
	tillrGateBinPath   string
	tillrGateBuildErr  error
)

func cleanupTillrGateTestBin() {
	if tillrGateBin != nil {
		tillrGateBin.Cleanup()
	}
}

func buildTillrGateForTest(t *testing.T, root string) string {
	t.Helper()
	tillrGateBuildOnce.Do(func() {
		tillrGateBin = testbin.New("tillr-gate", filepath.Join(root, "tools", "tillr-gate"), ".")
		tillrGateBinPath, tillrGateBuildErr = tillrGateBin.Resolve()
	})
	if tillrGateBuildErr != nil {
		t.Fatal(tillrGateBuildErr)
	}
	return tillrGateBinPath
}

func copyChecksAndStubTree(t *testing.T, root, repo, gateBin string) {
	t.Helper()
	copyChecksAndStubExcept(t, root, repo, gateBin)
}

func copyChecksAndStubExcept(t *testing.T, root, repo, gateBin string, keepChangeIDs ...string) {
	t.Helper()
	keepSet := make(map[string]bool, len(keepChangeIDs))
	for _, id := range keepChangeIDs {
		keepSet[id] = true
	}
	srcChecks := filepath.Join(root, "tools", "gate", "checks")
	dstChecks := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(dstChecks, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(srcChecks)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(srcChecks, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var decl map[string]any
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatal(err)
		}
		id, _ := decl["id"].(string)
		if len(keepSet) > 0 && !keepSet[id] {
			continue
		}
		stub := decl["scope"] == "tree" || id == "go-affected" || id == "go-module-inventory" ||
			id == "testmain-cleanup" || id == "gate-adapters-test" || id == "change-checks-test"
		if stub {
			decl["command"] = []string{"true"}
			decl["remember"] = false
		}
		if decl["scope"] == "change" {
			decl["tier"] = "heavy"
			decl["timeout_ms"] = 60000
			delete(decl, "budget_ms")
		}
		out, _ := json.Marshal(decl)
		if err := os.WriteFile(filepath.Join(dstChecks, e.Name()), out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Copy gateBin to tools/gate/repo-gate in repo so declarations resolve it.
	binBytes, err := os.ReadFile(gateBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "repo-gate"), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	// Copy provenance and test-env-lint helper scripts so their check declarations resolve them.
	for _, helper := range []struct {
		name string
		mode os.FileMode
	}{
		{"provenance.sh", 0o755},
		{"provenance.awk", 0o644},
		{"test-env-lint.sh", 0o755},
	} {
		data, err := os.ReadFile(filepath.Join(root, "tools", "gate", helper.name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "tools", "gate", helper.name), data, helper.mode); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChangeMarkdownOnlyRemembersGoBuildWithoutStartingCompile(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	f.setEnv("YOLO_DURABLE_DIR", t.TempDir())
	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "go-build-tree.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The shipped declaration is heavy; this test drives the fast-tree runner, so it
	// judges the same check with the tier swapped.
	var decl map[string]any
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	decl["tier"] = "fast"
	delete(decl, "timeout_ms")
	decl["budget_ms"] = 2300
	raw, err = json.Marshal(decl)
	if err != nil {
		t.Fatal(err)
	}
	regDir := filepath.Join(f.repo, "build-check")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regDir, "go-build-tree.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	binBytes, _ := os.ReadFile(f.gateBin)
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "gate", "repo-gate"), binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range goToolDirs {
		mod := filepath.Join(f.repo, filepath.FromSlash(dir))
		if err := os.MkdirAll(mod, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module fixture/"+filepath.Base(dir)+"\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mod, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	marker := filepath.Join(t.TempDir(), "compile.log")
	gorootOut, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	realGo := filepath.Join(strings.TrimSpace(string(gorootOut)), "bin", "go")
	goWrapper := filepath.Join(f.bin, "go")
	script := "#!/bin/sh\n" +
		"case \"${1:-}\" in\n" +
		"  list|build|test) printf 'compile\\n' >> " + shellSingleQuote(marker) + " ;;\n" +
		"esac\n" +
		"exec " + shellSingleQuote(realGo) + " \"$@\"\n"
	if err := os.WriteFile(goWrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	base := f.commit()
	logs := filepath.Join(t.TempDir(), "logs")
	runBuild := func() []map[string]any {
		cmd := exec.Command(runner, "checks", "--base", base, "--head", "HEAD", "--fast-tree", "--checks", regDir, "--logs", logs)
		cmd.Dir = f.repo
		cmd.Env = f.env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("runner checks: %v: %s", err, stderr.String())
		}
		var env struct {
			Payload struct {
				Checks []map[string]any `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal %q: %v", stdout.String(), err)
		}
		return env.Payload.Checks
	}

	first := runBuild()
	if first[0]["memory"] != "passed" {
		t.Fatalf("expected memory=passed, got %v", first)
	}
	compilesBefore, _ := os.ReadFile(marker)
	if len(compilesBefore) == 0 {
		t.Fatalf("expected compile log")
	}

	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Markdown-only change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	second := runBuild()
	if len(second) != 1 || second[0]["memory"] != "remembered" {
		t.Fatalf("expected remembered, got %v", second)
	}
	compilesAfter, _ := os.ReadFile(marker)
	if string(compilesAfter) != string(compilesBefore) {
		t.Fatalf("remembered build started a compiler")
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestChangeWorktreeSelectsOwnDefaultDeclarations(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	copyChecksAndStubExcept(t, root, f.repo, f.gateBin, "citations")
	base := f.commit()

	citPath := filepath.Join(f.repo, "tools", "gate", "checks", "citations.json")
	raw, _ := os.ReadFile(citPath)
	var decl map[string]any
	_ = json.Unmarshal(raw, &decl)
	decl["id"] = "fixture-citations"
	out, _ := json.Marshal(decl)
	_ = os.WriteFile(citPath, out, 0o644)

	cmd := exec.Command(runner, "checks", "--worktree", f.repo, "--base", base, "--head", "HEAD", "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = root
	cmd.Env = f.env
	resOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("runner: %v: %s", err, resOut)
	}
	var env struct {
		Payload struct {
			Checks []struct {
				CheckID string `json:"check_id"`
			} `json:"checks"`
		} `json:"payload"`
	}
	_ = json.Unmarshal(resOut, &env)
	found := false
	for _, c := range env.Payload.Checks {
		if c.CheckID == "fixture-citations" {
			found = true
		}
	}
	if !found {
		t.Fatalf("fixture-citations not selected: %+v", env.Payload.Checks)
	}
}

func TestChangeMarkdownRunsAllDeclaredChecksAgainstCallerBase(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	copyChecksAndStubTree(t, root, f.repo, f.gateBin)
	base := f.commit()

	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()

	logs := filepath.Join(f.repo, "logs")
	cmd := exec.Command(runner, "checks", "--base", base, "--head", head, "--logs", logs)
	cmd.Dir = f.repo
	cmd.Env = f.env
	resOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("runner: %v: %s", err, resOut)
	}
	var env struct {
		Payload struct {
			BaseSHA string           `json:"base_sha"`
			Checks  []map[string]any `json:"checks"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(resOut, &env); err != nil {
		t.Fatal(err)
	}
	if env.Payload.BaseSHA != base {
		t.Fatalf("base_sha=%q want=%q", env.Payload.BaseSHA, base)
	}
	expectedIDs := []string{"commit-identity", "citations", "documents", "file-size", "workflows", "elapsed-time"}
	judged := make(map[string]string)
	for _, c := range env.Payload.Checks {
		judged[c["check_id"].(string)] = c["result"].(string)
	}
	for _, id := range expectedIDs {
		if judged[id] != "pass" {
			t.Fatalf("check %s result=%q", id, judged[id])
		}
	}
	if renders := f.renders(); len(renders) != 1 || renders[0] != "vantage-check README.md" {
		t.Fatalf("renders=%v", renders)
	}
}

func TestChangeIdentityRangeMissingDeployedAndOutranks(t *testing.T) {
	t.Parallel()
	root, id := loadTestContext(t)
	personal, professional := id[0], id[1]
	unrelated := [2]string{"Fixture", "fixture@example.invalid"}
	runner := buildTillrGateForTest(t, root)

	f := newChangeFixture(t, true)
	copyChecksAndStubExcept(t, root, f.repo, f.gateBin, "commit-identity")
	base := f.commit()

	commitWith := func(author, committer [2]string) string {
		cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", "chore: identity fixture")
		cmd.Dir = f.repo
		cmd.Env = append(append([]string(nil), f.env...),
			"GIT_AUTHOR_NAME="+author[0], "GIT_AUTHOR_EMAIL="+author[1],
			"GIT_COMMITTER_NAME="+committer[0], "GIT_COMMITTER_EMAIL="+committer[1],
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit: %v: %s", err, out)
		}
		return f.git("rev-parse", "HEAD")
	}

	// Explicit range ignores commits outside base..head.
	explicitBase := commitWith(unrelated, unrelated)
	allowedHead := commitWith(personal, professional)
	commitWith(unrelated, unrelated)
	if code, out, errOut := f.check("commit-identity", explicitBase, allowedHead); code != 0 {
		t.Fatalf("explicit range: code=%d out=%s err=%s", code, out, errOut)
	}

	// Missing deployed identity is exit 4 / error, not rejection.
	f.setEnv("GIT_CONFIG_COUNT", "0")
	f.setEnv("GIT_CONFIG_GLOBAL", "/dev/null")
	f.setEnv("GIT_CONFIG_SYSTEM", "/dev/null")
	f.setEnv("GIT_CONFIG_NOSYSTEM", "1")
	cmd := exec.Command(runner, "checks", "--base", base, "--head", "HEAD", "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 4 {
		t.Fatalf("missing identity: err=%v out=%s", err, out)
	}

	// Missing judgment outranks an earlier rejection.
	f2 := newChangeFixture(t, true)
	copyChecksAndStubExcept(t, root, f2.repo, f2.gateBin, "commit-identity", "documents")
	base2 := f2.commit()
	f2.setEnv("GIT_AUTHOR_NAME", "Wrong")
	if err := os.WriteFile(filepath.Join(f2.repo, "README.md"), []byte("# Changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f2.commit()
	f2.setEnv("RENDER_RC", "3")
	cmd2 := exec.Command(runner, "checks", "--base", base2, "--head", "HEAD", "--logs", filepath.Join(f2.repo, "logs2"))
	cmd2.Dir = f2.repo
	cmd2.Env = f2.env
	out2, err2 := cmd2.CombinedOutput()
	if ee, ok := err2.(*exec.ExitError); !ok || ee.ExitCode() != 4 {
		t.Fatalf("outranks: err=%v out=%s", err2, out2)
	}
}

func TestDocumentsUnavailableRendererIsNotRejection(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	copyChecksAndStubExcept(t, root, f.repo, f.gateBin, "documents")
	base := f.commit()

	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	f.setEnv("RENDER_RC", "3")
	cmd := exec.Command(runner, "checks", "--base", base, "--head", "HEAD", "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 4 {
		t.Fatalf("unavailable renderer: err=%v out=%s", err, out)
	}
	f.setEnv("RENDER_RC", "0")
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.check("documents", base, ""); code != 4 {
		t.Fatalf("dirty markdown: expected 4, got %d", code)
	}
}

func TestChangeAdapterRecordsCompleteFastInventoryIncludingSkips(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	copyChecksAndStubTree(t, root, f.repo, f.gateBin)
	base := f.commit()

	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()

	cmd := exec.Command(f.gateBin, "change-gate", "--base", base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("change-gate: %v: %s", err, stderr.String())
	}
	var env struct {
		Payload struct {
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
			} `json:"checks"`
		} `json:"payload"`
	}
	firstLine := strings.Split(strings.TrimSpace(stdout.String()), "\n")[0]
	if err := json.Unmarshal([]byte(firstLine), &env); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, c := range env.Payload.Checks {
		got[c.CheckID] = c.Result
	}
	skipped := map[string]bool{
		"change-checks-test": true, "format": true, "gate-adapters-test": true,
		"gate-budget": true, "go-affected": true, "go-build": true,
		"go-edges": true, "disabled-tests": true, "sh-syntax": true, "go-module-inventory": true, "testmain-cleanup": true, "go-vet": true, "workflows": true, "provenance": true,
		"pack-sync": true, "constant-time-query-plans": true,
	}
	expected := []string{"commit-identity", "citations", "documents", "file-size", "provenance", "test-env-lint", "workflows", "elapsed-time",
		"gate-budget", "no-python", "scratch", "tracked-tillr", "design-citations", "pack-sync", "statemap", "go-build", "format", "go-affected",
		"go-edges", "disabled-tests", "sh-syntax", "go-module-inventory", "testmain-cleanup", "go-vet", "gate-adapters-test", "change-checks-test", "constant-time-query-plans"}
	if len(got) != len(expected) {
		t.Fatalf("got %d checks (%v), want %d", len(got), got, len(expected))
	}
	for _, id := range expected {
		want := "pass"
		if skipped[id] {
			want = "skipped: no changed path is read"
		}
		if got[id] != want {
			t.Fatalf("%s: got %q want %q", id, got[id], want)
		}
	}
	if !strings.Contains(stderr.String(), "skipped: no changed path is read:") {
		t.Fatalf("expected skip notice on stderr, got %q", stderr.String())
	}
}

func TestChangeRealFormatDeclarationsExecuteOnCleanTree(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	f.setEnv("TILLR_RUN_TMPDIR", t.TempDir())

	justData, err := os.ReadFile(filepath.Join(root, ".justfile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, ".justfile"), justData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "tools", "example"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "example", "a.go"), []byte("package example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "tests"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tests", "format_test.go"), []byte("package tests\n\nimport \"testing\"\n\nfunc TestFormatFixture(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()

	decls := filepath.Join(f.repo, "format-checks")
	if err := os.MkdirAll(decls, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"format.json", "format-test.json"} {
		data, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "format-test.json" {
			// Under parallel shard execution and Landlock cache overhead, compiling
			// the fixture test can exceed the production 60s timeout_ms.
			var decl map[string]any
			if err := json.Unmarshal(data, &decl); err != nil {
				t.Fatal(err)
			}
			decl["timeout_ms"] = 300000
			data, err = json.Marshal(decl)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(decls, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, flag := range []string{"--fast-tree", "--heavy-tree"} {
		cmd := exec.Command(runner, "checks", flag, "--base", f.base, "--head", head, "--checks", decls, "--logs", filepath.Join(f.repo, "logs"))
		cmd.Dir = f.repo
		cmd.Env = f.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", flag, err, out)
		}
	}
}

func TestChangeLoopProgramVerdictAndRendererUnavailable(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	copyChecksAndStubExcept(t, root, f.repo, f.gateBin, "documents")
	base := f.commit()

	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Fixture\n\nEdited.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()

	cmd := exec.Command(f.gateBin, "change-gate", "--base", base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("first: %v: %s", err, out)
	}
	f.setEnv("RENDER_RC", "3")
	f.setEnv("RENDER_VERSION_RC", "3")
	cmd = exec.Command(f.gateBin, "change-gate", "--base", base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	_, err = cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 4 {
		t.Fatalf("expected exit 4 without renderer, got %v", err)
	}
}

func TestChangeLoopProgramKeepsVerdictOfSlowTreeCheck(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()
	argsLog := filepath.Join(t.TempDir(), "runner-args.json")
	runner := filepath.Join(f.bin, "recording-runner")
	script := "#!/usr/bin/env python3\nimport json, sys\nopen(" + jsonQuote(argsLog) + ", 'w').write(json.dumps(sys.argv[1:]))\nsys.exit(1)\n"
	if err := os.WriteFile(runner, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(f.gateBin, "change-gate", "--base", f.base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	_, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("expected exit 1, got %v", err)
	}
	raw, _ := os.ReadFile(argsLog)
	var args []string
	_ = json.Unmarshal(raw, &args)
	if len(args) < 2 || args[0] != "checks" || args[1] != "--fast-tree" {
		t.Fatalf("args=%v", args)
	}
	overrun := ""
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--tree-overrun" {
			overrun = args[i+1]
		}
	}
	if overrun != "keep" {
		t.Fatalf("tree-overrun=%q want keep", overrun)
	}
}

func TestChangeLoopProgramWarmsTrimmedGoCacheOnceOutsideCeilings(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte("# Changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head := f.commit()
	warmLog := filepath.Join(t.TempDir(), "warm.log")
	warmRC := filepath.Join(t.TempDir(), "warm-rc")
	stubGate := filepath.Join(f.repo, "tools", "gate", "repo-gate")
	gateScript := "#!/usr/bin/env python3\nimport os, sys\n" +
		"open(" + jsonQuote(warmLog) + ", 'a').write('warm\\n')\n" +
		"sys.exit(int(open(" + jsonQuote(warmRC) + ").read().strip()))\n"
	if err := os.WriteFile(stubGate, []byte(gateScript), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(f.bin, "recording-runner")
	runnerScript := "#!/usr/bin/env python3\nimport sys\n" +
		"if '--help' in sys.argv:\n    print('  -fast-tree')\n    sys.exit(0)\n" +
		"open(" + jsonQuote(warmLog) + ", 'a').write('runner\\n')\nsys.exit(1)\n"
	if err := os.WriteFile(runner, []byte(runnerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rc := range []string{"4", "0", "0"} {
		_ = os.WriteFile(warmRC, []byte(rc), 0o644)
		cmd := exec.Command(f.gateBin, "change-gate", "--base", f.base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
		cmd.Dir = f.repo
		cmd.Env = f.env
		_, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Fatalf("rc=%s: expected exit 1, got %v", rc, err)
		}
	}
	logBytes, _ := os.ReadFile(warmLog)
	got := strings.Fields(string(logBytes))
	want := []string{"warm", "runner", "warm", "runner", "runner"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("warm log=%v want=%v", got, want)
	}
}

func TestChangeGoModuleAdditionAndRemovalSelectInventoryChecksInCandidateGate(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	checksDir := filepath.Join(f.repo, "inventory-checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go-module-inventory.json", "go-edges.json"} {
		data, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checksDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repoGateBin := buildRepoGateForTest(t)
	repoGateBytes, err := os.ReadFile(repoGateBin)
	if err != nil {
		t.Fatal(err)
	}
	dstRepoGate := filepath.Join(f.repo, "tools", "gate", "repo-gate")
	if err := os.MkdirAll(filepath.Dir(dstRepoGate), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstRepoGate, repoGateBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	markerLog := filepath.Join(f.repo, ".inventory-markers")
	stubGo := filepath.Join(f.bin, "go")
	stubGoScript := "#!/bin/sh\nset -eu\n" +
		"if [ \"${1:-}\" = \"version\" ]; then\n" +
		"  printf 'go version go1.24.0 linux/amd64\\n'\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"${1:-}\" != \"test\" ]; then\n" +
		"  printf 'unexpected go invocation: %s\\n' \"$*\" >&2\n" +
		"  exit 2\n" +
		"fi\n" +
		"case \"$*\" in\n" +
		"  *tillr_scratch_test.go*)\n" +
		"    printf 'testmain-cleanup\\n' >> " + shellSingleQuote(markerLog) + "\n" +
		"    if [ \"${FAIL_TESTMAIN:-}\" = \"1\" ]; then\n" +
		"      printf 'simulated TestMain failure\\n' >&2\n" +
		"      exit 1\n" +
		"    fi\n" +
		"    ;;\n" +
		"  *TestTreeEveryGoModuleIsBuiltAndHasDeclaredSuite*|*TestTreeDeclarationReadingGoModuleReadsInRepoDependencies*)\n" +
		"    case \"$*\" in\n" +
		"      *TestTreeEveryGoModuleIsBuiltAndHasDeclaredSuite*)\n" +
		"        printf 'declared-suites\\n' >> " + shellSingleQuote(markerLog) + "\n" +
		"        ;;\n" +
		"    esac\n" +
		"    case \"$*\" in\n" +
		"      *TestTreeDeclarationReadingGoModuleReadsInRepoDependencies*)\n" +
		"        printf 'in-repo-deps\\n' >> " + shellSingleQuote(markerLog) + "\n" +
		"        ;;\n" +
		"    esac\n" +
		"    ;;\n" +
		"  *TestDiscoverModules*)\n" +
		"    printf 'go-affected-modules\\n' >> " + shellSingleQuote(markerLog) + "\n" +
		"    ;;\n" +
		"  *)\n" +
		"    printf 'unexpected go test invocation: %s\\n' \"$*\" >&2\n" +
		"    exit 2\n" +
		"    ;;\n" +
		"esac\n"
	if err := os.WriteFile(stubGo, []byte(stubGoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "tests"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tests", "tillr_scratch_test.go"), []byte("package cleanup_test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "gate", "go.mod"), []byte("module example.invalid/gate\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "gate", "tree_checks_test.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "tools", "tillr-gate", "goaffected"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr-gate", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-gate\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(f.repo, "tools", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr", "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "tools", "tillr-existing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr-existing", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-existing\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr-existing", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	defPkg := "github.com/mschulkind-oss/tillr/definition"
	defTest := "TestNameOnlyInOneConstantAndOnlyLifecycleConsumers"
	storePkg := "github.com/mschulkind-oss/tillr/store"
	storeTest := "TestEveryStoreProgramFlushesTheSQLiteTraceOnExit"
	confPkg := "github.com/mschulkind-oss/tillr/conformance"
	confTest := "TestContracts"
	edges := map[string]map[string]any{
		defPkg: {
			"builds": []string{},
			"reads":  []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/"},
			"read_tests": map[string][]string{
				"tools/tillr-existing/": {defTest},
				"tools/tillr-gate/":     {defTest},
				"tools/tillr/":          {defTest},
			},
		},
		storePkg: {
			"builds": []string{},
			"reads":  []string{"tools/tillr-existing/", "tools/tillr-gate/"},
			"read_tests": map[string][]string{
				"tools/tillr-existing/": {storeTest},
				"tools/tillr-gate/":     {storeTest},
			},
		},
		confPkg: {
			"builds": []string{},
			"reads":  []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/"},
			"read_tests": map[string][]string{
				"tools/tillr-existing/": {confTest},
				"tools/tillr-gate/":     {confTest},
				"tools/tillr/":          {confTest},
			},
		},
	}
	writeEdges := func() {
		raw, err := json.MarshalIndent(edges, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.repo, "tools", "gate", "go-test-edges.json"), append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkgDir := range []string{"definition", "store", "conformance"} {
		dir := filepath.Join(f.repo, "tools", "tillr", pkgDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stub := "package " + pkgDir + "_test\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestEdgeInputs(t *testing.T) { _ = os.Getenv(\"TILLR_GATE_EDGE_INPUTS\") }\n"
		if err := os.WriteFile(filepath.Join(dir, "edge_inputs_test.go"), []byte(stub), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeEdges()
	base := f.commit()

	runGate := func(baseSHA, headSHA string, extraEnv ...string) (int, map[string]string, string) {
		cmd := exec.Command(runner, "checks", "--fast-tree", "--scope-to-change",
			"--base", baseSHA, "--head", headSHA,
			"--worktree", f.repo, "--checks", checksDir,
			"--logs", filepath.Join(t.TempDir(), "logs"))
		cmd.Dir = f.repo
		cmd.Env = append(append([]string{}, f.env...), extraEnv...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		var env struct {
			Payload struct {
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal stdout=%q stderr=%q: %v", stdout.String(), stderr.String(), err)
		}
		got := make(map[string]string, len(env.Payload.Checks))
		for _, c := range env.Payload.Checks {
			got[c.CheckID] = c.Result
		}
		return code, got, stdout.String() + stderr.String()
	}

	// 1. Ordinary tools/ edit (no go.mod added or removed): go-module-inventory exits 0
	// without invoking the heavy inventory checks.
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr-existing", "main.go"), []byte("package main\nfunc main() { _ = 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	headEdit := f.commit()
	code, checksEdit, out := runGate(base, headEdit)
	if code != 0 || checksEdit["go-edges"] != "pass" || checksEdit["go-module-inventory"] != "pass" {
		t.Fatalf("ordinary edit: code=%d checks=%v out=%s", code, checksEdit, out)
	}
	if _, err := os.Stat(markerLog); !os.IsNotExist(err) {
		t.Fatalf("ordinary tools/ edit should not invoke heavy inventory checks")
	}

	// 2. Candidate adds tools/tillr-new/go.mod without declaring it in go-test-edges.json:
	// both go-edges and go-module-inventory run and fail, and every inventory sub-check executes.
	if err := os.MkdirAll(filepath.Join(f.repo, "tools", "tillr-new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "tools", "tillr-new", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-new\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	headAddUndeclared := f.commit()
	code, checksAddFail, out := runGate(headEdit, headAddUndeclared)
	if code != 1 || checksAddFail["go-edges"] != "fail" || checksAddFail["go-module-inventory"] != "fail" {
		t.Fatalf("undeclared add: code=%d checks=%v out=%s", code, checksAddFail, out)
	}
	wantMarkers := "testmain-cleanup,declared-suites,in-repo-deps,go-affected-modules"
	if gotBytes, err := os.ReadFile(markerLog); err != nil || strings.Join(strings.Fields(string(gotBytes)), ",") != wantMarkers {
		t.Fatalf("markers on add=%q want=%q err=%v", string(gotBytes), wantMarkers, err)
	}

	// 3. Declare tools/tillr-new/ in go-test-edges.json: when TestMain fails, the candidate gate
	// still fails; when all inventory checks pass, the candidate gate passes.
	edges[defPkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/", "tools/tillr-new/"}
	edges[defPkg]["read_tests"].(map[string][]string)["tools/tillr-new/"] = []string{defTest}
	edges[storePkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr-new/"}
	edges[storePkg]["read_tests"].(map[string][]string)["tools/tillr-new/"] = []string{storeTest}
	edges[confPkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/", "tools/tillr-new/"}
	edges[confPkg]["read_tests"].(map[string][]string)["tools/tillr-new/"] = []string{confTest}
	writeEdges()
	headAddDeclared := f.commit()

	_ = os.Remove(markerLog)
	code, checksTMFail, out := runGate(headEdit, headAddDeclared, "FAIL_TESTMAIN=1")
	if code != 1 || checksTMFail["go-edges"] != "pass" || checksTMFail["go-module-inventory"] != "fail" {
		t.Fatalf("testmain fail: code=%d checks=%v out=%s", code, checksTMFail, out)
	}

	_ = os.Remove(markerLog)
	code, checksAddPass, out := runGate(headEdit, headAddDeclared)
	if code != 0 || checksAddPass["go-edges"] != "pass" || checksAddPass["go-module-inventory"] != "pass" {
		t.Fatalf("declared add pass: code=%d checks=%v out=%s", code, checksAddPass, out)
	}
	if gotBytes, err := os.ReadFile(markerLog); err != nil || strings.Join(strings.Fields(string(gotBytes)), ",") != wantMarkers {
		t.Fatalf("markers on pass=%q want=%q err=%v", string(gotBytes), wantMarkers, err)
	}

	// 4. Candidate removes tools/tillr-new/go.mod: inventory checks run again.
	_ = os.Remove(markerLog)
	f.git("rm", "-q", "tools/tillr-new/go.mod")
	edges[defPkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/"}
	delete(edges[defPkg]["read_tests"].(map[string][]string), "tools/tillr-new/")
	edges[storePkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/"}
	delete(edges[storePkg]["read_tests"].(map[string][]string), "tools/tillr-new/")
	edges[confPkg]["reads"] = []string{"tools/tillr-existing/", "tools/tillr-gate/", "tools/tillr/"}
	delete(edges[confPkg]["read_tests"].(map[string][]string), "tools/tillr-new/")
	writeEdges()
	headRemove := f.commit()
	code, checksRemove, out := runGate(headAddDeclared, headRemove)
	if code != 0 || checksRemove["go-edges"] != "pass" || checksRemove["go-module-inventory"] != "pass" {
		t.Fatalf("remove: code=%d checks=%v out=%s", code, checksRemove, out)
	}
	if gotBytes, err := os.ReadFile(markerLog); err != nil || strings.Join(strings.Fields(string(gotBytes)), ",") != wantMarkers {
		t.Fatalf("markers on remove=%q want=%q err=%v", string(gotBytes), wantMarkers, err)
	}
}

func writeFixtureFile(t *testing.T, repo, relPath, content string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func validWatchRecordDoc(dependsOnYAML string) string {
	return "---\ntitle: \"Watch decision\"\nstatus: draft\nstage: DECIDED\ndepends-on:\n" + dependsOnYAML + "\n---\n\n# Watch decision\n"
}

func TestDocumentsWatchDecisionRecordClause1Anchors(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	mainPath := "docs/design/tillr-watch.md"

	// Initial commit with docs/design/tillr-watch.md containing D-TW1.
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n\n<a id=\"D-TW1\"></a>D-TW1\n")
	base := f.commit()

	// Refusal: adding a brand-new docs/design/tillr-watch.md with a D-TW anchor (A status) fails clause 1.
	code, out, errOut := f.check("documents", f.base, base)
	if code != 1 {
		t.Fatalf("add main with D-TW1: code=%d out=%q err=%q", code, out, errOut)
	}
	lines := splitLines(out)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], mainPath+": ") || !strings.Contains(lines[0], "d-tw1") || !strings.Contains(lines[0], "clause 1") || !strings.Contains(lines[0], "docs/design/tillr-watch/<slug>.md") || !strings.Contains(lines[0], "docs/design/tillr-watch/decision-record-files.md") {
		t.Fatalf("unexpected clause 1 add finding: %q", out)
	}

	// Refusal: HTML id/name (double and single quoted), ATX heading slug, and Vantage question id
	// each produce one finding line in sorted anchor order.
	writeFixtureFile(t, f.repo, mainPath, strings.Join([]string{
		"# Watch",
		"",
		`<a id="D-TW1"></a>D-TW1`,
		`<a id="D-TW99"></a>D-TW99`,
		`<a name='D-TW100'></a>D-TW100`,
		`## D-TW101: New heading`,
		`<!-- vantage: question id=D-TW102 -->`,
		"",
	}, "\n"))
	f.commit()
	code, out, errOut = f.check("documents", base, "")
	if code != 1 {
		t.Fatalf("clause 1 multi-anchor: code=%d out=%q err=%q", code, out, errOut)
	}
	lines = splitLines(out)
	wantAnchors := []string{"d-tw100", "d-tw101-new-heading", "d-tw102", "d-tw99"}
	if len(lines) != len(wantAnchors) {
		t.Fatalf("clause 1 lines=%d want %d; out=%q", len(lines), len(wantAnchors), out)
	}
	for i, want := range wantAnchors {
		if !strings.HasPrefix(lines[i], mainPath+": ") || !strings.Contains(lines[i], want) || !strings.Contains(lines[i], "clause 1") || !strings.Contains(lines[i], "docs/design/tillr-watch/decision-record-files.md") {
			t.Fatalf("line[%d]=%q want anchor %q", i, lines[i], want)
		}
	}
	if len(f.renders()) != 0 {
		t.Fatalf("clause 1 refusal should not invoke vantage-check; renders=%v", f.renders())
	}

	// Pass: editing prose, deleting existing D-TW1, adding OQ-TW9, and writing D-TW inside fenced code blocks.
	writeFixtureFile(t, f.repo, mainPath, strings.Join([]string{
		"# Watch",
		"",
		"Updated prose without D-TW1.",
		`<a id="OQ-TW9"></a>OQ-TW9`,
		"```markdown",
		"## D-TW999: Inside backtick fence",
		`<a id="D-TW998"></a>`,
		"```",
		"~~~markdown",
		"<!-- vantage: question id=D-TW997 -->",
		"~~~",
		"",
	}, "\n"))
	f.commit()
	code, out, errOut = f.check("documents", base, "")
	if code != 0 {
		t.Fatalf("clause 1 pass cases: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestDocumentsWatchDecisionRecordClause2MixedEdits(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	mainPath := "docs/design/tillr-watch.md"
	existingRec := "docs/design/tillr-watch/existing.md"
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n")
	writeFixtureFile(t, f.repo, existingRec, validWatchRecordDoc("  - ../tillr-watch.md"))
	base := f.commit()

	// Refusal: add new record while modifying docs/design/tillr-watch.md.
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n\nEdited.\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/new-rule.md", validWatchRecordDoc("  - ../tillr-watch.md"))
	f.commit()
	code, out, errOut := f.check("documents", base, "")
	if code != 1 {
		t.Fatalf("mixed add + modify main: code=%d out=%q err=%q", code, out, errOut)
	}
	lines := splitLines(out)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], mainPath+": ") || !strings.Contains(lines[0], "docs/design/tillr-watch/new-rule.md") || !strings.Contains(lines[0], "clause 2") || !strings.Contains(lines[0], "docs/design/tillr-watch/decision-record-files.md") {
		t.Fatalf("unexpected clause 2 main-modify finding: %q", out)
	}

	// Refusal: add new record while deleting docs/design/tillr-watch.md and modifying existing record.
	f.git("reset", "--hard", "-q", base)
	f.git("rm", "-q", mainPath)
	writeFixtureFile(t, f.repo, existingRec, validWatchRecordDoc("  - ../tillr-watch.md")+"\nEdited.\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/new-rule.md", validWatchRecordDoc("  - ../tillr-watch.md"))
	f.commit()
	code, out, errOut = f.check("documents", base, "")
	if code != 1 {
		t.Fatalf("mixed add + delete main + modify existing: code=%d out=%q err=%q", code, out, errOut)
	}
	lines = splitLines(out)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], mainPath+": ") || !strings.HasPrefix(lines[1], existingRec+": ") {
		t.Fatalf("unexpected clause 2 multi-path findings: %q", out)
	}

	// Refusal: git mv of existing record inside docs/design/tillr-watch/ caught via --no-renames as A + D.
	f.git("reset", "--hard", "-q", base)
	f.git("mv", existingRec, "docs/design/tillr-watch/renamed.md")
	f.commit()
	code, out, errOut = f.check("documents", base, "")
	if code != 1 {
		t.Fatalf("git mv existing record: code=%d out=%q err=%q", code, out, errOut)
	}
	lines = splitLines(out)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], existingRec+": ") || !strings.Contains(lines[0], "docs/design/tillr-watch/renamed.md") || !strings.Contains(lines[0], "clause 2") {
		t.Fatalf("unexpected clause 2 git-mv finding: %q", out)
	}

	// Pass: adding a valid record alone + unrelated file outside docs/design/tillr-watch*.
	f.git("reset", "--hard", "-q", base)
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/solo.md", validWatchRecordDoc("  - ../tillr-watch.md"))
	writeFixtureFile(t, f.repo, "README.md", "# Fixture\n\nUnrelated.\n")
	f.commit()
	if code, out, errOut := f.check("documents", base, ""); code != 0 {
		t.Fatalf("solo add + unrelated: code=%d out=%q err=%q", code, out, errOut)
	}

	// Pass: modifying main and deleting existing record with zero added record files.
	f.git("reset", "--hard", "-q", base)
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n\nCleanup.\n")
	f.git("rm", "-q", existingRec)
	f.commit()
	if code, out, errOut := f.check("documents", base, ""); code != 0 {
		t.Fatalf("modify/delete with zero added records: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestDocumentsWatchDecisionRecordClause3DependsOn(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch.md", "# Watch\n")
	base := f.commit()

	// Refusal: no frontmatter, wrong depends-on, and wrong relative depth in nested subdirectory.
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/a-no-fm.md", "# No frontmatter\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/b-wrong-dep.md", "---\ntitle: \"Wrong\"\ndepends-on:\n  - ../other.md\n---\n\n# Wrong\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/sub/c-bad-rel.md", "---\ntitle: \"Nested\"\ndepends-on:\n  - ../tillr-watch.md\n---\n\n# Nested\n")
	f.commit()
	code, out, errOut := f.check("documents", base, "")
	if code != 1 {
		t.Fatalf("clause 3 refusals: code=%d out=%q err=%q", code, out, errOut)
	}
	lines := splitLines(out)
	wantPaths := []string{
		"docs/design/tillr-watch/a-no-fm.md",
		"docs/design/tillr-watch/b-wrong-dep.md",
		"docs/design/tillr-watch/sub/c-bad-rel.md",
	}
	if len(lines) != len(wantPaths) {
		t.Fatalf("clause 3 lines=%d want %d; out=%q", len(lines), len(wantPaths), out)
	}
	for i, wp := range wantPaths {
		if !strings.HasPrefix(lines[i], wp+": ") || !strings.Contains(lines[i], "clause 3") || !strings.Contains(lines[i], "depends-on") || !strings.Contains(lines[i], "docs/design/tillr-watch/decision-record-files.md") {
			t.Fatalf("line[%d]=%q want path %q", i, lines[i], wp)
		}
	}

	// Pass: scalar, inline-list (with fragment & comment), block-list (with comment), and nested ../../tillr-watch.md.
	f.git("reset", "--hard", "-q", base)
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/scalar.md", "---\ntitle: \"Scalar\"\ndepends-on: ../tillr-watch.md # main\n---\n\n# Scalar\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/inline.md", "---\ntitle: \"Inline\"\ndepends-on: [\"../other.md\", '../tillr-watch.md#D-TW5'] # list\n---\n\n# Inline\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/block.md", "---\ntitle: \"Block\"\ndepends-on:\n  - ../tillr-watch.md#section-1 # comment\n---\n\n# Block\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/sub/nested.md", "---\ntitle: \"Nested\"\ndepends-on:\n  - ../../tillr-watch.md\n---\n\n# Nested\n")
	f.commit()
	if code, out, errOut := f.check("documents", base, ""); code != 0 {
		t.Fatalf("clause 3 valid forms: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestDocumentsWatchDecisionRecordMultiViolationDegenerateAndCacheProof(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	mainPath := "docs/design/tillr-watch.md"
	existingRec := "docs/design/tillr-watch/existing.md"
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n")
	writeFixtureFile(t, f.repo, existingRec, validWatchRecordDoc("  - ../tillr-watch.md"))
	base := f.commit()

	// Degenerate range: base == HEAD passes.
	if code, out, errOut := f.check("documents", base, base); code != 0 {
		t.Fatalf("base==HEAD: code=%d out=%q err=%q", code, out, errOut)
	}

	// Unrelated change passes without watch findings.
	writeFixtureFile(t, f.repo, "README.md", "# Fixture\n\nOther.\n")
	unrelated := f.commit()
	if code, out, errOut := f.check("documents", base, unrelated); code != 0 {
		t.Fatalf("unrelated: code=%d out=%q err=%q", code, out, errOut)
	}

	// Multi-violation without short-circuiting: Clause 1 + Clause 2 (2 files) + Clause 3 = 4 lines.
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n\n<a id=\"D-TW88\"></a>D-TW88\n")
	writeFixtureFile(t, f.repo, existingRec, validWatchRecordDoc("  - ../tillr-watch.md")+"\nTouched.\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/bad-new.md", "# Missing frontmatter\n")
	violatingHead := f.commit()
	_ = os.Remove(f.renderLog)
	code, out, errOut := f.check("documents", unrelated, violatingHead)
	if code != 1 {
		t.Fatalf("multi-violation: code=%d out=%q err=%q", code, out, errOut)
	}
	lines := splitLines(out)
	if len(lines) != 4 {
		t.Fatalf("expected 4 non-short-circuited findings, got %d: %q", len(lines), out)
	}
	if !strings.Contains(lines[0], "clause 1") || !strings.Contains(lines[1], "clause 2") || !strings.Contains(lines[2], "clause 2") || !strings.Contains(lines[3], "clause 3") {
		t.Fatalf("unexpected multi-violation ordering/clauses: %q", out)
	}
	if len(f.renders()) != 0 {
		t.Fatalf("multi-violation refusal must not call vantage-check; renders=%v", f.renders())
	}

	// Cache-proof refusal: warm remembered vantage-check passes for the exact violating blobs
	// by checking a range where those blobs are already at base (zero watch diff), then re-check
	// the violating range and confirm it still exits 1 without rendering.
	writeFixtureFile(t, f.repo, "README.md", "# Fixture\n\nWarm cache.\n")
	warmHead := f.commit()
	// Edit mainPath prose only (preserving D-TW88) and bad-new.md in a commit from violatingHead
	// so judgeDocuments runs and remembers passes for those blobs.
	writeFixtureFile(t, f.repo, mainPath, "# Watch\n\n<a id=\"D-TW88\"></a>D-TW88\n\nCached.\n")
	writeFixtureFile(t, f.repo, "docs/design/tillr-watch/bad-new.md", "# Missing frontmatter\n\nCached.\n")
	cachedHead := f.commit()
	if code, out, errOut := f.check("documents", warmHead, cachedHead); code != 0 {
		t.Fatalf("warm cache run: code=%d out=%q err=%q", code, out, errOut)
	}
	_ = os.Remove(f.renderLog)
	// Now check unrelated..cachedHead: both blobs have remembered passes, yet all 3 clauses still fail.
	code, out, errOut = f.check("documents", unrelated, cachedHead)
	if code != 1 {
		t.Fatalf("cache-proof refusal: code=%d out=%q err=%q", code, out, errOut)
	}
	if len(splitLines(out)) != 4 {
		t.Fatalf("cache-proof findings=%q", out)
	}
	if len(f.renders()) != 0 {
		t.Fatalf("cache-proof refusal must not call vantage-check; renders=%v", f.renders())
	}
}

func TestChangeSuitesRunPreMergeOnGateEditsOutsideFastBudget(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	checksDir := filepath.Join(root, "tools", "gate", "checks")

	for _, id := range []string{"gate-adapters-test", "change-checks-test"} {
		raw, err := os.ReadFile(filepath.Join(checksDir, id+".json"))
		if err != nil {
			t.Fatalf("read %s.json: %v", id, err)
		}
		var decl map[string]any
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatalf("unmarshal %s.json: %v", id, err)
		}
		if decl["scope"] != "change" || decl["tier"] != "heavy" {
			t.Fatalf("%s.json: scope=%v tier=%v, want change/heavy", id, decl["scope"], decl["tier"])
		}
		if _, hasBudget := decl["budget_ms"]; hasBudget {
			t.Fatalf("%s.json must not declare budget_ms (must stay outside the fast tier's time sum)", id)
		}
		if timeout, ok := decl["timeout_ms"].(float64); !ok || timeout <= 0 {
			t.Fatalf("%s.json: timeout_ms=%v, want positive number", id, decl["timeout_ms"])
		}
		if remember, ok := decl["remember"].(bool); !ok || remember {
			t.Fatalf("%s.json: remember=%v, want false", id, decl["remember"])
		}
	}

	// Verify gate-budget still passes with the real checks directory (suites are outside the 9000 ms fast sum).
	fBudget := newChangeFixture(t, true)
	if out, err := exec.Command(fBudget.gateBin, "gate-budget", checksDir).CombinedOutput(); err != nil {
		t.Fatalf("gate-budget failed: %v: %s", err, out)
	}

	cases := []struct {
		name      string
		changed   string
		wantToRun bool
	}{
		{"tillr-gate", "tools/tillr-gate/sample.go", true},
		{"tools-gate", "tools/gate/sample.go", true},
		{"pack-mirror-tillr-gate", "yolo-packs/tillr/files/local/share/tillr/tillr-gate/sample.go", true},
		{"pack-program-tillr-gate", "yolo-packs/tillr/programs/tillr-gate/run", true},
		{"elsewhere-readme", "README.md", false},
		{"elsewhere-drain", "tools/tillr-drain/drain/sample.go", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newChangeFixture(t, true)
			markerFile := filepath.Join(f.repo, ".suite-markers")
			dstChecks := filepath.Join(f.repo, "tools", "gate", "checks")
			if err := os.MkdirAll(dstChecks, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"gate-adapters-test", "change-checks-test"} {
				raw, err := os.ReadFile(filepath.Join(checksDir, id+".json"))
				if err != nil {
					t.Fatal(err)
				}
				var decl map[string]any
				if err := json.Unmarshal(raw, &decl); err != nil {
					t.Fatal(err)
				}
				decl["command"] = []string{"sh", "-c", "printf '%s\\n' " + id + " >> " + jsonQuote(markerFile), id}
				out, _ := json.Marshal(decl)
				if err := os.WriteFile(filepath.Join(dstChecks, id+".json"), out, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			base := f.commit()

			writeFixtureFile(t, f.repo, tc.changed, "changed\n")
			head := f.commit()

			cmd := exec.Command(f.gateBin, "change-gate", "--base", base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
			cmd.Dir = f.repo
			cmd.Env = f.env
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("change-gate (%s): %v: stdout=%s stderr=%s", tc.changed, err, stdout.String(), stderr.String())
			}

			var env struct {
				Payload struct {
					Checks []struct {
						CheckID string `json:"check_id"`
						Result  string `json:"result"`
					} `json:"checks"`
				} `json:"payload"`
			}
			firstLine := strings.Split(strings.TrimSpace(stdout.String()), "\n")[0]
			if err := json.Unmarshal([]byte(firstLine), &env); err != nil {
				t.Fatalf("parse verdict: %v: %s", err, stdout.String())
			}
			results := make(map[string]string)
			for _, c := range env.Payload.Checks {
				results[c.CheckID] = c.Result
			}
			markersRaw, _ := os.ReadFile(markerFile)
			markers := string(markersRaw)
			for _, id := range []string{"gate-adapters-test", "change-checks-test"} {
				if tc.wantToRun {
					if results[id] != "pass" {
						t.Fatalf("%s for %s: result=%q want pass (all=%v)", id, tc.changed, results[id], results)
					}
					if !strings.Contains(markers, id+"\n") {
						t.Fatalf("%s for %s did not execute (markers=%q)", id, tc.changed, markers)
					}
				} else {
					if results[id] != "skipped: no changed path is read" {
						t.Fatalf("%s for %s: result=%q want skipped (all=%v)", id, tc.changed, results[id], results)
					}
					if strings.Contains(markers, id+"\n") {
						t.Fatalf("%s for %s unexpectedly executed (markers=%q)", id, tc.changed, markers)
					}
				}
			}
		})
	}
}

func TestChangeLandingGateRefusesBrokenGateAdapterBeforeMerge(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)

	// Install the real, unmodified gate-adapters-test.json declaration.
	dstChecks := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(dstChecks, 0o755); err != nil {
		t.Fatal(err)
	}
	rawDecl, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "gate-adapters-test.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstChecks, "gate-adapters-test.json"), rawDecl, 0o644); err != nil {
		t.Fatal(err)
	}

	// Minimal Go module stub under tools/gate/ so gate-adapters-test compiles cleanly.
	if entries, err := os.ReadDir(filepath.Join(f.repo, "tools", "gate")); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				_ = os.Remove(filepath.Join(f.repo, "tools", "gate", e.Name()))
			}
		}
	}
	writeFixtureFile(t, f.repo, "tools/gate/go.mod", "module example.invalid/gate\n\ngo 1.24\n")
	writeFixtureFile(t, f.repo, "tools/gate/change_gate_test.go", "package main\n\nimport \"testing\"\n\nfunc TestChangeGateStub(t *testing.T) {}\n")
	base := f.commit()
	f.git("branch", "-f", "main", base)

	// Cut a candidate branch and commit a broken gate adapter test.
	f.git("checkout", "-qb", "lane-broken-adapter", base)
	writeFixtureFile(t, f.repo, "tools/gate/change_gate_test.go", "package main\n\nimport \"testing\"\n\nfunc TestChangeGateStub(t *testing.T) { t.Fatal(\"broken gate adapter\") }\n")
	head := f.commit()

	// Run the landing gate before merging the candidate into main.
	cmd := exec.Command(f.gateBin, "change-gate", "--base", base, "--head", head, "--runner", runner, "--logs", filepath.Join(f.repo, "logs"))
	cmd.Dir = f.repo
	cmd.Env = f.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		gateLog, _ := os.ReadFile(filepath.Join(f.repo, "logs", "00-gate-adapters-test.log"))
		t.Fatalf("landing gate must refuse broken gate adapter with exit 1, got err=%v stdout=%s stderr=%s gate-log=%s", err, stdout.String(), stderr.String(), gateLog)
	}

	var env struct {
		Payload struct {
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
			} `json:"checks"`
		} `json:"payload"`
	}
	firstLine := strings.Split(strings.TrimSpace(stdout.String()), "\n")[0]
	if err := json.Unmarshal([]byte(firstLine), &env); err != nil {
		t.Fatalf("parse verdict: %v: %s", err, stdout.String())
	}
	foundFail := false
	for _, c := range env.Payload.Checks {
		if c.CheckID == "gate-adapters-test" && c.Result == "fail" {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected gate-adapters-test to fail in landing gate verdict, got %+v", env.Payload.Checks)
	}
	// Because the landing gate refused the candidate, main was not merged and remains at base.
	if gotMain := f.git("rev-parse", "main"); gotMain != base {
		t.Fatalf("main moved to %s despite landing gate refusal (base=%s)", gotMain, base)
	}
}

func TestDocumentsUnroutedQuestionRefusedUntilRoadmapLinksIt(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	f := newChangeFixture(t, false)
	rawCfg, err := os.ReadFile(filepath.Join(root, ".vantage.toml"))
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, f.repo, ".vantage.toml", string(rawCfg))
	writeFixtureFile(t, f.repo, "docs/roadmap.md", "---\ntitle: \"Roadmap\"\nstatus: accepted\n---\n\n# Roadmap\n\n## Icebox\n\n- Existing item.\n")
	base := f.commit()

	designDoc := "---\ntitle: \"Sample design\"\nstatus: in-review\nstage: DESIGN\n---\n\n# Sample design\n\n## Open questions\n\n1. 💬 **OQ-SM1: Which option should we pick?**\n\n   <!-- vantage: question id=OQ-SM1 leaning=\"Option A\" -->\n\n   _Leaning:_ Option A.\n"
	writeFixtureFile(t, f.repo, "docs/design/sample.md", designDoc)
	unroutedHead := f.commit()

	code, out, errOut := f.check("documents", base, unroutedHead)
	if code != 1 {
		t.Fatalf("expected unrouted question to fail documents check (exit 1), got code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, "planning/unrouted") || !strings.Contains(out, "OQ-SM1") || !strings.Contains(out, "docs/roadmap.md") {
		t.Fatalf("expected planning/unrouted finding naming OQ-SM1 and docs/roadmap.md, got out=%s err=%s", out, errOut)
	}

	writeFixtureFile(t, f.repo, "docs/roadmap.md", "---\ntitle: \"Roadmap\"\nstatus: accepted\n---\n\n# Roadmap\n\n## Icebox\n\n- Existing item.\n- [Sample design](design/sample.md)\n")
	routedHead := f.commit()

	code, out, errOut = f.check("documents", base, routedHead)
	if code != 0 {
		t.Fatalf("expected routed design to pass documents check (exit 0), got code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsUnroutedBacklogAllowedAndCannotGrow(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	f := newChangeFixture(t, false)
	rawCfg, err := os.ReadFile(filepath.Join(root, ".vantage.toml"))
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, f.repo, ".vantage.toml", string(rawCfg))
	writeFixtureFile(t, f.repo, "docs/roadmap.md", "---\ntitle: \"Roadmap\"\nstatus: accepted\n---\n\n# Roadmap\n\n## Icebox\n\n- Existing item.\n")
	legacyDoc := "---\ntitle: \"Legacy design\"\nstatus: in-review\nstage: DESIGN\n---\n\n# Legacy design\n\nContext.\n\n## Open questions\n\n1. 💬 **OQ-LG1: Pre-existing unrouted question?**\n\n   <!-- vantage: question id=OQ-LG1 leaning=\"Option A\" -->\n\n   _Leaning:_ Option A.\n"
	writeFixtureFile(t, f.repo, "docs/design/legacy.md", legacyDoc)
	writeFixtureFile(t, f.repo, unroutedBacklogPath, "[\n  \"docs/design/legacy.md#OQ-LG1\"\n]\n")
	base := f.commit()

	// Editing the legacy document without adding any new unrouted question passes.
	writeFixtureFile(t, f.repo, "docs/design/legacy.md", strings.ReplaceAll(legacyDoc, "Context.", "Updated context."))
	editHead := f.commit()
	if code, out, errOut := f.check("documents", base, editHead); code != 0 {
		t.Fatalf("editing doc with backlog question must pass, got code=%d out=%s err=%s", code, out, errOut)
	}

	// Adding a new unrouted question beside the backlog question fails and names only the new question.
	withNewQ := legacyDoc + "\n2. 💬 **OQ-LG2: Brand new unrouted question?**\n\n   <!-- vantage: question id=OQ-LG2 leaning=\"Option B\" -->\n\n   _Leaning:_ Option B.\n"
	writeFixtureFile(t, f.repo, "docs/design/legacy.md", withNewQ)
	newQHead := f.commit()
	code, out, errOut := f.check("documents", editHead, newQHead)
	if code != 1 {
		t.Fatalf("new unrouted question beside backlog must fail (exit 1), got code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, "OQ-LG2") {
		t.Fatalf("expected failure to name OQ-LG2, got out=%s err=%s", out, errOut)
	}
	if strings.Contains(out, "OQ-LG1") {
		t.Fatalf("expected backlog question OQ-LG1 to stay suppressed, got out=%s", out)
	}

	// Growing the recorded backlog file is refused even when no Markdown file changes.
	writeFixtureFile(t, f.repo, unroutedBacklogPath, "[\n  \"docs/design/legacy.md#OQ-LG1\",\n  \"docs/design/legacy.md#OQ-LG2\"\n]\n")
	growHead := f.commit()
	code, out, errOut = f.check("documents", newQHead, growHead)
	if code != 1 {
		t.Fatalf("growing recorded backlog must fail (exit 1), got code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, unroutedBacklogPath) || !strings.Contains(out, "docs/design/legacy.md#OQ-LG2") {
		t.Fatalf("expected backlog growth refusal naming file and added entry, got out=%s err=%s", out, errOut)
	}
}

func TestDocumentsDesignWorkflowPromptsRequireRoadmapLinkWithoutPriority(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	cases := []struct {
		file    string
		stageID string
	}{
		{"config/tillr/workflows/scouted-design@v1.json", "write"},
		{"config/tillr/workflows/design-from-scouts@v1.json", "join"},
	}
	for _, tc := range cases {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tc.file)))
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		var wf struct {
			Stages []struct {
				ID     string `json:"id"`
				Prompt string `json:"prompt"`
			} `json:"stages"`
		}
		if err := json.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("parse %s: %v", tc.file, err)
		}
		found := false
		for _, s := range wf.Stages {
			if s.ID != tc.stageID {
				continue
			}
			found = true
			lower := strings.ToLower(s.Prompt)
			for _, want := range []string{"do not edit", "docs/roadmap.md", "never place a design in the roadmap's icebox"} {
				if !strings.Contains(lower, want) {
					t.Errorf("%s stage %s prompt missing %q: %s", tc.file, tc.stageID, want, s.Prompt)
				}
			}
			for _, forbid := range []string{"add a link to the design from the appropriate active section of a tracked roadmap in the same change"} {
				if strings.Contains(lower, forbid) {
					t.Errorf("%s stage %s prompt still requires direct roadmap edit %q: %s", tc.file, tc.stageID, forbid, s.Prompt)
				}
			}
		}
		if !found {
			t.Fatalf("%s missing stage %s", tc.file, tc.stageID)
		}
	}
}

func TestDocumentsPlanningIndexExcludesScratch(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	f := newChangeFixture(t, false)
	rawCfg, err := os.ReadFile(filepath.Join(root, ".vantage.toml"))
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, f.repo, ".vantage.toml", string(rawCfg))
	writeFixtureFile(t, f.repo, "docs/roadmap.md", "---\ntitle: \"Roadmap\"\nstatus: accepted\n---\n\n# Roadmap\n")
	f.commit()

	// Create an untracked scratch roadmap and an unreadable scratch file.
	writeFixtureFile(t, f.repo, "scratch/tillr-build-src/docs/roadmap.md", "---\ntitle: \"Scratch Roadmap\"\n---\n\n# Scratch Roadmap\n")
	if err := os.Symlink("/nonexistent-vantage-target", filepath.Join(f.repo, "scratch", "unreadable.md")); err != nil {
		t.Fatal(err)
	}

	uvxBin := filepath.Join(f.bin, "uvx")
	if _, err := os.Stat(uvxBin); err != nil {
		uvxBin = "uvx"
	}
	cmd := exec.Command(uvxBin, "vantage-check", "index", "--format", "json")
	cmd.Dir = f.repo
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("vantage-check index: %v: %s", err, out)
	}
	var parsed struct {
		Roadmaps []struct {
			Path string `json:"path"`
		} `json:"roadmaps"`
		Index struct {
			Unreadable []struct {
				Path string `json:"path"`
			} `json:"unreadable"`
		} `json:"index"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("parse index json: %v: %s", err, out)
	}
	for _, rm := range parsed.Roadmaps {
		if strings.HasPrefix(rm.Path, "scratch/") {
			t.Fatalf("planning index discovered scratch roadmap: %s", rm.Path)
		}
	}
	for _, u := range parsed.Index.Unreadable {
		if strings.HasPrefix(u.Path, "scratch/") {
			t.Fatalf("planning index reported unreadable scratch file: %s", u.Path)
		}
	}
}

func (f *changeFixture) provenanceDoc(text string) string {
	f.t.Helper()
	p := filepath.Join(f.repo, "docs", "tillr", "fixture.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return f.commit()
}

const provenanceLedgerHead = "# Fixture\n\n## Decision Ledger\n\n| ID | Ruling / Decision | Date |\n| :--- | :--- | :--- |\n"

func TestProvenanceCheckLedgerRows(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	base := f.provenanceDoc(provenanceLedgerHead)
	for _, tc := range []struct {
		name string
		row  string
		rc   int
	}{
		{"quoted and dated", "| OQ-1 | **Owner ruling:** yes. *\"Yes, do it.\"* | 2026-11-20 |\n", 0},
		{"unquoted", "| OQ-1 | **Owner ruling:** yes. | 2026-11-20 |\n", 1},
		{"undated", "| OQ-1 | **Owner ruling:** yes. *\"Yes.\"* | |\n", 1},
		{"curly quotes", "| OQ-1 | The owner ruled: “Yes.” | 2026-11-20 |\n", 0},
		{"curly quotes with utf8 punctuation", "| OQ-1 | The owner ruled: “Yes — it’s fine… really–done.” | 2026-11-20 |\n", 0},
		{"empty curly quotes", "| OQ-1 | The owner ruled: “” | 2026-11-20 |\n", 1},
		{"ruled without quote", "| OQ-1 | The owner ruled yes | 2026-11-20 |\n", 1},
		{"designer decision", "| D-1 | Designer's decision: the owner may overturn it. | 2026-11-20 |\n", 0},
		{"awaits owner", "| D-2 | Awaits owner. | 2026-11-20 |\n", 0},
		{"withdrawn", "| OQ-1 | Withdrawn. | 2026-11-20 |\n", 0},
		{"operator request", "| D-3 | Operator request: ruled out by the build. | 2026-11-20 |\n", 0},
		{"explicit owner ruling beats mark", "| OQ-1 | Owner ruling, superseded. | 2026-11-20 |\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.provenanceDoc(provenanceLedgerHead + tc.row)
			code, out, errOut := f.check("provenance", base, "")
			if code != tc.rc {
				t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
			}
			if tc.rc == 1 && !strings.Contains(out, "docs/tillr/fixture.md:7:") {
				t.Fatalf("finding lacks path:line: %s", out)
			}
		})
	}
}

func TestProvenanceCheckFencedAndUnchangedLinesPass(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	bad := "| OQ-1 | **Owner ruling:** yes. | 2026-11-20 |\n"
	f.provenanceDoc(provenanceLedgerHead + bad)
	base := f.git("rev-parse", "HEAD")
	f.provenanceDoc(provenanceLedgerHead + bad + "\nMore prose.\n\n```\n" + bad + "```\n")
	if code, out, errOut := f.check("provenance", base, ""); code != 0 {
		t.Fatalf("unchanged and fenced: code=%d out=%s err=%s", code, out, errOut)
	}
	f.provenanceDoc("# Fixture\n\n```\n## Decision Ledger\n" + bad + "```\n")
	if code, out, errOut := f.check("provenance", base, ""); code != 0 {
		t.Fatalf("fenced ledger: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestProvenanceCheckOutsideDocsIsIgnored(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	base := f.git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(f.repo, "README.md"), []byte(provenanceLedgerHead+"| OQ-1 | **Owner ruling:** yes. | |\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.commit()
	if code, out, errOut := f.check("provenance", base, ""); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

const provenanceQuestionDoc = "# Fixture\n\n## 2. Questions\n\n" +
	"1. **OQ-A: First?**\n\n   <!-- vantage: question id=OQ-A leaning=\"A\" -->\n\n   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n" +
	"2. **OQ-B: Second?**\n\n   <!-- vantage: question id=OQ-B leaning=\"A\" -->\n\n   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n"

func TestProvenanceCheckQuestionClosure(t *testing.T) {
	t.Parallel()
	ledger := func(rows string) string {
		return "\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n" + rows
	}
	removeA := strings.Replace(provenanceQuestionDoc, "1. **OQ-A: First?**\n\n   <!-- vantage: question id=OQ-A leaning=\"A\" -->\n\n   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n", "", 1)
	answeredInline := func(answer string) string {
		return strings.Replace(provenanceQuestionDoc, "   **Answer:**\n\n   > _(empty — fill in when decided)_\n\n2.", "   **Answer:**\n\n   > "+answer+"\n\n2.", 1)
	}
	for _, tc := range []struct {
		name string
		head string
		rc   int
	}{
		{"removed, quoted and dated row", removeA + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 0},
		{"removed, no row", removeA + ledger(""), 1},
		{"removed, row without date", removeA + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | |\n"), 1},
		{"removed, withdrawn row", removeA + ledger("| OQ-A | Withdrawn: no longer asked. | 2026-11-20 |\n"), 0},
		{"removed, superseded row", removeA + ledger("| OQ-A | Superseded by D-9. | |\n"), 0},
		{"removed, withdrawn but claims owner ruling", removeA + ledger("| OQ-A | Owner ruling, withdrawn. | |\n"), 1},
		{"removed, other id's row does not count", removeA + ledger("| OQ-AB | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 1},
		{"answered inline, quoted and dated", answeredInline("2026-11-20: \"A, go ahead.\""), 0},
		{"answered inline, unquoted", answeredInline("A."), 1},
		{"answered inline, ledger row rescues", answeredInline("A.") + ledger("| OQ-A | Owner ruling: *\"Yes.\"* | 2026-11-20 |\n"), 0},
		{"unchanged questions", provenanceQuestionDoc + "\nExtra line.\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newChangeFixture(t, true)
			f.provenanceDoc(provenanceQuestionDoc)
			base := f.git("rev-parse", "HEAD")
			f.provenanceDoc(tc.head)
			code, out, errOut := f.check("provenance", base, "")
			if code != tc.rc {
				t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
			}
			if tc.rc == 1 && !(strings.Contains(out, "docs/tillr/fixture.md") && strings.Contains(out, "OQ-A")) {
				t.Fatalf("finding lacks path and id: %s", out)
			}
		})
	}
}

func TestProvenanceCheckFencedDirectiveIsASpecimen(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	spec := "# Fixture\n\n```\n<!-- vantage: question id=OQ-S leaning=\"A\" -->\n```\n"
	f.provenanceDoc(spec)
	base := f.git("rev-parse", "HEAD")
	f.provenanceDoc("# Fixture\n")
	if code, out, errOut := f.check("provenance", base, ""); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestProvenanceCheckDesignerDecisionsDisclosed(t *testing.T) {
	t.Parallel()
	ledger := "\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n| D-1 | Designer's decision: x. | 2026-11-20 |\n| D-2 | Designer decision: y. | 2026-11-20 |\n"
	for _, tc := range []struct {
		name string
		doc  string
		rc   int
	}{
		{"none undisclosed", "# Fixture\n\n**Needs your ruling:** None.\n" + ledger, 1},
		{"nothing undisclosed", "# Fixture\n\n**Needs your ruling:** Nothing.\n" + ledger, 1},
		{"no open questions", "# Fixture\n\n**Needs your ruling:** No open questions.\n" + ledger, 1},
		{"none disclosed with count", "# Fixture\n\n**Needs your ruling:** None; the document holds 2 designer's decisions.\n" + ledger, 0},
		{"none disclosed with ids", "# Fixture\n\n**Needs your ruling:** None; D-1 and D-2 are designer decisions.\n" + ledger, 0},
		{"none disclosed without count", "# Fixture\n\n**Needs your ruling:** None; some designer's decisions.\n" + ledger, 1},
		{"open question listed", "# Fixture\n\n**Needs your ruling:** OQ-1.\n" + ledger, 0},
		{"fenced specimen", "# Fixture\n\n```\n**Needs your ruling:** None.\n```\n" + ledger, 0},
		{"ruling heading", "# Ruling on the thing\n" + ledger, 1},
		{"ruling title", "---\ntitle: \"Rulings for the thing\"\n---\n\n# Fixture\n" + ledger, 1},
		{"neutral title", "---\ntitle: \"Decisions for the thing\"\n---\n\n# Fixture\n" + ledger, 0},
		{"no designer rows", "# Fixture\n\n**Needs your ruling:** None.\n\n## Decision Ledger\n\n| ID | Ruling |\n| :--- | :--- |\n| D-1 | Done. |\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newChangeFixture(t, true)
			base := f.git("rev-parse", "HEAD")
			f.provenanceDoc(tc.doc)
			code, out, errOut := f.check("provenance", base, "")
			if code != tc.rc {
				t.Fatalf("code=%d want %d out=%s err=%s", code, tc.rc, out, errOut)
			}
			if tc.rc == 1 && !strings.Contains(out, "docs/tillr/fixture.md:") {
				t.Fatalf("finding lacks path:line: %s", out)
			}
		})
	}
}

func TestProvenanceCheckPreExistingNeedsLineIsNotJudged(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	ledger := "\n## Decision Ledger\n\n| ID | Ruling |\n| :--- | :--- |\n| D-1 | Designer's decision: x. |\n"
	f.provenanceDoc("# Fixture\n\n**Needs your ruling:** None.\n" + ledger)
	base := f.git("rev-parse", "HEAD")
	f.provenanceDoc("# Fixture\n\n**Needs your ruling:** None.\n" + ledger + "\nTrailing prose.\n")
	if code, out, errOut := f.check("provenance", base, ""); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestProvenanceCheckMultipleDocsAndBoundaries(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	writeDoc := func(rel, text string) {
		t.Helper()
		p := filepath.Join(f.repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	baseDoc := "# Base\n\n## 2. Questions\n\n1. **OQ-1: First?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n\n   > _(empty)_\n\n## Decision Ledger\n\n| ID | Ruling | Date |\n| :--- | :--- | :--- |\n| OQ-10 | **Owner ruling:** \"other\" | 2026-01-01 |\n"
	writeDoc("docs/tillr/base.md", baseDoc)
	base := f.commit()

	// OQ-1 is closed in base.md; only OQ-10 is in the ledger, so boundary matching must reject OQ-1.
	closedBaseDoc := strings.Replace(baseDoc, "> _(empty)_", "> answered without quote", 1)
	writeDoc("docs/tillr/base.md", closedBaseDoc)
	// Also add a new doc and a doc with spaces in its path, both valid.
	writeDoc("docs/tillr/new doc.md", provenanceLedgerHead+"| D-1 | **Owner ruling:** \"yes\" | 2026-01-02 |\n")
	writeDoc("docs/tillr/another.md", provenanceLedgerHead+"| D-2 | Designer's decision: ok. | 2026-01-02 |\n")
	f.commit()
	code, out, errOut := f.check("provenance", base, "")
	if code != 1 || !strings.Contains(out, "docs/tillr/base.md: OQ-1:") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestDocumentsProseHoldInDecidedDocs(t *testing.T) {
	t.Parallel()
	const remedy = "convert the proposal to a question directive and set stage: DESIGN"
	const docPath = "docs/design/sample.md"
	cases := []struct {
		name string
		body string
		want int
	}{
		{
			name: "decided needs ruling non-none fails",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n**Needs your ruling:** OQ-1.\n",
			want: 1,
		},
		{
			name: "decided ledger for the owner to rule on fails",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n## Decision Ledger\n\n| ID | Ruling |\n| :--- | :--- |\n| D-1 | Proposal for the owner to rule on. |\n",
			want: 1,
		},
		{
			name: "decided answered directive still fails prose hold",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n**Needs your ruling:** OQ-1.\n\n1. **OQ-1: Pick?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:** A.\n",
			want: 1,
		},
		{
			name: "decided needs ruling none passes",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n**Needs your ruling:** None in this document.\n",
			want: 0,
		},
		{
			name: "decided with unanswered question directive passes prose hold",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n**Needs your ruling:** OQ-1.\n\n1. **OQ-1: Pick?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:** _(empty until ruled)_\n",
			want: 0,
		},
		{
			name: "decided fenced specimen passes",
			body: "---\ntitle: \"Sample\"\nstatus: accepted\nstage: DECIDED\n---\n\n# Sample\n\n```markdown\n**Needs your ruling:** OQ-1.\n```\n",
			want: 0,
		},
		{
			name: "design stage passes",
			body: "---\ntitle: \"Sample\"\nstatus: in-review\nstage: DESIGN\n---\n\n# Sample\n\n**Needs your ruling:** OQ-1.\n",
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newChangeFixture(t, true)
			base := f.git("rev-parse", "HEAD")
			writeFixtureFile(t, f.repo, docPath, tc.body)
			f.git("add", docPath)
			f.git("commit", "-m", "add doc")
			code, out, errOut := f.check("documents", base, "")
			if code != tc.want {
				t.Fatalf("code=%d want %d out=%s err=%s", code, tc.want, out, errOut)
			}
			if tc.want == 1 {
				if !strings.Contains(out, docPath+":") || !strings.Contains(out, remedy) {
					t.Fatalf("finding %q missing path:line or remedy %q", out, remedy)
				}
			}
		})
	}
}

func TestReadStoredResultMalformedEmitsDiagnosticLine(t *testing.T) {
	store := t.TempDir()
	key := "doc-key"
	if err := os.WriteFile(filepath.Join(store, key+".pass.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	got := readStoredResult(store, key, "pass", "")
	_ = w.Close()
	os.Stderr = origStderr
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()

	if got != nil {
		t.Fatalf("readStoredResult = %+v, want nil", got)
	}
	if !strings.Contains(buf.String(), "malformed") || !strings.Contains(buf.String(), "judging again") {
		t.Fatalf("stderr = %q, want malformed stored result diagnostic and judging again", buf.String())
	}
}

func TestChangeFixtureTemplateDisablesBackgroundMaintenance(t *testing.T) {
	t.Parallel()
	root, id := loadTestContext(t)
	tmplDir, _, err := getChangeFixtureTemplate(root, id[0])
	if err != nil {
		t.Fatalf("getChangeFixtureTemplate: %v", err)
	}
	for _, want := range []struct {
		key  string
		want string
	}{
		{"maintenance.auto", "false"},
		{"maintenance.autoDetach", "false"},
		{"gc.auto", "0"},
		{"gc.autoDetach", "false"},
	} {
		cmd := exec.Command("git", "-C", tmplDir, "config", "--local", "--get", want.key)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git config --local --get %s failed: %v (%s)", want.key, err, out)
		}
		if got := strings.TrimSpace(string(out)); got != want.want {
			t.Fatalf("%s = %q, want %q", want.key, got, want.want)
		}
	}
	if _, err := os.Stat(filepath.Join(tmplDir, ".git", "objects", "maintenance.lock")); !os.IsNotExist(err) {
		t.Fatalf("template repo has unexpected maintenance.lock state: %v", err)
	}
	dst := t.TempDir()
	if err := copyDirRecursive(tmplDir, dst); err != nil {
		t.Fatalf("copyDirRecursive: %v", err)
	}
}

func TestDocumentsRunChangeCheckAncestorAndValidation(t *testing.T) {
	f := newChangeFixture(t, false)
	base := f.git("rev-parse", "HEAD")
	writeFixtureFile(t, f.repo, "code.txt", "hello\n")
	head := f.commit()

	var judgeErr error
	failJudge := func(err error) int {
		judgeErr = err
		return 4
	}

	// Validation errors.
	if code := runDocumentsChangeCheck(f.repo, "", head, failJudge); code != 4 || judgeErr == nil {
		t.Fatalf("empty base: code=%d err=%v", code, judgeErr)
	}
	if code := runDocumentsChangeCheck(f.repo, base, "", failJudge); code != 4 || judgeErr == nil {
		t.Fatalf("empty head: code=%d err=%v", code, judgeErr)
	}
	if code := runDocumentsChangeCheck(f.repo, "-bad", head, failJudge); code != 4 || judgeErr == nil {
		t.Fatalf("dash base: code=%d err=%v", code, judgeErr)
	}

	// Valid ancestor range with non-doc diff passes.
	judgeErr = nil
	t.Setenv("TILLR_REPO_GATE_DOC_ANCESTOR", "")
	if code := runDocumentsChangeCheck(f.repo, base, head, failJudge); code != 0 || judgeErr != nil {
		t.Fatalf("valid non-doc range: code=%d err=%v", code, judgeErr)
	}

	// Non-ancestor range fails when env var is unset or mismatched.
	judgeErr = nil
	if code := runDocumentsChangeCheck(f.repo, head, base, failJudge); code != 4 || judgeErr == nil || !strings.Contains(judgeErr.Error(), "not an ancestor") {
		t.Fatalf("non-ancestor without env: code=%d err=%v", code, judgeErr)
	}
	judgeErr = nil
	t.Setenv("TILLR_REPO_GATE_DOC_ANCESTOR", base+":"+head)
	if code := runDocumentsChangeCheck(f.repo, head, base, failJudge); code != 4 || judgeErr == nil || !strings.Contains(judgeErr.Error(), "not an ancestor") {
		t.Fatalf("non-ancestor with mismatched env: code=%d err=%v", code, judgeErr)
	}

	// Matching TILLR_REPO_GATE_DOC_ANCESTOR skips the redundant merge-base check.
	judgeErr = nil
	t.Setenv("TILLR_REPO_GATE_DOC_ANCESTOR", head+":"+base)
	if code := runDocumentsChangeCheck(f.repo, head, base, failJudge); code != 0 || judgeErr != nil {
		t.Fatalf("matching TILLR_REPO_GATE_DOC_ANCESTOR should skip merge-base: code=%d err=%v", code, judgeErr)
	}
}
