package contract_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/record"
)

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden", name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return raw
}

func assertJSONEqual(t *testing.T, wantRaw, gotRaw []byte) {
	t.Helper()
	var wantCompact, gotCompact bytes.Buffer
	if err := json.Compact(&wantCompact, wantRaw); err != nil {
		t.Fatalf("compact want json: %v", err)
	}
	if err := json.Compact(&gotCompact, gotRaw); err != nil {
		t.Fatalf("compact got json: %v", err)
	}
	var wantVal, gotVal any
	if err := json.Unmarshal(wantCompact.Bytes(), &wantVal); err != nil {
		t.Fatalf("unmarshal want json: %v", err)
	}
	if err := json.Unmarshal(gotCompact.Bytes(), &gotVal); err != nil {
		t.Fatalf("unmarshal got json: %v", err)
	}
	wantNorm, _ := json.Marshal(wantVal)
	gotNorm, _ := json.Marshal(gotVal)
	if !bytes.Equal(wantNorm, gotNorm) {
		t.Fatalf("json mismatch:\nwant: %s\ngot:  %s", wantNorm, gotNorm)
	}
}

func TestGoldenEnvelopesRoundTrip(t *testing.T) {
	cases := []struct {
		file string
		kind string
		newP func() any
	}{
		{"capabilities.request.json", contract.KindCapabilitiesRequest, func() any { return new(contract.CapabilitiesRequest) }},
		{"capabilities.result.json", contract.KindCapabilitiesResult, func() any { return new(contract.CapabilitiesResult) }},
		{"list.request.json", contract.KindListRequest, func() any { return new(contract.ListRequest) }},
		{"list.result.json", contract.KindListResult, func() any { return new(contract.ListResult) }},
		{"watch.request.json", contract.KindWatchRequest, func() any { return new(contract.WatchRequest) }},
		{"watch.event.json", contract.KindEvent, func() any { return new(contract.WatchEvent) }},
		{"get.request.json", contract.KindGetRequest, func() any { return new(contract.GetRequest) }},
		{"get.result.json", contract.KindGetResult, func() any { return new(contract.GetResult) }},
		{"update.request.json", contract.KindUpdateRequest, func() any { return new(contract.UpdateRequest) }},
		{"update.result.json", contract.KindUpdateResult, func() any { return new(contract.UpdateResult) }},
		{"file.request.json", contract.KindFileRequest, func() any { return new(contract.FileRequest) }},
		{"file.result.json", contract.KindFileResult, func() any { return new(contract.FileResult) }},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			raw := readGolden(t, tc.file)
			dst := tc.newP()
			env, err := contract.DecodeEnvelope(raw, tc.kind, dst)
			if err != nil {
				t.Fatalf("DecodeEnvelope(%s): %v", tc.file, err)
			}
			if env.RecordVersion != 1 {
				t.Fatalf("RecordVersion = %d, want 1", env.RecordVersion)
			}
			encoded, err := contract.EncodeEnvelope(env.Kind, dst, contract.EnvelopeOptions{
				ID:             env.ID,
				Utility:        env.Producer.Utility,
				Version:        env.Producer.Version,
				CreatedAt:      env.CreatedAt,
				Subject:        env.Subject,
				CorrelationID:  env.CorrelationID,
				IdempotencyKey: env.IdempotencyKey,
			})
			if err != nil {
				t.Fatalf("EncodeEnvelope(%s): %v", tc.file, err)
			}
			assertJSONEqual(t, raw, encoded)
		})
	}
}

func TestGoldenErrorDecode(t *testing.T) {
	raw := readGolden(t, "error.json")
	ae, err := contract.DecodeError(raw)
	if err != nil {
		t.Fatalf("DecodeError: %v", err)
	}
	if ae.Code != contract.ErrorCodeCursorExpired || ae.Message == "" {
		t.Fatalf("unexpected AdapterError: %+v", ae)
	}

	wrapped, err := contract.EncodeEnvelope(contract.KindError, ae, contract.EnvelopeOptions{})
	if err != nil {
		t.Fatalf("EncodeEnvelope(error): %v", err)
	}
	ae2, err := contract.DecodeError(wrapped)
	if err != nil {
		t.Fatalf("DecodeError(wrapped): %v", err)
	}
	if ae2 != ae {
		t.Fatalf("wrapped error mismatch: got %+v, want %+v", ae2, ae)
	}
}

func TestCanonicalStatuses(t *testing.T) {
	want := []string{"triaged", "in_progress", "needs_info", "resolved", "wontfix"}
	if len(contract.AllStatuses) != len(want) {
		t.Fatalf("len(AllStatuses) = %d, want %d", len(contract.AllStatuses), len(want))
	}
	for i, s := range want {
		if contract.AllStatuses[i] != s {
			t.Fatalf("AllStatuses[%d] = %q, want %q", i, contract.AllStatuses[i], s)
		}
		if !contract.ValidStatus(s) {
			t.Fatalf("ValidStatus(%q) = false, want true", s)
		}
	}
	if contract.ValidStatus("declined") || contract.ValidStatus("") {
		t.Fatal("ValidStatus accepted non-canonical status")
	}
}

func TestExternalTicketDecodesPassedTrustAndOrigin(t *testing.T) {
	var result contract.ListResult
	if _, err := contract.DecodeEnvelope(readGolden(t, "list.result.json"), contract.KindListResult, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tickets) != 1 || result.Tickets[0].Trust != "trusted" || result.Tickets[0].Origin != "local-agent" {
		t.Fatalf("ticket metadata = %+v", result.Tickets)
	}
	var ticket contract.ExternalTicket
	if err := json.Unmarshal([]byte(`{"external_id":"T-1","kind":"bug","trust":"untrusted","origin":"external"}`), &ticket); err != nil {
		t.Fatal(err)
	}
	if ticket.Trust != "untrusted" || ticket.Origin != "external" {
		t.Fatalf("untrusted metadata changed: %+v", ticket)
	}
}

func TestResolvedUpdateRequiresCommitSHA(t *testing.T) {
	if err := (contract.UpdateRequest{Status: contract.StatusResolved}).Validate(); err == nil {
		t.Fatal("resolved update without commit_sha was accepted")
	} else if !strings.Contains(err.Error(), "missing-commit-sha") {
		t.Fatalf("resolved error = %v, want missing-commit-sha", err)
	}
	if err := (contract.UpdateRequest{Status: contract.StatusResolved, CommitSHA: "abc1234"}).Validate(); err != nil {
		t.Fatalf("resolved update with commit_sha: %v", err)
	}
	if err := (contract.UpdateRequest{Status: contract.StatusWontfix}).Validate(); err != nil {
		t.Fatalf("wontfix unexpectedly requires resolved evidence: %v", err)
	}
	if err := (contract.UpdateRequest{Status: contract.StatusTriaged}).Validate(); err == nil {
		t.Fatal("triaged update without route was accepted")
	} else if !strings.Contains(err.Error(), "missing-route") {
		t.Fatalf("triaged error = %v, want missing-route", err)
	}
	if err := (contract.UpdateRequest{Status: contract.StatusTriaged, Route: "canonical_bug"}).Validate(); err != nil {
		t.Fatalf("triaged update with route: %v", err)
	}
	if _, err := contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{Status: contract.StatusResolved}, contract.EnvelopeOptions{}); err == nil {
		t.Fatal("EncodeEnvelope accepted resolved update without commit_sha")
	}
}

func TestExitCodeMappingMatchesRecordExit(t *testing.T) {
	cases := []struct {
		code      int
		record    int
		action    contract.ExitAction
		retryable bool
	}{
		{0, record.ExitOK, contract.ActionSuccess, false},
		{1, record.ExitNegative, contract.ActionDomainRejection, false},
		{2, record.ExitUsage, contract.ActionConfigFault, false},
		{3, record.ExitIncompatible, contract.ActionIncompatibleFault, false},
		{4, record.ExitExternal, contract.ActionTransientRetry, true},
		{5, record.ExitInternal, contract.ActionInternalFault, true},
	}
	for _, tc := range cases {
		if tc.code != tc.record {
			t.Fatalf("exit code %d != record constant %d", tc.code, tc.record)
		}
		cls := contract.ClassifyExit(tc.code)
		if cls.Code != tc.code || cls.Action != tc.action || cls.Retryable != tc.retryable {
			t.Fatalf("ClassifyExit(%d) = %+v, unexpected", tc.code, cls)
		}
	}
}

func TestDecodeEnvelopeRejectsBadVersionForeignSystemAndWrongKind(t *testing.T) {
	raw := readGolden(t, "capabilities.result.json")
	if _, err := contract.DecodeEnvelope(raw, contract.KindListResult, nil); !errors.Is(err, contract.ErrUnexpectedKind) {
		t.Fatalf("want ErrUnexpectedKind, got %v", err)
	}
	badVer := bytes.Replace(raw, []byte(`"record_version": 1`), []byte(`"record_version": 2`), 1)
	if _, err := contract.DecodeEnvelope(badVer, "", nil); !errors.Is(err, record.ErrUnsupportedVersion) {
		t.Fatalf("want ErrUnsupportedVersion, got %v", err)
	}
	foreign := bytes.Replace(raw, []byte(`"system": "tillr"`), []byte(`"system": "other"`), 1)
	if _, err := contract.DecodeEnvelope(foreign, "", nil); !errors.Is(err, record.ErrForeignSystem) {
		t.Fatalf("want ErrForeignSystem, got %v", err)
	}
}
