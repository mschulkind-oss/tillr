package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	_ "github.com/mschulkind-oss/tillr-item/schema"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type fakeOutboxClient struct {
	mu          sync.Mutex
	updateCalls []contract.UpdateRequest
	fileCalls   []contract.FileRequest
	updateFn    func(contract.UpdateRequest) (contract.UpdateResult, error)
	fileFn      func(contract.FileRequest) (contract.FileResult, error)
}

func (f *fakeOutboxClient) Update(_ context.Context, req contract.UpdateRequest) (contract.UpdateResult, error) {
	f.mu.Lock()
	f.updateCalls = append(f.updateCalls, req)
	fn := f.updateFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return contract.UpdateResult{
		ExternalID: req.ExternalID,
		CommentID:  "c-" + req.Status,
		URL:        "https://tracker.example/" + req.ExternalID,
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

func (f *fakeOutboxClient) File(_ context.Context, req contract.FileRequest) (contract.FileResult, error) {
	f.mu.Lock()
	f.fileCalls = append(f.fileCalls, req)
	fn := f.fileFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return contract.FileResult{
		ExternalID: "T-new",
		Project:    req.TargetProject,
		URL:        "https://tracker.example/T-new",
		CreatedAt:  time.Now().UTC(),
	}, nil
}

var (
	templateStoreOnce  sync.Once
	templateStoreFiles map[string][]byte
	templateStoreErr   error
)

func loadTemplateStoreFiles() (map[string][]byte, error) {
	templateStoreOnce.Do(func() {
		dir, err := os.MkdirTemp("", "outbox-tmpl-*")
		if err != nil {
			templateStoreErr = err
			return
		}
		defer os.RemoveAll(dir)
		p := filepath.Join(dir, "store.db")
		st, err := store.Open(context.Background(), p, true)
		if err != nil {
			templateStoreErr = err
			return
		}
		if err := st.Close(); err != nil {
			templateStoreErr = err
			return
		}
		files := make(map[string][]byte, 3)
		for _, name := range []string{"store.db", "store.db-wal", "store.db-shm"} {
			b, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr == nil {
				files[name] = b
			} else if !os.IsNotExist(rerr) {
				templateStoreErr = rerr
				return
			}
		}
		templateStoreFiles = files
	})
	return templateStoreFiles, templateStoreErr
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	files, err := loadTemplateStoreFiles()
	if err != nil {
		t.Fatalf("template store: %v", err)
	}
	dir := t.TempDir()
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, "store.db"), false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedOutboxUpdate(t *testing.T, st *store.Store, bridge, extID, itemID, linkID, status, idemKey string, createdAt int64) int64 {
	t.Helper()
	commitSHA := ""
	if status == contract.StatusResolved {
		commitSHA = "abc1234deadbeef"
	}
	route := ""
	if status == contract.StatusTriaged {
		route = "canonical_bug"
	}
	payload, err := json.Marshal(contract.UpdateRequest{
		ExternalID:     extID,
		Status:         status,
		Comment:        "status " + status,
		TillrItemID:    itemID,
		CommitSHA:      commitSHA,
		Route:          route,
		IdempotencyKey: idemKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		res, err := tx.Exec(`
			INSERT INTO external_ticket_outbox (
				link_id, item_id, bridge_name, external_id, operation,
				payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
			) VALUES (?, ?, ?, ?, 'update', ?, ?, 'pending', 0, 0, '', ?)`,
			linkID, itemID, bridge, extID, string(payload), idemKey, createdAt,
		)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestOutboxRejectsResolvedWithoutCommitEvidence(t *testing.T) {
	st := openTestStore(t)
	payload, err := json.Marshal(contract.UpdateRequest{
		ExternalID:     "T-missing-sha",
		Status:         contract.StatusResolved,
		IdempotencyKey: "resolved-no-sha",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_outbox (link_id,item_id,bridge_name,external_id,operation,payload_json,idempotency_key,state,attempts,next_attempt_at,last_error,created_at) VALUES ('','','fb','T-missing-sha','update',?,'resolved-no-sha','pending',0,0,'',1000)`, string(payload))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	client := &fakeOutboxClient{}
	drainer, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"}, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := drainer.DrainOnce(context.Background())
	if err != nil || result.Dead != 1 {
		t.Fatalf("DrainOnce = %+v, %v; want one dead payload", result, err)
	}
	if len(client.updateCalls) != 0 {
		t.Fatal("resolved payload without commit SHA reached adapter")
	}
}

func TestDefaultBackoffBounds(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		5 * time.Second,
		15 * time.Second,
		45 * time.Second,
		135 * time.Second,
		300 * time.Second,
		300 * time.Second,
	}
	for i, w := range want {
		if got := DefaultBackoff(i + 1); got != w {
			t.Fatalf("DefaultBackoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestOutboxPerTicketSerializationAndBackoffBlocking(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	// Queue triaged then resolved for T-1, and triaged for T-2.
	seedOutboxUpdate(t, st, "fb", "T-1", "item-1", "", contract.StatusTriaged, "k1", 1000)
	seedOutboxUpdate(t, st, "fb", "T-1", "item-1", "", contract.StatusResolved, "k2", 2000)
	seedOutboxUpdate(t, st, "fb", "T-2", "item-2", "", contract.StatusTriaged, "k3", 1500)

	// Fail T-1 triaged with transient ExitExternal once; T-2 must still deliver,
	// while T-1 resolved MUST NOT overtake T-1 triaged.
	failT1Once := true
	client := &fakeOutboxClient{
		updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
			if req.ExternalID == "T-1" && req.Status == contract.StatusTriaged && failT1Once {
				failT1Once = false
				return contract.UpdateResult{}, &supervisor.AdapterExitError{
					ExitCode: contract.ExitExternal,
				}
			}
			return contract.UpdateResult{ExternalID: req.ExternalID, CommentID: "c-" + req.Status}, nil
		},
	}

	drainer, err := New(Options{
		Store:  st,
		Bridge: settings.TicketBridge{Name: "fb", Mode: "bidirectional", MaxOutboxAttempts: 10},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := drainer.DrainOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 1 || res.Retried != 1 {
		t.Fatalf("pass 1 DrainOnce = %+v, want Sent=1 Retried=1", res)
	}

	// Verify T-1 resolved is still pending (not overtaken!).
	var t1ResolvedState string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM external_ticket_outbox WHERE idempotency_key = 'k2'`).Scan(&t1ResolvedState)
	}); err != nil {
		t.Fatal(err)
	}
	if t1ResolvedState != "pending" {
		t.Fatalf("T-1 resolved state = %q, want pending while triaged is backed off", t1ResolvedState)
	}

	// Advance past 5s backoff: T-1 triaged succeeds, then T-1 resolved immediately drains in order.
	now = now.Add(6 * time.Second)
	res2, err := drainer.DrainOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res2.Sent != 2 {
		t.Fatalf("pass 2 DrainOnce = %+v, want Sent=2", res2)
	}

	var t1Order []string
	for _, c := range client.updateCalls {
		if c.ExternalID == "T-1" {
			t1Order = append(t1Order, c.Status)
		}
	}
	// First call was failed triaged, second was succeeded triaged, third was resolved.
	if len(t1Order) != 3 || t1Order[0] != contract.StatusTriaged || t1Order[1] != contract.StatusTriaged || t1Order[2] != contract.StatusResolved {
		t.Fatalf("T-1 delivery order = %v, want [triaged, triaged, resolved]", t1Order)
	}
}

func TestOutboxPermanent4xxDeadLetterAndAlert(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	outboxID := seedOutboxUpdate(t, st, "fb", "T-404", "item-404", "", contract.StatusResolved, "k-404", 1000)

	client := &fakeOutboxClient{
		updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
			return contract.UpdateResult{}, &supervisor.AdapterExitError{
				ExitCode: contract.ExitNegative,
				HasErr:   true,
				Err:      contract.AdapterError{Code: contract.ErrorCodeNotFound, Message: "404 ticket not found"},
			}
		},
	}

	drainer, err := New(Options{
		Store:  st,
		Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound", MaxOutboxAttempts: 10},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := drainer.DrainOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Dead != 1 || res.Retried != 0 {
		t.Fatalf("DrainOnce = %+v, want immediate Dead=1 Retried=0", res)
	}
	if len(client.updateCalls) != 1 {
		t.Fatalf("updateCalls = %d, want 1 (no retries on permanent 4xx)", len(client.updateCalls))
	}

	var state string
	var eventCount int
	var eventPayload string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM external_ticket_outbox WHERE outbox_id = ?`, outboxID).Scan(&state); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*), COALESCE(MAX(payload), '') FROM events WHERE kind = ?`, BridgeOutboxStalledKind).Scan(&eventCount, &eventPayload); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if state != "dead" {
		t.Fatalf("outbox state = %q, want dead", state)
	}
	if eventCount != 1 {
		t.Fatalf("bridge.outbox-stalled events = %d, want 1", eventCount)
	}
	if eventPayload == "" {
		t.Fatal("expected non-empty bridge.outbox-stalled event payload")
	}
}

func TestOutboxMaxAttemptsDeadLetterAndAlert(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	outboxID := seedOutboxUpdate(t, st, "fb", "T-503", "item-503", "", contract.StatusNeedsInfo, "k-503", 1000)

	client := &fakeOutboxClient{
		updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
			return contract.UpdateResult{}, errors.New("network timeout")
		},
	}

	drainer, err := New(Options{
		Store:  st,
		Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound", MaxOutboxAttempts: 3},
		Client: client,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Attempt 1 & 2 retry; Attempt 3 dead-letters and emits bridge.outbox-stalled.
	for i := 0; i < 2; i++ {
		res, err := drainer.DrainOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if res.Retried != 1 || res.Dead != 0 {
			t.Fatalf("attempt %d = %+v, want Retried=1 Dead=0", i+1, res)
		}
		now = now.Add(5 * time.Minute)
	}
	res3, err := drainer.DrainOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res3.Dead != 1 {
		t.Fatalf("attempt 3 = %+v, want Dead=1", res3)
	}

	var state string
	var eventCount int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM external_ticket_outbox WHERE outbox_id = ?`, outboxID).Scan(&state); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, BridgeOutboxStalledKind).Scan(&eventCount)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "dead" || eventCount != 1 {
		t.Fatalf("state=%q eventCount=%d, want dead and 1", state, eventCount)
	}
}

func TestOutboxWriteTxFailurePropagatesWithoutInfiniteLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("processUpdate WriteTx failure", func(t *testing.T) {
		t.Parallel()
		st := openTestStore(t)
		seedOutboxUpdate(t, st, "fb", "T-1", "item-1", "", contract.StatusTriaged, "k-upd", 1000)

		client := &fakeOutboxClient{
			updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
				if err := st.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`CREATE TRIGGER fail_upd BEFORE UPDATE ON external_ticket_outbox BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`)
					return err
				}); err != nil {
					return contract.UpdateResult{}, err
				}
				return contract.UpdateResult{ExternalID: req.ExternalID, CommentID: "c-1"}, nil
			},
		}

		drainer, err := New(Options{
			Store:  st,
			Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"},
			Client: client,
		})
		if err != nil {
			t.Fatal(err)
		}

		res, err := drainer.DrainOnce(ctx)
		if err == nil {
			t.Fatalf("expected error when WriteTx fails, got nil (res=%+v)", res)
		}
		if res.Sent != 0 {
			t.Fatalf("Sent = %d, want 0", res.Sent)
		}
		if len(client.updateCalls) != 1 {
			t.Fatalf("updateCalls = %d, want 1 (must not loop)", len(client.updateCalls))
		}
	})

	t.Run("processFile WriteTx failure", func(t *testing.T) {
		t.Parallel()
		st := openTestStore(t)
		payload, _ := json.Marshal(contract.FileRequest{
			TargetProject:  "proj",
			Title:          "Upstream bug",
			IdempotencyKey: "k-file",
		})
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`
				INSERT INTO external_ticket_outbox (
					link_id, item_id, bridge_name, external_id, operation,
					payload_json, idempotency_key, state, attempts, next_attempt_at, last_error, created_at
				) VALUES ('', 'item-f', 'fb', '', 'file', ?, 'k-file', 'pending', 0, 0, '', 1000)`,
				string(payload),
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		client := &fakeOutboxClient{
			fileFn: func(req contract.FileRequest) (contract.FileResult, error) {
				if err := st.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`CREATE TRIGGER fail_file BEFORE UPDATE ON external_ticket_outbox BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`)
					return err
				}); err != nil {
					return contract.FileResult{}, err
				}
				return contract.FileResult{ExternalID: "T-new", Project: req.TargetProject}, nil
			},
		}

		drainer, err := New(Options{
			Store:  st,
			Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"},
			Client: client,
		})
		if err != nil {
			t.Fatal(err)
		}

		res, err := drainer.DrainOnce(ctx)
		if err == nil {
			t.Fatalf("expected error when WriteTx fails, got nil (res=%+v)", res)
		}
		if res.Sent != 0 {
			t.Fatalf("Sent = %d, want 0", res.Sent)
		}
		if len(client.fileCalls) != 1 {
			t.Fatalf("fileCalls = %d, want 1 (must not loop)", len(client.fileCalls))
		}
	})

	t.Run("handleFailure retry and markDead WriteTx failures", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{name: "retry", err: errors.New("transient error")},
			{name: "dead", err: &supervisor.AdapterExitError{ExitCode: contract.ExitNegative}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				st := openTestStore(t)
				seedOutboxUpdate(t, st, "fb", "T-err", "item-err", "", contract.StatusTriaged, "k-"+tc.name, 1000)

				client := &fakeOutboxClient{
					updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
						if err := st.WriteTx(ctx, func(tx *store.Tx) error {
							_, err := tx.Exec(`CREATE TRIGGER fail_err BEFORE UPDATE ON external_ticket_outbox BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`)
							return err
						}); err != nil {
							return contract.UpdateResult{}, err
						}
						return contract.UpdateResult{}, tc.err
					},
				}

				drainer, err := New(Options{
					Store:  st,
					Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"},
					Client: client,
				})
				if err != nil {
					t.Fatal(err)
				}

				res, err := drainer.DrainOnce(ctx)
				if err == nil {
					t.Fatalf("expected error when WriteTx fails, got nil (res=%+v)", res)
				}
				if res.Retried != 0 || res.Dead != 0 {
					t.Fatalf("expected Retried=0 Dead=0 on persistence failure, got %+v", res)
				}
			})
		}
	})
}
