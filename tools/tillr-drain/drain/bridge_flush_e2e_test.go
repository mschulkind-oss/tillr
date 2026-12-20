package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-item/item"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	bridgeBuildOnce sync.Once
	bridgeBuildErr  error
)

// buildBridgeBinaries builds the real tillr-bridge and the fake adapter (the bridge
// module's test binary, serving fakeadapter when TILLR_BRIDGE_TEST_FAKE_ADAPTER=1) once per
// package run into dir. The parent test passes its own t.TempDir(), so the test runner
// removes the binaries when that test ends. The drain test runs beside
// tools/tillr-drain/drain, so the module is two up.
func buildBridgeBinaries(t *testing.T, dir string) (bridgeBin, fakeBin string) {
	t.Helper()
	bridgeBuildOnce.Do(func() {
		module := filepath.Join("..", "..", "tillr-bridge")
		if out, err := exec.Command("go", "build", "-C", module, "-o", filepath.Join(dir, "tillr-bridge"), ".").CombinedOutput(); err != nil {
			bridgeBuildErr = fmt.Errorf("build tillr-bridge: %v\n%s", err, out)
			return
		}
		if out, err := exec.Command("go", "test", "-C", module, "-c", "-o", filepath.Join(dir, "tillr-bridge-fake"), ".").CombinedOutput(); err != nil {
			bridgeBuildErr = fmt.Errorf("build fake adapter: %v\n%s", err, out)
		}
	})
	if bridgeBuildErr != nil {
		t.Fatal(bridgeBuildErr)
	}
	return filepath.Join(dir, "tillr-bridge"), filepath.Join(dir, "tillr-bridge-fake")
}

// fakeAdapterName is the adapter command the bridge block names. The loop accepts only a
// command name found on PATH or a repository-relative path, so the test puts the fake
// adapter's directory on PATH rather than naming it by absolute path.
const fakeAdapterName = "tillr-bridge-fake"

// bridgeBlock declares one enabled bridge that runs the fake adapter from PATH.
func bridgeBlock() string {
	return fmt.Sprintf(`[[tickets.bridge]]
name = "fb"
adapter = [%q]
mode = "bidirectional"
actor = "project:tillr/agent"
env_refs = ["TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"]
`, fakeAdapterName)
}

// copyBridgeAdapter copies an executable into dir so PATH resolves the adapter name.
func copyBridgeAdapter(src, dst string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, raw, 0o755)
}

// fileLinkedItem files a request-door item and records an active inbound link to the
// bridge's ticket, the state a bridge intake leaves behind before any transition.
func fileLinkedItem(t *testing.T, st *store.Store, bridge, extID string, now time.Time) string {
	t.Helper()
	var itemID string
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words:        []byte("Ticket-bridge end-to-end item.\n"),
			Title:        "Bridge e2e item",
			Seat:         "build",
			IntakeSource: item.IntakeSourceRequest,
			Workflow:     item.SingleWorkerWorkflow,
			FiledBy:      "test",
			Destination:  item.Destination{To: "last"},
			At:           now,
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		itemID = payload.ItemID
		_, err = tx.Exec(`
			INSERT INTO external_ticket_links (
				link_id, item_id, bridge_name, direction, external_id, reply_to_id, active, created_at, updated_at
			) VALUES (?, ?, ?, 'inbound', ?, 'c-root', 1, ?, ?)`,
			"link-"+itemID, itemID, bridge, extID, now.UnixMilli(), now.UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return itemID
}

// outboxStateFor reads the state of the declined outbox row for one item.
func outboxStateFor(st *store.Store, itemID string) (string, error) {
	var state string
	err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM external_ticket_outbox WHERE item_id = ? AND operation = 'update'`, itemID).Scan(&state)
	})
	return state, err
}

// TestItemTransitionFlushesOutboxUnderRunningLoop closes a linked item through the real
// tillr-item transition, which enqueues a declined outbox row, then runs drain.Loop.Run
// and checks the loop's own bridge supervisor flushes that row to sent. No manual
// tillr-bridge command runs, and the loop is cancelled only after the row is sent.
func TestItemTransitionFlushesOutboxUnderRunningLoop(t *testing.T) {
	// The tracked variant commits the bridge: the loop reads .tillr.toml from the landed
	// tree. The local-only variant writes the untracked overlay and commits nothing.
	variants := map[string]func(t *testing.T, root string){
		"tracked": func(t *testing.T, root string) {
			path := filepath.Join(root, ".tillr.toml")
			raw, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(raw, []byte("\n"+bridgeBlock())...), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, root, "add", ".tillr.toml")
			git(t, root, "commit", "-qm", "chore: enable fake ticket bridge")
		},
		"local-only": func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, ".tillr"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".tillr", "local.toml"), []byte(bridgeBlock()), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	binDir := t.TempDir()
	bridgeBin, fakeBin := buildBridgeBinaries(t, binDir)
	for name, write := range variants {
		t.Run(name, func(t *testing.T) {
			stubPath := stub(t, "adapter", "exit 0")
			f := newLoopFixture(t, stubPath)
			t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
			t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "fake-state.json"))
			adapterDir := t.TempDir()
			if err := copyBridgeAdapter(fakeBin, filepath.Join(adapterDir, fakeAdapterName)); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", adapterDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			write(t, f.root)

			ctx := context.Background()
			now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
			st, err := store.Open(ctx, f.store, true)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()
			itemID := fileLinkedItem(t, st, "fb", "FAKE-1", now)

			// The real transition writes the outbox row; the test only observes it.
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, itemID, "no longer wanted", "operator", now.Add(time.Minute))
				return err
			}); err != nil {
				t.Fatalf("close item: %v", err)
			}
			if got, err := outboxStateFor(st, itemID); err != nil || got != "pending" {
				t.Fatalf("after close: state=%q err=%v, want pending row", got, err)
			}

			steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
			loop, err := drain.NewLoop(drain.LoopConfig{
				Root:      f.root,
				Store:     f.store,
				LaneRoot:  f.laneRoot,
				Lanes:     []string{"lane-1"},
				Policy:    f.policy,
				Steps:     &evidenceProcessSteps{steps},
				Stage:     &passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"base.txt"}},
				Now:       steps.Now,
				Report:    io.Discard,
				BridgeBin: bridgeBin,
			})
			if err != nil {
				t.Fatal(err)
			}
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := loop.Run(runCtx)
				done <- err
			}()

			deadline := time.After(5 * time.Minute)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			var sent bool
			for !sent {
				select {
				case <-ticker.C:
					if got, _ := outboxStateFor(st, itemID); got == "sent" {
						sent = true
					}
				case err := <-done:
					t.Fatalf("loop exited before the row was sent: %v (state=%q)", err, mustState(st, itemID))
				case <-deadline:
					t.Fatalf("outbox row state = %q after 5m, want sent", mustState(st, itemID))
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Minute):
				t.Fatal("loop did not stop after cancel")
			}
		})
	}
}

func mustState(st *store.Store, itemID string) string {
	got, _ := outboxStateFor(st, itemID)
	return got
}
