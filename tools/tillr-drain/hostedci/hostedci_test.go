package hostedci

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestKindsMatchWatcher pins this package's copies of the watcher's event kinds.
func TestKindsMatchWatcher(t *testing.T) {
	if eventCIRun != ciwatch.EventCIRun || eventCIProbeError != ciwatch.EventCIProbeError || eventCIProbeOK != ciwatch.EventCIProbeOK {
		t.Fatalf("hostedci kinds drifted from ciwatch: %q %q %q", eventCIRun, eventCIProbeError, eventCIProbeOK)
	}
}

func TestReadCountsCommitsPublishedAfterTheLatestRun(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "one")
	first := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "two")
	git("commit", "-q", "--allow-empty", "-m", "three")
	git("update-ref", "refs/tillr/published/origin/main", "HEAD")
	toml := "[[ci.target]]\nname = \"trunk\"\npublished_ref = \"refs/tillr/published/origin/main\"\ncommand = [\"true\"]\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	read := func() Target {
		t.Helper()
		var got []Target
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			got, err = Read(ctx, r, root)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("want one target, got %+v", got)
		}
		return got[0]
	}
	if got := read(); !got.Configured || got.Conclusion != "" || got.InFlight == nil || *got.InFlight != 1 {
		t.Fatalf("a configured target with no run counts its tip as in flight: %+v", got)
	}
	body, _ := json.Marshal(map[string]any{"target": "trunk", "conclusion": "success", "commit_sha": first, "workflow": "ci"})
	target := "trunk"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: eventCIRun, ObjectType: "ci-target", ObjectID: &target, Payload: body, At: time.Now()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Conclusion != "success" || got.InFlight == nil || *got.InFlight != 2 {
		t.Fatalf("two commits follow the latest recorded run: %+v", got)
	}
	s.Close()
}
