package scenario_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/scenario"
	"github.com/mschulkind-oss/tillr/store"
)

var activeWorkflowBackends = []string{"native", "pi", "claude", "mixed"}

func TestScenarioPieces(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "planned-build-pieces")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			res, err := scenario.RunScenario(ctx, scenario.RunOptions{
				BundlePath:    bundleDir,
				TargetBackend: target,
				SourceRoot:    sharedRoot,
				BinDir:        sharedBinDir,
				Lanes:         2,
			})
			if err != nil {
				t.Fatalf("RunScenario(%s) failed: %v", target, err)
			}
			if res.Check == nil || res.Check.CapturesChecked == 0 {
				t.Fatalf("expected DialectContract captures checked, got %+v", res.Check)
			}
		})
	}

	t.Run("out-of-scope-refusal", func(t *testing.T) {
		t.Parallel()
		acquireWorld(t)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		worldDir := filepath.Join(t.TempDir(), "world")
		variantPath := filepath.Join(bundleDir, "variant-out-of-scope.json")
		res, err := scenario.RunScenario(ctx, scenario.RunOptions{
			BundlePath:    variantPath,
			TargetBackend: "native",
			Dir:           worldDir,
			Keep:          true,
			SourceRoot:    sharedRoot,
			BinDir:        sharedBinDir,
			Lanes:         2,
		})
		if err != nil {
			t.Fatalf("RunScenario(out-of-scope-refusal) failed: %v", err)
		}
		if res.Check == nil || res.Check.CapturesChecked == 0 {
			t.Fatalf("expected DialectContract captures checked, got %+v", res.Check)
		}

		// Verify fenceViolationAt recorded a scope refusal in the store.
		s, err := store.Open(ctx, filepath.Join(worldDir, "repo", ".tillr", "state.db"), false)
		if err != nil {
			t.Fatalf("opening store: %v", err)
		}
		defer s.Close()

		var refusalPayloads []string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'drain.refusal' ORDER BY seq ASC`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					return err
				}
				refusalPayloads = append(refusalPayloads, p)
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("querying drain.refusal: %v", err)
		}
		foundFenceRefusal := false
		for _, p := range refusalPayloads {
			if strings.Contains(p, "outside") || strings.Contains(p, "write_scope") || strings.Contains(p, "fence") {
				foundFenceRefusal = true
				break
			}
		}
		if !foundFenceRefusal {
			t.Fatalf("expected fenceViolationAt drain.refusal payload, got %v", refusalPayloads)
		}
	})
}

func TestScenarioGateRefusal(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "gate-refusal-and-repair")
	targets := []string{"native", "pi", "claude", "agy", "muse", "mixed"}
	for _, target := range targets {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()

			worldDir := filepath.Join(t.TempDir(), "world")
			res, err := scenario.RunScenario(ctx, scenario.RunOptions{
				BundlePath:    bundleDir,
				TargetBackend: target,
				Dir:           worldDir,
				Keep:          true,
				SourceRoot:    sharedRoot,
				BinDir:        sharedBinDir,
			})
			if err != nil {
				t.Fatalf("RunScenario(%s) failed: %v", target, err)
			}
			if res.Check == nil || res.Check.CapturesChecked == 0 {
				t.Fatalf("expected DialectContract captures checked, got %+v", res.Check)
			}

			s, err := store.Open(ctx, filepath.Join(worldDir, "repo", ".tillr", "state.db"), false)
			if err != nil {
				t.Fatalf("opening store: %v", err)
			}
			defer s.Close()

			if target == "agy" || target == "muse" {
				// Footer adapters: verify drain.refusal precedes land.landing.
				var kinds []string
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					rows, err := r.Query(`SELECT kind FROM events WHERE kind IN ('drain.refusal', 'land.landing') ORDER BY seq ASC`)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var k string
						if err := rows.Scan(&k); err != nil {
							return err
						}
						kinds = append(kinds, k)
					}
					return rows.Err()
				}); err != nil {
					t.Fatalf("querying footer events: %v", err)
				}
				if len(kinds) < 2 || kinds[0] != "drain.refusal" || kinds[len(kinds)-1] != "land.landing" {
					t.Fatalf("footer events = %v, want drain.refusal -> land.landing", kinds)
				}
				return
			}

			// call-suspends adapters: verify call.offered -> call.answered -> call.landed link via call object_id
			// and both offers share the same session_id.
			type callEv struct {
				kind      string
				objectID  string
				sessionID string
			}
			var callEvents []callEv
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT kind, COALESCE(object_id, ''), payload FROM events WHERE kind IN ('call.offered', 'call.answered', 'call.landed') ORDER BY seq ASC`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var kind, objID, raw string
					if err := rows.Scan(&kind, &objID, &raw); err != nil {
						return err
					}
					var p struct {
						SessionID string `json:"session_id"`
					}
					_ = json.Unmarshal([]byte(raw), &p)
					callEvents = append(callEvents, callEv{kind: kind, objectID: objID, sessionID: p.SessionID})
				}
				return rows.Err()
			}); err != nil {
				t.Fatalf("querying call events: %v", err)
			}
			offeredSessions := map[string]string{}
			var answeredCalls, landedCalls int
			for _, ev := range callEvents {
				switch ev.kind {
				case "call.offered":
					if ev.sessionID == "" {
						t.Fatalf("empty session_id on call.offered (%s): %+v", ev.objectID, callEvents)
					}
					offeredSessions[ev.objectID] = ev.sessionID
				case "call.answered":
					if _, ok := offeredSessions[ev.objectID]; !ok {
						t.Fatalf("call.answered (%s) without prior call.offered: %+v", ev.objectID, callEvents)
					}
					answeredCalls++
				case "call.landed":
					if _, ok := offeredSessions[ev.objectID]; !ok {
						t.Fatalf("call.landed (%s) without prior call.offered: %+v", ev.objectID, callEvents)
					}
					landedCalls++
				}
			}
			if len(offeredSessions) < 2 || answeredCalls == 0 || landedCalls == 0 {
				t.Fatalf("expected >=2 call.offered, >=1 call.answered, >=1 call.landed, got %+v", callEvents)
			}
			var sid string
			for cid, s := range offeredSessions {
				if sid == "" {
					sid = s
				} else if s != sid {
					t.Fatalf("call.offered %s session_id = %q, want %q (all=%+v)", cid, s, sid, callEvents)
				}
			}
		})
	}
}

func TestScenarioItemSplit(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "item-split")
	for _, target := range activeWorkflowBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()

			worldDir := filepath.Join(t.TempDir(), "world")
			res, err := scenario.RunScenario(ctx, scenario.RunOptions{
				BundlePath:    bundleDir,
				TargetBackend: target,
				Dir:           worldDir,
				Keep:          true,
				SourceRoot:    sharedRoot,
				BinDir:        sharedBinDir,
			})
			if err != nil {
				t.Fatalf("RunScenario(%s) failed: %v", target, err)
			}
			if res.Check == nil || res.Check.CapturesChecked == 0 {
				t.Fatalf("expected DialectContract captures checked, got %+v", res.Check)
			}

			s, err := store.Open(ctx, filepath.Join(worldDir, "repo", ".tillr", "state.db"), false)
			if err != nil {
				t.Fatalf("opening store: %v", err)
			}
			defer s.Close()

			var splitCount, landedParts int
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				if err := r.QueryRow(`SELECT COUNT(*) FROM split_calls WHERE status = 'split'`).Scan(&splitCount); err != nil {
					return err
				}
				return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'item-part-%' AND state = 'landed'`).Scan(&landedParts)
			}); err != nil {
				t.Fatalf("querying split state: %v", err)
			}
			if splitCount != 1 {
				t.Fatalf("split_calls(status=split) = %d, want 1", splitCount)
			}
			if landedParts != 2 {
				t.Fatalf("landed split parts = %d, want 2", landedParts)
			}
		})
	}
}
