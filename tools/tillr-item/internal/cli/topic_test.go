package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// topicStore creates an empty store and a repository root with intake configured for the topic CLI faces.
func topicStore(t *testing.T) (dbPath, root string) {
	t.Helper()
	dir := t.TempDir()
	dbPath = filepath.Join(dir, "state.db")
	root = filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	config := "[intake]\ndir = 'docs/ideas'\npaths = ['docs/design/']\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath, root
}

func readTopicsOf(t *testing.T, dbPath, id string) []string {
	t.Helper()
	s, err := store.OpenRead(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var topics []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(r, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return topics
}

func payloadItemID(t *testing.T, out []byte) string {
	t.Helper()
	var env struct {
		Payload struct {
			ItemID string `json:"item_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v\n%s", err, out)
	}
	return env.Payload.ItemID
}

func TestTopicRequestStoresSortedTags(t *testing.T) {
	dbPath, root := topicStore(t)
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Tagged request", "--topic", "zeta", "--topic", "alpha", "--topic", "zeta", "--now", "2026-11-18T10:01:00Z"},
		"A request tagged from the command line.\n",
		map[string]string{"TILLR_ITEM_ID": ""},
		false,
	)
	if code != 0 {
		t.Fatalf("request exit=%d out=%s", code, out)
	}
	if got, want := readTopicsOf(t, dbPath, payloadItemID(t, out)), []string{"alpha", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored topics %v, want %v", got, want)
	}
}

func TestTopicRequestRefusesBadTagAtTheParsedClock(t *testing.T) {
	dbPath, root := topicStore(t)
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Bad tag", "--topic", "has space", "--now", "2026-11-18T10:02:00Z"},
		"A request with a spaced topic.\n",
		map[string]string{"TILLR_ITEM_ID": ""},
		false,
	)
	if code == 0 {
		t.Fatalf("request with a spaced topic exited 0: %s", out)
	}
	if !strings.Contains(string(out), "2026-11-18T10:02:00Z") {
		t.Fatalf("rejection does not carry the parsed --now: %s", out)
	}
}

func TestTopicIdeaStoresSortedTags(t *testing.T) {
	dbPath, root := topicStore(t)
	code, out := RunInProcessWithIO(
		[]string{"idea", "--store", dbPath, "--root", root, "--to", "last", "--topic", "beta", "--topic", "alpha", "--now", "2026-11-18T10:03:00Z"},
		"An idea tagged from the command line.\n",
		nil,
		false,
	)
	if code != 0 {
		t.Fatalf("idea exit=%d out=%s", code, out)
	}
	if got, want := readTopicsOf(t, dbPath, payloadItemID(t, out)), []string{"alpha", "beta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("idea topics %v, want %v", got, want)
	}
}

func TestTopicIdeaWithoutTagsStoresNone(t *testing.T) {
	dbPath, root := topicStore(t)
	code, out := RunInProcessWithIO(
		[]string{"idea", "--store", dbPath, "--root", root, "--to", "last", "--now", "2026-11-18T10:04:00Z"},
		"An idea without topics.\n",
		nil,
		false,
	)
	if code != 0 {
		t.Fatalf("idea exit=%d out=%s", code, out)
	}
	if got := readTopicsOf(t, dbPath, payloadItemID(t, out)); got != nil {
		t.Fatalf("untagged idea stored topics %v", got)
	}
}

func TestTopicIdeaRefusesBadTagAtTheParsedClock(t *testing.T) {
	dbPath, root := topicStore(t)
	code, out := RunInProcessWithIO(
		[]string{"idea", "--store", dbPath, "--root", root, "--to", "last", "--topic", "has space", "--now", "2026-11-18T10:05:00Z"},
		"An idea with a spaced topic.\n",
		nil,
		false,
	)
	if code == 0 {
		t.Fatalf("idea with a spaced topic exited 0: %s", out)
	}
	if !strings.Contains(string(out), "2026-11-18T10:05:00Z") {
		t.Fatalf("rejection does not carry the parsed --now: %s", out)
	}
}
