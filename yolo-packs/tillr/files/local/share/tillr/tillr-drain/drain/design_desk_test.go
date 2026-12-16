package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func setDesignFence(t *testing.T, f refusalLoopFixture, id string, paths ...string) {
	t.Helper()
	raw, _ := json.Marshal(paths)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE items SET seat='design',allowed_paths=? WHERE item_id=?", string(raw), id)
		return err
	})
}

func setDesignFenceAndDoc(t *testing.T, f refusalLoopFixture, id, designDoc string, paths ...string) {
	t.Helper()
	raw, _ := json.Marshal(paths)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE items SET seat='design',design_doc=?,allowed_paths=? WHERE item_id=?", designDoc, string(raw), id)
		return err
	})
}

func TestDesignDeskRouting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		designDoc string
		paths     []string
		off       bool
		want      string
	}{
		{"single", "", []string{"docs/design/example.md", "tools/"}, false, "desk-example"},
		{"duplicate", "", []string{"docs/design/example.md", "docs/design/example.md"}, false, "desk-example"},
		{"two", "", []string{"docs/design/example.md", "docs/design/other.md"}, false, "lane-1"},
		{"none", "", []string{"tools/"}, false, "lane-1"},
		{"directory", "", []string{"docs/design/"}, false, "lane-1"},
		{"other dir single md", "", []string{"docs/design-other/example.md"}, true, commentDesk("docs/design-other/example.md")},
		{"off", "", []string{"docs/design/example.md"}, true, "desk-example"},
		{"mirrored design_doc with roadmap", "docs/design/example.md", []string{"docs/design/example.md", "docs/tillr/roadmap.md"}, true, "desk-example"},
		{"fenceless design_doc", "docs/design/example.md", []string{}, true, "desk-example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-write")
			l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
			if !tc.off {
				l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
			}
			if tc.designDoc != "" {
				p := filepath.Join(f.root, tc.designDoc)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, p, "# Example\n")
			}
			setDesignFenceAndDoc(t, f, "item-write", tc.designDoc, tc.paths...)
			d := mustPlan(t, l)[0].decision
			if d.Action != ActionDispatch || d.LaneID != tc.want {
				t.Fatalf("dispatch %+v; want %s", d, tc.want)
			}
			if tc.want == "lane-1" && d.DeskDocument != "" {
				t.Fatalf("pool dispatch records a document: %+v", d)
			}
		})
	}
}

func TestDeskCapacityAndDocumentWait(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	for i := 0; i < 4; i++ {
		writeForkFile(t, filepath.Join(f.root, fmt.Sprintf("docs/design/design-%d.md", i)), "# Design\n")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 0; i < 4; i++ {
			doc := fmt.Sprintf("docs/design/design-%d.md", i)
			_, err := item.TakeComments(context.Background(), tx, f.root, doc, []item.ReviewComment{{ID: fmt.Sprintf("c%d", i), Comment: "Why?"}}, time.Now())
			if err != nil {
				return err
			}
		}
		return nil
	})
	dispatched, waiting := 0, 0
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if d.ItemID == "item-other" {
			continue
		}
		if d.Action == ActionDispatch {
			dispatched++
			if d.LaneID == "lane-1" {
				t.Fatal("desk consumed pool lane")
			}
		} else if d.Reason == "waits on a desk" && d.DeferredBy != "" {
			waiting++
			var doc string
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return tx.QueryRow("SELECT design_doc FROM items WHERE item_id=?", d.ItemID).Scan(&doc)
			})
			if d.DeferredBy != doc {
				t.Fatalf("capacity mover %q; want %q", d.DeferredBy, doc)
			}
			class, _, mover := whyPresentation(d)
			if class != "waits on work" || mover != doc {
				t.Fatalf("capacity presentation %s %s", class, mover)
			}
		} else {
			t.Fatalf("unexpected decision %+v", d)
		}
	}
	// comments.max_running 3 is clamped to the one ordinary lane, so one desk runs.
	if dispatched != 1 || waiting != 3 {
		t.Fatalf("dispatches=%d waits=%d", dispatched, waiting)
	}
	// Changing the configured limit and persisting a lease exercises occupied
	// desks from another pass as well as assignments within this pass.
	first := mustPlan(t, l)
	for _, p := range first {
		if p.decision.Action == ActionDispatch {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := run.ClaimLease(context.Background(), tx, *p.decision.RunRequest, p.decision.LaneID, l.cfg.Now())
				return err
			})
			break
		}
	}
	l.cfg.Comments.MaxRunning = 1
	for _, p := range mustPlan(t, l) {
		if item.IsCommentItem(p.decision.ItemID) && p.decision.Action == ActionDispatch {
			t.Fatalf("occupied desk ignored: %+v", p.decision)
		}
	}
}

func TestDocumentDeskWait(t *testing.T) {
	// A writing run reserves the same desk for comments, including across a new planner snapshot.
	f2, l2, _ := commentFixture(t, "")
	l2.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 1}
	fixtureWrite(t, f2, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE items SET state='in-queue' WHERE item_id='item-other'")
		return err
	})
	setDesignFence(t, f2, "item-other", "docs/design/example.md")
	writer := mustPlan(t, l2)[0].decision
	fixtureWrite(t, f2, func(tx *store.Tx) error {
		_, err := run.ClaimLease(context.Background(), tx, *writer.RunRequest, writer.LaneID, l2.cfg.Now())
		return err
	})
	number := 1
	server := stubReview(t, &number)
	defer server.Close()
	id := takeFixtureComment(t, f2, server.URL)
	for _, p := range mustPlan(t, l2) {
		if p.decision.ItemID == id {
			d := p.decision
			if d.Reason != "waits on the document's desk" || d.DeferredBy != "item-other" {
				t.Fatalf("busy desk %+v", d)
			}
			class, _, mover := whyPresentation(d)
			if class != "waits on work" || mover != "item-other" {
				t.Fatalf("presentation %s %s", class, mover)
			}
		}
	}
}

// A desk takes an ordinary_lanes slot rather than leaving the pool free: with one ordinary
// lane, the desk runs and the build item waits for the pool.
func TestDesignDeskSharesOrdinaryPool(t *testing.T) {
	f, l := passFixture(t, "item-write", "item-build")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	setDesignFence(t, f, "item-write", "docs/design/example.md")
	seen := map[string]Decision{}
	for _, p := range mustPlan(t, l) {
		seen[p.decision.ItemID] = p.decision
	}
	dispatched := 0
	for _, d := range seen {
		if d.Action == ActionDispatch {
			dispatched++
		}
	}
	if dispatched != 1 {
		t.Fatalf("dispatched %d items on one ordinary lane beside a desk, want 1: %+v", dispatched, seen)
	}
}

func TestTwoDesignWritersWaitOnSameDeskInOnePass(t *testing.T) {
	f, l := passFixture(t, "item-first", "item-second")
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	for _, id := range []string{"item-first", "item-second"} {
		setDesignFence(t, f, id, "docs/design/example.md")
	}
	plans := mustPlan(t, l)
	if plans[0].decision.Action != ActionDispatch || plans[1].decision.Reason != ReasonDocumentDeskBusy || plans[1].decision.DeferredBy != plans[0].decision.ItemID {
		t.Fatalf("same-pass reservations %+v %+v", plans[0].decision, plans[1].decision)
	}
}

func TestWritingSessionAnswersFirstComment(t *testing.T) {
	f, l, steps := commentFixture(t, "")
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE items SET state='in-queue' WHERE item_id='item-other'")
		return err
	})
	setDesignFence(t, f, "item-other", "docs/design/example.md")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	if result, err := l.Run(ctx); err != nil {
		t.Fatalf("writing %+v: %v", result, err)
	}
	if len(steps.sessions) != 1 || steps.requests[0].LaneID != "desk-example" {
		t.Fatalf("writer requests %+v", steps.requests)
	}
	writingSession := steps.sessions[0]
	number := 1
	server := stubReview(t, &number)
	defer server.Close()
	id := takeFixtureComment(t, f, server.URL)
	// A new supervisor must recover the writer from the store, not local memory.
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l = f.loop(t, steps, stage)
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s\n' '{"index":{"documents":[{"path":"docs/design/example.md","stage":"DECIDED","questions":[]}]}}'`}
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), "in-place\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == id && p.decision.DesignerSessionID != writingSession {
			t.Fatalf("comment did not choose writer: %+v", p.decision)
		}
	}
	if result, err := l.Run(ctx); err != nil {
		t.Fatalf("comment %+v: %v", result, err)
	}
	if len(steps.sessions) != 2 || steps.sessions[1] != writingSession {
		t.Fatalf("staged sessions %v", steps.sessions)
	}
}

func TestCommentDesksOverflowExpressUpToMaxRunning(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "express-1"}
	l.cfg.Comments = nil
	for i := 0; i < 4; i++ {
		writeForkFile(t, filepath.Join(f.root, fmt.Sprintf("docs/design/ov-%d.md", i)), "# Design\n")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 0; i < 4; i++ {
			doc := fmt.Sprintf("docs/design/ov-%d.md", i)
			if _, err := item.TakeComments(context.Background(), tx, f.root, doc, []item.ReviewComment{{ID: fmt.Sprintf("c%d", i), Comment: "Why?"}}, time.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	dispatched := 0
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if itemIsComment(d.ItemID) && d.Action == ActionDispatch {
			dispatched++
			if strings.HasPrefix(d.LaneID, "express-") || strings.HasPrefix(d.LaneID, "lane-") {
				t.Fatalf("desk took a pool lane: %+v", d)
			}
		}
	}
	if dispatched != 3 {
		t.Fatalf("comment desks dispatched = %d, want default max_running matching ordinary_lanes (3) with the express slot borrowed", dispatched)
	}
}

// A comment desk spends the one idle express slot first, so when ordinary lanes are full
// an unrelated express item waits for express capacity instead of starting beside it.
func TestCommentDeskBorrowsIdleExpressSlotInItemWorktreeMode(t *testing.T) {
	f, l := passFixture(t, "item-comments-example-1", "item-exp", "item-ord")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	setDesignFenceAndDoc(t, f, "item-comments-example-1", "docs/design/example.md", "docs/design/example.md")
	setItemExpress(t, f, "item-exp", true)
	ordReq := run.Request{RunID: "run-item-ord-a1-n1", ItemID: "item-ord", LaneID: "item-ord", Backend: "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, ordReq, "item-ord", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, ordReq.RunID, &pendingWork{Decision: Decision{ItemID: ordReq.ItemID, LaneID: ordReq.LaneID, Action: ActionDispatch, Attempt: 1, RunRequest: &ordReq}}, at)
	})
	lanes := []string{"lane-1"}
	tick := func(limit int) map[string]Decision {
		return planDecisionByItem(t, f, Pass{
			Now:            at.Format(time.RFC3339Nano),
			AvailableLanes: &lanes,
			ItemWorktrees:  true,
			ExpressLimit:   limit,
			Build:          l.plannerBuild(),
		}, l.cfg.Policy)
	}
	got := tick(1)
	if d := got["item-comments-example-1"]; d.Action != ActionDispatch || d.LaneID != "desk-example" {
		t.Fatalf("comment desk = %+v, want dispatch on desk-example", d)
	}
	if d := got["item-exp"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
		t.Fatalf("express item = %+v, want hold/%s: the comment desk borrowed the only express slot", d, ReasonAgentLimit)
	}
	// A second express slot is still free for the express item.
	if d := tick(2)["item-exp"]; d.Action != ActionDispatch {
		t.Fatalf("express item with two slots = %+v, want dispatch", d)
	}
}

// With named lanes, a comment desk consumes the idle express-* lane for the pass.
func TestCommentDeskBorrowsIdleExpressLaneInNamedLaneMode(t *testing.T) {
	f, l := passFixture(t, "item-comments-example-1", "item-exp")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	setDesignFenceAndDoc(t, f, "item-comments-example-1", "docs/design/example.md", "docs/design/example.md")
	setItemExpress(t, f, "item-exp", true)
	lanes := []string{"lane-1", "express-1"}
	got := planDecisionByItem(t, f, Pass{
		Now:            at.Format(time.RFC3339Nano),
		AvailableLanes: &lanes,
		Build:          l.plannerBuild(),
	}, l.cfg.Policy)
	if d := got["item-comments-example-1"]; d.Action != ActionDispatch || d.LaneID != "desk-example" {
		t.Fatalf("comment desk = %+v, want dispatch on desk-example", d)
	}
	if d := got["item-exp"]; d.LaneID == "express-1" {
		t.Fatalf("express item = %+v, took express-1 that the comment desk borrowed", d)
	}
}

// Express items fill every express slot; four waiting comment documents still start
// desks up to ordinary_lanes (default comments.max_running) and take none of the express slots.
func TestCommentDesksOverflowExpressInItemWorktreeMode(t *testing.T) {
	ids := []string{"item-exp-a", "item-exp-b"}
	for i := 0; i < 4; i++ {
		ids = append(ids, fmt.Sprintf("item-comments-ov%d-1", i))
	}
	f, l := passFixture(t, ids...)
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	for i := 0; i < 4; i++ {
		doc := fmt.Sprintf("docs/design/ov%d.md", i)
		setDesignFenceAndDoc(t, f, fmt.Sprintf("item-comments-ov%d-1", i), doc, doc)
	}
	for _, id := range []string{"item-exp-a", "item-exp-b"} {
		setItemExpress(t, f, id, true)
		req := run.Request{RunID: "run-" + id + "-a1-n1", ItemID: id, LaneID: id, Backend: "fixture"}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := run.ClaimLease(context.Background(), tx, req, id, at); err != nil {
				return err
			}
			return appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: Decision{ItemID: id, LaneID: id, Action: ActionDispatch, Attempt: 1, RunRequest: &req}}, at)
		})
	}
	lanes := []string{"lane-1", "lane-2"}
	got := planDecisionByItem(t, f, Pass{
		Now:            at.Format(time.RFC3339Nano),
		AvailableLanes: &lanes,
		ItemWorktrees:  true,
		ExpressLimit:   2,
		Build:          l.plannerBuild(),
	}, l.cfg.Policy)
	desks := 0
	for i := 0; i < 4; i++ {
		d := got[fmt.Sprintf("item-comments-ov%d-1", i)]
		if d.Action == ActionDispatch {
			desks++
		} else if d.Reason != ReasonDeskCapacity {
			t.Fatalf("waiting comment desk = %+v, want hold/%s", d, ReasonDeskCapacity)
		}
	}
	if desks != 2 {
		t.Fatalf("comment desks dispatched = %d, want 2 (default comments.max_running == ordinary_lanes)", desks)
	}
	for _, id := range []string{"item-exp-a", "item-exp-b"} {
		if d := got[id]; d.Action == ActionDispatch {
			t.Fatalf("running express item %s planned a second start: %+v", id, d)
		}
	}
}

// A comment desk already running holds its borrowed express slot in later passes.
func TestRunningCommentDeskHoldsBorrowedExpressSlot(t *testing.T) {
	f, l := passFixture(t, "item-comments-example-1", "item-exp", "item-ord")
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	setDesignFenceAndDoc(t, f, "item-comments-example-1", "docs/design/example.md", "docs/design/example.md")
	setItemExpress(t, f, "item-exp", true)
	req := run.Request{RunID: "run-item-comments-example-1-a1-n1", ItemID: "item-comments-example-1", LaneID: "desk-example", Backend: "fixture"}
	ordReq := run.Request{RunID: "run-item-ord-a1-n1", ItemID: "item-ord", LaneID: "item-ord", Backend: "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ClaimLease(context.Background(), tx, req, "desk-example", at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, req.RunID, &pendingWork{Decision: Decision{ItemID: req.ItemID, LaneID: req.LaneID, Action: ActionDispatch, Attempt: 1, RunRequest: &req, DeskDocument: "docs/design/example.md"}}, at); err != nil {
			return err
		}
		if _, err := run.ClaimLease(context.Background(), tx, ordReq, "item-ord", at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, ordReq.RunID, &pendingWork{Decision: Decision{ItemID: ordReq.ItemID, LaneID: ordReq.LaneID, Action: ActionDispatch, Attempt: 1, RunRequest: &ordReq}}, at)
	})
	lanes := []string{"lane-1"}
	got := planDecisionByItem(t, f, Pass{
		Now:            at.Format(time.RFC3339Nano),
		AvailableLanes: &lanes,
		ItemWorktrees:  true,
		ExpressLimit:   1,
		Build:          l.plannerBuild(),
	}, l.cfg.Policy)
	if d := got["item-exp"]; d.Action != ActionHold || d.Reason != ReasonAgentLimit {
		t.Fatalf("express item = %+v, want hold/%s behind the running comment desk", d, ReasonAgentLimit)
	}
}

func TestCommentDesksMaxRunningFollowsOrdinaryLanesAndHonorsExplicitSetting(t *testing.T) {
	ids := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		ids = append(ids, fmt.Sprintf("item-comments-cap%d-1", i))
	}
	f, l := passFixture(t, ids...)
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	for i := 0; i < 5; i++ {
		doc := fmt.Sprintf("docs/design/cap%d.md", i)
		setDesignFenceAndDoc(t, f, fmt.Sprintf("item-comments-cap%d-1", i), doc, doc)
	}
	countDispatched := func(lanes []string, comments *settings.Comments) int {
		t.Helper()
		got := planDecisionByItem(t, f, Pass{
			Now:            at.Format(time.RFC3339Nano),
			AvailableLanes: &lanes,
			ItemWorktrees:  true,
			Comments:       comments,
			Build:          l.plannerBuild(),
		}, l.cfg.Policy)
		dispatched := 0
		for _, id := range ids {
			d := got[id]
			if d.Action == ActionDispatch {
				dispatched++
			} else if d.Reason != ReasonDeskCapacity {
				t.Fatalf("waiting comment desk %s = %+v, want hold/%s", id, d, ReasonDeskCapacity)
			}
		}
		return dispatched
	}

	// Default (unset) follows ordinary_lanes: 4 ordinary lanes -> 4 desks.
	if got := countDispatched([]string{"lane-1", "lane-2", "lane-3", "lane-4"}, nil); got != 4 {
		t.Fatalf("unset comments with 4 ordinary lanes dispatched = %d, want 4", got)
	}
	// Scaling ordinary_lanes to 2 lowers the default desk cap to 2.
	if got := countDispatched([]string{"lane-1", "lane-2"}, nil); got != 2 {
		t.Fatalf("unset comments with 2 ordinary lanes dispatched = %d, want 2", got)
	}
	// [comments] table without max_running in .tillr.toml still follows ordinary_lanes.
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[comments]\npaths = [\"docs/design/\"]\n")
	cfgDefault, err := settings.Read(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if got := countDispatched([]string{"lane-1", "lane-2", "lane-3", "lane-4"}, cfgDefault.Comments); got != 4 {
		t.Fatalf("toml without max_running and 4 ordinary lanes dispatched = %d, want 4", got)
	}
	// Explicit [comments] max_running in .tillr.toml is honored regardless of ordinary_lanes.
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[comments]\npaths = [\"docs/design/\"]\nmax_running = 2\n")
	cfgExplicit, err := settings.Read(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if got := countDispatched([]string{"lane-1", "lane-2", "lane-3", "lane-4"}, cfgExplicit.Comments); got != 2 {
		t.Fatalf("explicit max_running=2 with 4 ordinary lanes dispatched = %d, want 2", got)
	}
}

// Comment desks share ordinary_lanes with ordinary work: an explicit comments.max_running
// above the ordinary lane count is clamped to it, so five desks start only two at a time.
func TestCommentDesksClampedToOrdinaryLanesWhenMaxRunningExceeds(t *testing.T) {
	ids := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		ids = append(ids, fmt.Sprintf("item-comments-clamp%d-1", i))
	}
	f, l := passFixture(t, ids...)
	at := l.cfg.Now().UTC()
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	for i := 0; i < 5; i++ {
		doc := fmt.Sprintf("docs/design/clamp%d.md", i)
		setDesignFenceAndDoc(t, f, fmt.Sprintf("item-comments-clamp%d-1", i), doc, doc)
	}
	lanes := []string{"lane-1", "lane-2"}
	got := planDecisionByItem(t, f, Pass{
		Now:            at.Format(time.RFC3339Nano),
		AvailableLanes: &lanes,
		ItemWorktrees:  true,
		Comments:       &settings.Comments{MaxRunning: 5},
		Build:          l.plannerBuild(),
	}, l.cfg.Policy)
	dispatched := 0
	for _, id := range ids {
		if got[id].Action == ActionDispatch {
			dispatched++
		}
	}
	if dispatched != 2 {
		t.Fatalf("comment desks dispatched = %d, want 2 (max_running clamped to ordinary_lanes)", dispatched)
	}
}
