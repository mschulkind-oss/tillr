package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// The 2026-11-28 settle-failed faults: the loop's document sync, the verdict program and the
// landed-state write are three children that each take the store's write lock, and SQLite's
// busy wait is no queue. The loop orders them, so a child starts only after the previous one
// has exited. Each fake child here records when it enters and leaves; started together, no
// child may enter while another is inside.
func TestTheLoopsStoreWritingChildrenNeverRunAtTheSameTime(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	child := func(name, tail string) string {
		path := filepath.Join(dir, name)
		body := "#!/bin/sh\n" +
			"echo enter " + name + " >> '" + log + "'\n" +
			"sleep 0.3\n" +
			"echo exit " + name + " >> '" + log + "'\n" + tail
		if err := writeForkSafe(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// One item binary answers both `sync` and `state`, and says which it ran.
	itemBin := filepath.Join(dir, "item")
	itemBody := "#!/bin/sh\n" +
		"name=$1\n" +
		"echo enter $name >> '" + log + "'\n" +
		"sleep 0.3\n" +
		"echo exit $name >> '" + log + "'\n" +
		"[ \"$1\" = sync ] && printf '{\"kind\":\"item.sync\",\"payload\":{}}\\n'\n" +
		"exit 0\n"
	if err := writeForkSafe(itemBin, []byte(itemBody), 0o755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{
		Root: dir, Store: filepath.Join(dir, "store.db"), ItemBin: itemBin,
		VerdictProgram: child("verdict", "exit 0\n"),
		Now:            time.Now,
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	run := func(f func() error) {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- f() }()
	}
	run(func() error { _, err := steps.Sync(ctx); return err })
	run(func() error { return steps.Verdict(ctx, Candidate{ItemID: "item-a"}, VerdictPassed) })
	run(func() error { return steps.ItemState(ctx, "item-a", "run-a", StateLanded) })
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	events := strings.Fields(strings.ReplaceAll(string(raw), "\n", " "))
	if len(events) != 12 { // three children, each an "enter <name>" and an "exit <name>"
		t.Fatalf("want three children, each entering and leaving, got: %v", events)
	}
	var open string
	for i := 0; i < len(events); i += 2 {
		kind, name := events[i], events[i+1]
		switch kind {
		case "enter":
			if open != "" {
				t.Fatalf("%s entered while %s was inside: %v", name, open, events)
			}
			open = name
		case "exit":
			if open != name {
				t.Fatalf("%s left while %q was inside: %v", name, open, events)
			}
			open = ""
		}
	}
}

// A landed design that carries a companion plan is followed by a document sync that files
// several items, and the landing's own result is recorded while that sync runs. With the real
// item binary, the sync is started first and the landed-state write is made while it is
// inside the store: the item is settled and neither step reports a fault.
func TestALandedDesignIsSettledWhileItsCompanionPlanIsFiledBySync(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state = 'done' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		var seq int64
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events`).Scan(&seq); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('landing-a','item-a','run-a','fixture','landed','b','h','x','y',?)`, seq)
		return err
	})
	bin := buildTillrItemForTest(t)

	started := filepath.Join(t.TempDir(), "sync-started")
	wrapper := filepath.Join(t.TempDir(), "item")
	body := "#!/bin/sh\n[ \"$1\" = sync ] && touch '" + started + "'\nexec '" + bin + "' \"$@\"\n"
	if err := writeForkSafe(wrapper, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	const filed = 8
	var plan strings.Builder
	plan.WriteString("# Companion plan\n\n")
	for i := range filed {
		id := fmt.Sprintf("item-plan-task-%02d", i)
		fmt.Fprintf(&plan, "### %s\n<!-- tillr: item id=\"%s\" paths=\"tools/thing/\" -->\n- **c1:** works\n\n", id, id)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design-plan.md"), plan.String())
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "companion plan")

	now := time.Now()
	steps := &ProcessSteps{Root: f.root, Store: f.storePath, ItemBin: wrapper, Now: func() time.Time { return now }}
	ctx := context.Background()
	synced := make(chan error, 1)
	var outcome SyncOutcome
	go func() {
		var err error
		outcome, err = steps.Sync(ctx)
		synced <- err
	}()
	waitUntil(t, func() bool { _, err := os.Stat(started); return err == nil })
	if err := steps.ItemState(ctx, "item-a", "run-a", StateLanded); err != nil {
		t.Fatalf("the landed design was not settled: %v", err)
	}
	if err := <-synced; err != nil {
		t.Fatalf("the sync faulted: %v", err)
	}
	if outcome.Created != filed {
		t.Fatalf("the sync filed %d items, want %d: %+v", outcome.Created, filed, outcome)
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != StateLanded {
		t.Fatalf("the landed item is %q, want %q", got, StateLanded)
	}
}
