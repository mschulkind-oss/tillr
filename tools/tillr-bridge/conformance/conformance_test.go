package conformance_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/conformance"
	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/fakeadapter"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
)

func TestMain(m *testing.M) {
	if os.Getenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER") == "1" {
		stateFile := os.Getenv("TILLR_FAKE_ADAPTER_STATE")
		fa, err := fakeadapter.NewFileBacked(stateFile)
		if err != nil {
			os.Exit(contract.ExitInternal)
		}
		os.Exit(fa.RunCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func TestConformanceSuiteAgainstFakeAdapterSubprocess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(t.TempDir(), "fake-state.json")
	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", stateFile)

	report, err := conformance.Run(context.Background(), conformance.Options{
		Argv:          []string{exe},
		EnvRefs:       []string{"TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"},
		Actor:         "project:tillr/agent",
		TargetProject: "vantage",
		ExpiredCursor: "expired",
	})
	if err != nil {
		t.Fatalf("conformance.Run: %v", err)
	}
	if !report.Passed {
		t.Fatalf("conformance failed: %+v", report)
	}
	wantChecks := map[string]bool{
		"capabilities":              true,
		"list":                      true,
		"file":                      true,
		"file_idempotency_replay":   true,
		"get":                       true,
		"get_not_found_exit_1":      true,
		"update":                    true,
		"update_idempotency_replay": true,
		"watch":                     true,
		"cursor_expired_recovery":   true,
	}
	for _, c := range report.Checks {
		if !c.Passed || c.Skipped {
			t.Errorf("check %s: passed=%v skipped=%v detail=%s", c.Name, c.Passed, c.Skipped, c.Detail)
		}
		delete(wantChecks, c.Name)
	}
	if len(wantChecks) != 0 {
		t.Fatalf("missing expected conformance checks: %v", wantChecks)
	}
}

func TestFakeAdapterExitCodes0Through5(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_BRIDGE_TEST_FAKE_ADAPTER", "1")
	t.Setenv("TILLR_FAKE_ADAPTER_STATE", filepath.Join(t.TempDir(), "state.json"))

	sup, err := supervisor.New(supervisor.Config{
		Argv:    []string{exe},
		EnvRefs: []string{"TILLR_BRIDGE_TEST_FAKE_ADAPTER", "TILLR_FAKE_ADAPTER_STATE"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Exit 0
	var caps contract.CapabilitiesResult
	if err := sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: map[string]any{},
		Actor:  "project:tillr/agent",
	}, contract.KindCapabilitiesResult, &caps); err != nil {
		t.Fatalf("exit 0 failed: %v", err)
	}

	// Exit 1..5
	for code := 1; code <= 5; code++ {
		err := sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
			Config: map[string]any{"force_exit_code": code},
			Actor:  "project:tillr/agent",
		}, contract.KindCapabilitiesResult, &caps)
		var exitErr *supervisor.AdapterExitError
		if err == nil {
			t.Fatalf("code %d: expected error, got nil", code)
		}
		if !isExitCode(err, code, &exitErr) {
			t.Fatalf("code %d: got %v", code, err)
		}
		cls := contract.ClassifyExit(exitErr.ExitCode)
		if cls.Code != code {
			t.Fatalf("ClassifyExit(%d) = %+v", code, cls)
		}
	}
}

func isExitCode(err error, want int, out **supervisor.AdapterExitError) bool {
	var ae *supervisor.AdapterExitError
	if !errorsAs(err, &ae) {
		return false
	}
	if out != nil {
		*out = ae
	}
	return ae.ExitCode == want
}

func errorsAs(err error, target **supervisor.AdapterExitError) bool {
	for err != nil {
		if x, ok := err.(*supervisor.AdapterExitError); ok {
			*target = x
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestFakeAdapterInMemoryBranchingThreadsAndUnsupportedVersion(t *testing.T) {
	fa := fakeadapter.New()

	// Update FAKE-1 with root comment, then reply to it.
	req1, _ := contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{
		Actor:          "project:tillr/agent",
		ExternalID:     "FAKE-1",
		Status:         contract.StatusNeedsInfo,
		Comment:        "Which OS version?",
		IdempotencyKey: "k1",
	}, contract.EnvelopeOptions{})
	var out1, err1 bytes.Buffer
	if code := fa.RunCLI([]string{contract.OpUpdate}, bytes.NewReader(req1), &out1, &err1); code != contract.ExitOK {
		t.Fatalf("update 1 exit=%d stderr=%s", code, err1.String())
	}
	var ur1 contract.UpdateResult
	if _, err := contract.DecodeEnvelope(out1.Bytes(), contract.KindUpdateResult, &ur1); err != nil {
		t.Fatalf("decode update 1: %v", err)
	}

	req2, _ := contract.EncodeEnvelope(contract.KindUpdateRequest, contract.UpdateRequest{
		Actor:            "user/alice",
		ExternalID:       "FAKE-1",
		Comment:          "Linux 6.8",
		ReplyToCommentID: ur1.CommentID,
		IdempotencyKey:   "k2",
	}, contract.EnvelopeOptions{})
	var out2, err2 bytes.Buffer
	if code := fa.RunCLI([]string{contract.OpUpdate}, bytes.NewReader(req2), &out2, &err2); code != contract.ExitOK {
		t.Fatalf("update 2 exit=%d stderr=%s", code, err2.String())
	}

	getReq, _ := contract.EncodeEnvelope(contract.KindGetRequest, contract.GetRequest{
		ExternalID:      "FAKE-1",
		IncludeComments: true,
		ThreadID:        ur1.CommentID,
	}, contract.EnvelopeOptions{})
	var getOut, getErr bytes.Buffer
	if code := fa.RunCLI([]string{contract.OpGet}, bytes.NewReader(getReq), &getOut, &getErr); code != contract.ExitOK {
		t.Fatalf("get exit=%d stderr=%s", code, getErr.String())
	}
	var gr contract.GetResult
	if _, err := contract.DecodeEnvelope(getOut.Bytes(), contract.KindGetResult, &gr); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if len(gr.Comments) != 2 || gr.Comments[1].ParentCommentID != ur1.CommentID {
		t.Fatalf("unexpected thread comments: %+v", gr.Comments)
	}

	// Unsupported record_version -> ExitIncompatible (3).
	badVer := []byte(`{"record_version":99,"kind":"ticket.adapter.capabilities-request","id":"x","producer":{"system":"tillr","utility":"test","version":"0.1"},"created_at":"2026-12-07T00:00:00Z","payload":{}}`)
	var badOut, badErr bytes.Buffer
	if code := fa.RunCLI([]string{contract.OpCapabilities}, bytes.NewReader(badVer), &badOut, &badErr); code != contract.ExitIncompatible {
		t.Fatalf("bad version exit=%d, want %d", code, contract.ExitIncompatible)
	}
}
