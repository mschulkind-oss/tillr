package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWorkingMethodsStatusAndSnapshotCounts(t *testing.T) {
	ctx := context.Background()
	h := newServeHarness(t)
	dbPath := h.store
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS working_methods (
			method_key TEXT PRIMARY KEY,
			origin TEXT NOT NULL,
			state TEXT NOT NULL,
			summary TEXT NOT NULL,
			commands_json TEXT NOT NULL,
			paths_json TEXT NOT NULL,
			symptom TEXT NOT NULL DEFAULT '',
			recipe TEXT NOT NULL,
			retire_when TEXT NOT NULL,
			content_hash TEXT NOT NULL,
			verified_sha TEXT NOT NULL DEFAULT '',
			retired_reason TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`)
		if err != nil {
			return err
		}
		rows := []struct{ key, origin, state string }{
			{"m/tracked-active", "tracked", "active"},
			{"m/staged-active", "run-staged", "active"},
			{"m/staged-candidate", "run-staged", "candidate"},
			{"m/staged-suspect", "run-staged", "suspect"},
			{"m/staged-retired", "run-staged", "retired"},
		}
		for _, r := range rows {
			if _, err := tx.Exec(`INSERT INTO working_methods (method_key, origin, state, summary, commands_json, paths_json, recipe, retire_when, content_hash, created_at, updated_at) VALUES (?,?,?,'sum','["cmd"]','[]','rec','ret','h',1,1)`,
				r.key, r.origin, r.state); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed working_methods: %v", err)
	}
	defer s.Close()

	var counts *workingMethodCounts
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		counts, rErr = readWorkingMethodCounts(r)
		return rErr
	}); err != nil {
		t.Fatalf("readWorkingMethodCounts: %v", err)
	}
	if counts == nil || counts.Unshared != 3 || counts.Candidate != 1 || counts.Suspect != 1 {
		t.Fatalf("counts = %+v, want Unshared=3 Candidate=1 Suspect=1", counts)
	}

	// Verify assemble exposes unshared_working_methods, candidate_working_methods, suspect_working_methods.
	var domain *storeDomain
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		domain, rErr = readStoreDomain(r)
		return rErr
	}); err != nil {
		t.Fatalf("readStoreDomain: %v", err)
	}
	payload, code := assemble(view{domain: domain}, nil, nil)
	if code != 0 {
		t.Fatalf("assemble code = %d, want 0", code)
	}
	if payload.UnsharedWorkingMethods == nil || *payload.UnsharedWorkingMethods != 3 {
		t.Fatalf("UnsharedWorkingMethods = %v, want 3", payload.UnsharedWorkingMethods)
	}
	if payload.CandidateWorkingMethods == nil || *payload.CandidateWorkingMethods != 1 {
		t.Fatalf("CandidateWorkingMethods = %v, want 1", payload.CandidateWorkingMethods)
	}
	if payload.SuspectWorkingMethods == nil || *payload.SuspectWorkingMethods != 1 {
		t.Fatalf("SuspectWorkingMethods = %v, want 1", payload.SuspectWorkingMethods)
	}

	// Verify snapshotBuild exposes the same counts on boardCounts.
	srv := &server{storePath: dbPath, obs: &observations{loopDir: h.loopDir}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	var snap *snapshotShared
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var fail *apiFailure
		snap, fail = srv.snapshotBuild(r, req, nil, false, sessionStateNone, "")
		if fail != nil {
			t.Fatalf("snapshotBuild fail: %+v", fail)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	if snap.data.Counts.UnsharedWorkingMethods != 3 || snap.data.Counts.CandidateWorkingMethods != 1 || snap.data.Counts.SuspectWorkingMethods != 1 {
		t.Fatalf("snapshot Counts = %+v, want Unshared=3 Candidate=1 Suspect=1", snap.data.Counts)
	}
}
