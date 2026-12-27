package siblings

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func put(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func pathHas(path string) func(string) (string, error) {
	return func(name string) (string, error) {
		if path == "" {
			return "", errors.New("not on PATH")
		}
		return path, nil
	}
}

func TestSiblingBeatsPATH(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	want := put(t, filepath.Join(dir, "tillr-drain"), "d")
	got, err := Resolve("", self, "tillr-drain", pathHas("/usr/bin/tillr-drain"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestExplicitWinsAndBareDefaultDoesNot(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	put(t, filepath.Join(dir, "tillr-drain"), "d")
	got, _ := Resolve("/opt/x/drain", self, "tillr-drain", pathHas(""))
	if got != "/opt/x/drain" {
		t.Fatalf("explicit path: got %q", got)
	}
	got, _ = Resolve("tillr-drain", self, "tillr-drain", pathHas("/p"))
	if got != filepath.Join(dir, "tillr-drain") {
		t.Fatalf("bare default should not count as an override: got %q", got)
	}
	got, _ = Resolve("other", self, "tillr-drain", pathHas("/p/other"))
	if got != "/p/other" {
		t.Fatalf("bare override looked up on PATH: got %q", got)
	}
}

func TestSymlinkedExecutableResolvesBesideTheRealFile(t *testing.T) {
	dir := t.TempDir()
	real := put(t, filepath.Join(dir, "bundle", "tillr"), "self")
	want := put(t, filepath.Join(dir, "bundle", "tillr-loop"), "l")
	link := filepath.Join(dir, "bin", "tillr")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve("", link, "tillr-loop", pathHas("/p"))
	if err != nil {
		t.Fatal(err)
	}
	if gotReal, _ := filepath.EvalSymlinks(got); gotReal != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBackupExecutableResolvesStableDrain(t *testing.T) {
	dir := t.TempDir()
	backup := filepath.Join(dir, ".tillr-drain.backup-1528997652")
	want := put(t, filepath.Join(dir, "tillr-drain"), "stable")
	got, err := ResolveExecutable(backup, "tillr-drain", pathHas("/p/tillr-drain"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want stable %q", got, err, want)
	}

	got, err = ResolveExecutable(backup+" (deleted)", "tillr-drain", pathHas("/p/tillr-drain"))
	if err != nil || got != want {
		t.Fatalf("deleted: got %q, %v; want stable %q", got, err, want)
	}
}

func TestDeletedSuffixIsStripped(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "tillr")
	want := put(t, filepath.Join(dir, "tillr-gate"), "g")
	got, err := Resolve("", self+" (deleted)", "tillr-gate", pathHas("/p"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestStagedSchemaRollCompanionBeatsLiveSibling(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-drain"), "image-one")
	put(t, filepath.Join(dir, "tillr-loop"), "live")
	d, err := fileDigest(self)
	if err != nil {
		t.Fatal(err)
	}
	staged := put(t, filepath.Join(dir, SchemaStage+d, "tillr-loop"), "staged")
	got, err := Resolve("", self, "tillr-loop", pathHas("/p"))
	if err != nil || got != staged {
		t.Fatalf("got %q, %v; want staged %q", got, err, staged)
	}
	// A staged directory for another digest is not this image's.
	other := t.TempDir()
	self2 := put(t, filepath.Join(other, "tillr-drain"), "image-two")
	live2 := put(t, filepath.Join(other, "tillr-loop"), "live")
	put(t, filepath.Join(other, SchemaStage+hex64, "tillr-loop"), "staged")
	got, _ = Resolve("", self2, "tillr-loop", pathHas("/p"))
	if got != live2 {
		t.Fatalf("got %q, want live %q", got, live2)
	}
}

func TestLazyPackSiblingBeforePATH(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-view-"+hex64), "v")
	want := put(t, filepath.Join(dir, "tillr-drain-"+hex64), "d")
	got, err := Resolve("", self, "tillr-drain", pathHas("/p"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	// Not compiled yet: PATH answers, and it is not a partial bundle.
	os.Remove(want)
	got, err = Resolve("", self, "tillr-drain", pathHas("/p/tillr-drain"))
	if err != nil || got != "/p/tillr-drain" {
		t.Fatalf("got %q, %v; want PATH", got, err)
	}
}

func TestRealExecutableCopiesResolveBesideSelfNotPATH(t *testing.T) {
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	self := filepath.Join(bundle, "tillr")
	want := filepath.Join(bundle, "tillr-drain")
	for _, path := range []string{self, want} {
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pathDir := t.TempDir()
	pathCopy := filepath.Join(pathDir, "tillr-drain")
	if err := os.WriteFile(pathCopy, body, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	got, err := Resolve("", self, "tillr-drain", exec.LookPath)
	if err != nil || got != want {
		t.Fatalf("real sibling: got %q, %v; want %q", got, err, want)
	}

	partial := t.TempDir()
	partialSelf := filepath.Join(partial, "tillr")
	other := filepath.Join(partial, "tillr-run")
	for _, path := range []string{partialSelf, other} {
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Resolve("", partialSelf, "tillr-drain", exec.LookPath); err == nil {
		t.Fatal("real partial bundle unexpectedly fell through to PATH")
	}
}

func TestPartialBundleIsRefused(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	put(t, filepath.Join(dir, "tillr-run"), "r")
	_, err := Resolve("", self, "tillr-drain", pathHas("/p/tillr-drain"))
	var se *Error
	if !errors.As(err, &se) || se.Code != record.ExitExternal {
		t.Fatalf("want ExitExternal *Error, got %v", err)
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "tillr-drain")) {
		t.Fatalf("error does not name the missing path: %v", err)
	}
}

func TestLoneBinaryFallsBackToPATH(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"tillr", "tillr-loop", "tillr.test", "loop.test"} {
		self := put(t, filepath.Join(t.TempDir(), name), "self")
		got, err := Resolve("", self, "tillr-drain", pathHas("/p/d"))
		if err != nil || got != "/p/d" {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}
	// A *.test binary beside tillr programs is still not a bundle member.
	put(t, filepath.Join(dir, "tillr-run"), "r")
	self := put(t, filepath.Join(dir, "loop.test"), "t")
	if got, err := Resolve("", self, "tillr-drain", pathHas("/p/d")); err != nil || got != "/p/d" {
		t.Fatalf("test binary: got %q, %v", got, err)
	}
	if got, err := Resolve("", "", "tillr-drain", pathHas("/p/d")); err != nil || got != "/p/d" {
		t.Fatalf("no executable: got %q, %v", got, err)
	}
}

func TestCurrentPackSiblingBeforePATH(t *testing.T) {
	dir := t.TempDir()
	const hash = "0123456789abcdef"
	self := put(t, filepath.Join(dir, "current-tillr-drain-"+hash), "d")
	want := put(t, filepath.Join(dir, "current-tillr-run-"+hash), "r")
	got, err := Resolve("", self, "tillr-run", pathHas("/p/tillr-run"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestResolveSkipsSelfDigestWithoutStagedSchemaRoll(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-drain"), "self")
	want := put(t, filepath.Join(dir, "tillr-run"), "run")

	before := fileDigestCalls.Load()
	got, err := Resolve("", self, "tillr-run", pathHas("/p/tillr-run"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	if calls := fileDigestCalls.Load() - before; calls != 0 {
		t.Fatalf("Resolve hashed self %d times without any staged schema-roll dir", calls)
	}

	// A staged directory for a different target still must not hash self.
	put(t, filepath.Join(dir, SchemaStage+hex64, "tillr-gate"), "gate")
	before = fileDigestCalls.Load()
	got, err = Resolve("", self, "tillr-run", pathHas("/p/tillr-run"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	if calls := fileDigestCalls.Load() - before; calls != 0 {
		t.Fatalf("Resolve hashed self %d times when staged dir lacked target", calls)
	}
}

func TestResolveCachesSelfDigestByStatAndInvalidatesOnChange(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-drain"), "image-one")
	d1, err := fileDigest(self)
	if err != nil {
		t.Fatal(err)
	}
	stagedRun := put(t, filepath.Join(dir, SchemaStage+d1, "tillr-run"), "staged-run")
	stagedItem := put(t, filepath.Join(dir, SchemaStage+d1, "tillr-item"), "staged-item")

	// Clear cache entry from fileDigest? No, fileDigest() doesn't populate digestCache,
	// so the first Resolve below will populate it.
	before := fileDigestCalls.Load()
	got, err := Resolve("", self, "tillr-run", pathHas("/p"))
	if err != nil || got != stagedRun {
		t.Fatalf("first resolve: got %q, %v; want %q", got, err, stagedRun)
	}
	if calls := fileDigestCalls.Load() - before; calls != 1 {
		t.Fatalf("first resolve hashed self %d times, want 1", calls)
	}

	before = fileDigestCalls.Load()
	got, err = Resolve("", self, "tillr-item", pathHas("/p"))
	if err != nil || got != stagedItem {
		t.Fatalf("second resolve: got %q, %v; want %q", got, err, stagedItem)
	}
	if calls := fileDigestCalls.Load() - before; calls != 0 {
		t.Fatalf("second resolve re-hashed unchanged self %d times, want 0", calls)
	}

	// Replace self on disk with new content/size: cache must invalidate and re-hash.
	put(t, self, "image-two-longer")
	d2, err := fileDigest(self)
	if err != nil {
		t.Fatal(err)
	}
	stagedRun2 := put(t, filepath.Join(dir, SchemaStage+d2, "tillr-run"), "staged-run-2")

	before = fileDigestCalls.Load()
	got, err = Resolve("", self, "tillr-run", pathHas("/p"))
	if err != nil || got != stagedRun2 {
		t.Fatalf("updated self resolve: got %q, %v; want %q", got, err, stagedRun2)
	}
	if calls := fileDigestCalls.Load() - before; calls != 1 {
		t.Fatalf("updated self resolve hashed %d times, want 1", calls)
	}
}

func TestSelfDigestDeletedMemoizes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tillr-drain")
	first := selfDigest(path, true)
	if first == "" {
		t.Skip("/proc/self/exe not readable in this environment")
	}
	before := fileDigestCalls.Load()
	second := selfDigest(path, true)
	if second != first {
		t.Fatalf("deleted selfDigest changed: %q vs %q", first, second)
	}
	if calls := fileDigestCalls.Load() - before; calls != 0 {
		t.Fatalf("deleted selfDigest re-hashed /proc/self/exe %d times", calls)
	}
}
