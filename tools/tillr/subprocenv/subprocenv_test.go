package subprocenv

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func envOf(t *testing.T, env []string, key string) (string, int) {
	t.Helper()
	val, n := "", 0
	for _, kv := range env {
		if k, v, ok := splitKV(kv); ok && k == key {
			val = v
			n++
		}
	}
	return val, n
}

func TestZeroValueIsFailClosed(t *testing.T) {
	t.Setenv("SUBPROCENV_LEAK_CANARY", "leaked")
	if got := (SubprocessEnvSpec{}).Build(); len(got) != 0 {
		t.Fatalf("zero value leaked ambient env: %v", got)
	}
}

func TestNonNilEmptyBaseStaysEmpty(t *testing.T) {
	t.Setenv("SUBPROCENV_LEAK_CANARY", "leaked")
	if got := FromBase([]string{}).Build(); len(got) != 0 {
		t.Fatalf("empty base fell back to host env: %v", got)
	}
	if got := (SubprocessEnvSpec{Base: []string{}}).Build(); len(got) != 0 {
		t.Fatalf("zero mode with empty base fell back to host env: %v", got)
	}
}

func TestHermeticInheritsOnlyNamedKeys(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/h", "SECRET=x"}
	s := SubprocessEnvSpec{Mode: BaseHermetic, Base: base, InheritKeys: []string{"PATH"}}
	got := s.Build()
	if !reflect.DeepEqual(got, []string{"PATH=/usr/bin"}) {
		t.Fatalf("hermetic kept %v", got)
	}
}

func TestGitStripsRepoOverridesAndSetsCeiling(t *testing.T) {
	base := []string{"GIT_DIR=/x/.git", "GIT_WORK_TREE=/x", "GIT_INDEX_FILE=/x/idx", "PATH=/usr/bin"}
	got := Git(base, "/work").Build()
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		if _, n := envOf(t, got, k); n != 0 {
			t.Fatalf("%s survived: %v", k, got)
		}
	}
	if v, _ := envOf(t, got, "GIT_CEILING_DIRECTORIES"); v != "/work" {
		t.Fatalf("ceiling = %q", v)
	}
}

func TestToolStripsShimHooksAndShimPath(t *testing.T) {
	base := []string{
		"BASH_ENV=/rc", "TILLR_SHIM_BIN=/s/bin", "TILLR_SQLITE_TRACE=1",
		"PATH=/s/bin:/a/shims/bin:/usr/bin::/usr/local/bin",
	}
	got := Tool(base).Build()
	for _, k := range []string{"BASH_ENV", "TILLR_SHIM_BIN", "TILLR_SQLITE_TRACE"} {
		if _, n := envOf(t, got, k); n != 0 {
			t.Fatalf("%s survived: %v", k, got)
		}
	}
	path, _ := envOf(t, got, "PATH")
	if path != "/usr/bin"+":"+"/usr/local/bin" {
		t.Fatalf("PATH = %q", path)
	}
}

func TestToolPathPrependPrecedence(t *testing.T) {
	base := []string{"PATH=/usr/bin:/opt/go/bin"}
	got := Tool(base).WithPathPrepend("/opt/go/bin", "/new").Build()
	path, _ := envOf(t, got, "PATH")
	if path != "/opt/go/bin:/new:/usr/bin" && path != "/new:/opt/go/bin:/usr/bin" {
		t.Fatalf("PATH = %q", path)
	}
	if path != "/opt/go/bin:/new:/usr/bin" {
		t.Fatalf("prepend order wrong: %q", path)
	}
}

func TestWorkerIsolatedStripsIdentity(t *testing.T) {
	base := []string{"TILLR_RUN_ID=r", "TILLR_ITEM_ID=i", "BOARD_DRAIN_RUN=b", "TILLR_SHIM_LOG=l", "HOME=/h"}
	got := WorkerIsolated(base).Build()
	if !reflect.DeepEqual(got, []string{"HOME=/h"}) {
		t.Fatalf("worker env = %v", got)
	}
}

func TestSetAndMergeRawDeduplicate(t *testing.T) {
	base := []string{"A=1", "A=2", "malformed", "=bad"}
	s := FromBase(base).WithMergeRaw("A=3", "B=4", "B=5").WithSet("C", "6").WithSet("C", "7")
	got := s.Build()
	for _, k := range []string{"A", "B", "C"} {
		if _, n := envOf(t, got, k); n != 1 {
			t.Fatalf("%s appears %d times: %v", k, n, got)
		}
	}
	if v, _ := envOf(t, got, "A"); v != "3" {
		t.Fatalf("A = %q", v)
	}
	if v, _ := envOf(t, got, "C"); v != "7" {
		t.Fatalf("C = %q", v)
	}
}

func TestGitConfigExtendsAndRecoversFromMalformedCount(t *testing.T) {
	s := FromBase([]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=a", "GIT_CONFIG_VALUE_0=b"})
	s.GitConfig = [][2]string{{"c", "d"}}
	got := s.Build()
	if v, _ := envOf(t, got, "GIT_CONFIG_COUNT"); v != "2" {
		t.Fatalf("count = %q", v)
	}
	if v, _ := envOf(t, got, "GIT_CONFIG_KEY_1"); v != "c" {
		t.Fatalf("key_1 = %q", v)
	}
	bad := FromBase([]string{"GIT_CONFIG_COUNT=x"})
	bad.GitConfig = [][2]string{{"c", "d"}}
	if v, _ := envOf(t, bad.Build(), "GIT_CONFIG_COUNT"); v != "1" {
		t.Fatalf("malformed count not reset: %q", v)
	}
}

func TestEnsureTrimpathPreservesGoflags(t *testing.T) {
	s := FromBase([]string{"GOFLAGS=-mod=mod"})
	s.EnsureTrimpath = true
	got := s.Build()
	flags, _ := envOf(t, got, "GOFLAGS")
	if !strings.Contains(flags, "-mod=mod") || !strings.Contains(flags, "-trimpath") {
		t.Fatalf("GOFLAGS = %q", flags)
	}
}

func TestBuilderIsImmutable(t *testing.T) {
	base := FromBase([]string{"A=1"})
	_ = base.WithSet("B", "2").WithStrip("A").WithMergeRaw("C=3").WithPathPrepend("/p")
	if base.Set != nil || base.StripKeys != nil || base.MergeRaw != nil || base.PathPrepend != nil {
		t.Fatalf("receiver mutated: %+v", base)
	}
}

func TestApplyNilIsNoOpAndApplySetsEnv(t *testing.T) {
	FromBase([]string{"A=1"}).Apply(nil)
	cmd := exec.Command("true")
	FromBase([]string{"A=1"}).Apply(cmd)
	if !reflect.DeepEqual(cmd.Env, []string{"A=1"}) {
		t.Fatalf("cmd.Env = %v", cmd.Env)
	}
}

func TestHostProfileReadsAmbientEnvironment(t *testing.T) {
	t.Setenv("SUBPROCENV_HOST_CANARY", "ok")
	found := false
	for _, kv := range FromHost().Build() {
		if kv == "SUBPROCENV_HOST_CANARY=ok" {
			found = true
		}
	}
	if !found {
		t.Fatal("FromHost did not inherit ambient environment")
	}
}

// A spec with no PATH edits must hand PATH through unchanged: empty entries (which
// mean the current directory) and repeated directories are not the builder's to drop.
func TestPathWithoutEditsIsPassedThroughUnchanged(t *testing.T) {
	const path = "/usr/bin::/bin:/usr/bin"
	got := FromBase([]string{"PATH=" + path}).Build()
	if v, n := envOf(t, got, "PATH"); n != 1 || v != path {
		t.Fatalf("PATH = %q (entries %d), want %q unchanged", v, n, path)
	}
}

func TestToolStripsEveryShimHookAndTriageBin(t *testing.T) {
	base := []string{
		"ENV=/rc", "BASH_ENV=/rc", "TILLR_SEAT_BASH_ENV=a", "TILLR_PREV_SEAT_BASH_ENV=b",
		"TILLR_PREV_BASH_ENV=c", "TILLR_BASH_SHIM=d", "TILLR_SHIM_LOG=e", "TILLR_SHIM_X=f",
		"TILLR_SQLITE_TRACE=g", "HOME=/h",
		"PATH=/opt/shims/binary:/x/triage-bin:/s/shims/bin:/usr/bin",
	}
	got := Tool(base).Build()
	for _, k := range []string{"ENV", "BASH_ENV", "TILLR_SEAT_BASH_ENV", "TILLR_PREV_SEAT_BASH_ENV",
		"TILLR_PREV_BASH_ENV", "TILLR_BASH_SHIM", "TILLR_SHIM_LOG", "TILLR_SHIM_X", "TILLR_SQLITE_TRACE"} {
		if _, n := envOf(t, got, k); n != 0 {
			t.Fatalf("%s survived: %v", k, got)
		}
	}
	if v, _ := envOf(t, got, "HOME"); v != "/h" {
		t.Fatalf("HOME not kept: %v", got)
	}
	// /opt/shims/binary is not a shim directory; /x/triage-bin and /s/shims/bin are.
	if path, _ := envOf(t, got, "PATH"); path != "/opt/shims/binary:/usr/bin" {
		t.Fatalf("PATH = %q", path)
	}
}

func TestIsShimPathEntryIsComponentPrecise(t *testing.T) {
	for _, dir := range []string{"/s/shims/bin", "/s/shims/bin/", "/x/triage-bin", "/x/triage-bin/sub", "shims/bin"} {
		if !isShimPathEntry(dir) {
			t.Errorf("%q should be a shim entry", dir)
		}
	}
	for _, dir := range []string{"/opt/shims/binary", "/usr/bin", "/x/triage-binary", "/x/myshims/bin2"} {
		if isShimPathEntry(dir) {
			t.Errorf("%q should not be a shim entry", dir)
		}
	}
}

func TestToolPathAppendPrecedence(t *testing.T) {
	s := Tool([]string{"PATH=/usr/bin:/bin"}).WithPathPrepend("/pre")
	s.PathAppend = []string{"/bin", "/app"}
	got := s.Build()
	if path, _ := envOf(t, got, "PATH"); path != "/pre:/usr/bin:/bin:/app" {
		t.Fatalf("PATH = %q", path)
	}
}

func TestWorkerIsolatedStripsEverySensitiveWorkerKey(t *testing.T) {
	var base []string
	for _, k := range SensitiveWorkerKeys {
		base = append(base, k+"=1")
	}
	base = append(base, "BOARD_DRAIN_EXTRA=1", "HOME=/h")
	got := WorkerIsolated(base).Build()
	if !reflect.DeepEqual(got, []string{"HOME=/h"}) {
		t.Fatalf("worker env = %v", got)
	}
}

func TestScrubKeepStripPrecedence(t *testing.T) {
	base := []string{"BASH_ENV=/rc", "TILLR_SHIM_LOG=l", "TILLR_RUN_ID=r", "KEEPME=k", "DROPME=d", "OTHER=o"}
	s := FromBase(base)
	s.ScrubSensitive = true
	s.StripPrefixes = []string{"TILLR_SHIM_", "KEEPME", "DROPME"}
	s.KeepKeys = []string{"KEEPME", "TILLR_SHIM_LOG", "DROPME"}
	s.StripKeys = []string{"DROPME"}
	got := s.Build()
	if v, n := envOf(t, got, "KEEPME"); n != 1 || v != "k" {
		t.Fatalf("KeepKeys lost against StripPrefixes: %v", got)
	}
	if _, n := envOf(t, got, "TILLR_SHIM_LOG"); n != 1 {
		t.Fatalf("KeepKeys lost against ScrubSensitive: %v", got)
	}
	if _, n := envOf(t, got, "DROPME"); n != 0 {
		t.Fatalf("explicit StripKeys did not win over KeepKeys: %v", got)
	}
	if _, n := envOf(t, got, "BASH_ENV"); n != 0 {
		t.Fatalf("ScrubSensitive kept BASH_ENV: %v", got)
	}
	if _, n := envOf(t, got, "TILLR_RUN_ID"); n != 0 {
		t.Fatalf("ScrubSensitive kept TILLR_RUN_ID: %v", got)
	}
	if v, _ := envOf(t, got, "OTHER"); v != "o" {
		t.Fatalf("OTHER dropped: %v", got)
	}
}

func TestBaseSliceIsNotMutated(t *testing.T) {
	base := []string{"A=1", "B=2", "PATH=/s/shims/bin:/usr/bin", "BASH_ENV=x"}
	orig := append([]string(nil), base...)
	_ = Tool(base).WithSet("A", "9").WithMergeRaw("C=3").WithStrip("B").Build()
	_ = WorkerIsolated(base).WithPathPrepend("/p").Build()
	if !reflect.DeepEqual(base, orig) {
		t.Fatalf("Base mutated: %v", base)
	}
}
