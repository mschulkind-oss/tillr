package diagnosis

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRunProbeChecksModelCredentialAndTools(t *testing.T) {
	t.Parallel()

	okSpec := ProbeSpec{
		InputsHash: "ih-ok",
		Model:      "anthropic/claude-sonnet-4",
		Provider:   "run-pi",
		EnvKeys:    []string{"ANTHROPIC_API_KEY"},
		Tools:      []string{"run-pi"},
		ResolveModel: func(provider, model string) error {
			return nil
		},
		HasEnv: func(key string) bool {
			return key == "ANTHROPIC_API_KEY"
		},
		LookPath: func(tool string) (string, error) {
			return "/usr/local/bin/" + tool, nil
		},
	}
	if res := RunProbe(okSpec); !res.Passed {
		t.Fatalf("expected valid spec to pass, got %+v", res)
	}

	// Empty model fails.
	emptyModel := okSpec
	emptyModel.Model = ""
	res := RunProbe(emptyModel)
	if res.Passed || res.Cause == "" || res.QuotedEvidence == "" || len(res.ImplicatedInputs) == 0 || res.ClearingCondition == "" || res.Remedy == "" {
		t.Fatalf("empty model should produce complete failure, got %+v", res)
	}

	// Example placeholder model fails.
	placeholderModel := okSpec
	placeholderModel.Model = "example-vendor/model-placeholder"
	if res := RunProbe(placeholderModel); res.Passed {
		t.Fatal("example placeholder model must fail")
	}

	// Custom ResolveModel error fails.
	badModel := okSpec
	badModel.ResolveModel = func(_, _ string) error { return errors.New("unknown model profile") }
	if res := RunProbe(badModel); res.Passed || !strings.Contains(res.QuotedEvidence, "unknown model profile") {
		t.Fatalf("expected ResolveModel error in QuotedEvidence, got %+v", res)
	}

	// Missing credential fails, and secret values are never checked/logged/stored.
	secretVal := "sk-ant-super-secret-value-999"
	missingEnv := okSpec
	missingEnv.HasEnv = func(string) bool { return false }
	res = RunProbe(missingEnv)
	if res.Passed || !strings.Contains(res.Cause, "ANTHROPIC_API_KEY") {
		t.Fatalf("expected missing ANTHROPIC_API_KEY failure, got %+v", res)
	}
	if strings.Contains(res.Cause, secretVal) || strings.Contains(res.QuotedEvidence, secretVal) || strings.Contains(res.Remedy, secretVal) {
		t.Fatal("probe result must never contain env values")
	}

	// Missing tool fails.
	missingTool := okSpec
	missingTool.LookPath = func(tool string) (string, error) {
		return "", errors.New("executable file not found in $PATH")
	}
	res = RunProbe(missingTool)
	if res.Passed || !strings.Contains(res.Cause, "run-pi") || !strings.Contains(res.QuotedEvidence, "executable file not found") {
		t.Fatalf("expected missing tool failure, got %+v", res)
	}
}

func TestRunProbeRelativeToolInRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rel := filepath.Join("bin", "my-adapter")
	abs := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := RunProbe(ProbeSpec{
		InputsHash: "ih-rel",
		Model:      "model-x",
		Provider:   "my-adapter",
		Tools:      []string{rel},
		Root:       root,
	})
	if !res.Passed {
		t.Fatalf("expected relative executable tool in Root to pass, got %+v", res)
	}
}

func TestRunProbeResolvesBuiltinAdapterViaInstallRoot(t *testing.T) {
	installRoot := t.TempDir()
	piAdapter := filepath.Join(installRoot, "tillr-run", "backends", "pi", "run-pi")
	if err := os.MkdirAll(filepath.Dir(piAdapter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(piAdapter, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_INSTALL_ROOT", installRoot)

	res := RunProbe(ProbeSpec{
		InputsHash: "ih-builtin",
		Model:      "anthropic/claude-sonnet-4",
		Provider:   "run-pi",
		Tools:      []string{"run-pi"},
		HasEnv:     func(key string) bool { return key == "ANTHROPIC_API_KEY" },
	})
	if !res.Passed {
		t.Fatalf("expected built-in adapter run-pi to resolve via TILLR_INSTALL_ROOT, got %+v", res)
	}
}

func TestProbeCacheUnseenAndT3Reprobe(t *testing.T) {
	t.Parallel()
	cache := NewProbeCache()
	calls := 0
	passing := true
	fn := func(spec ProbeSpec) ProbeResult {
		calls++
		if !passing {
			return failProbe(spec.InputsHash, "missing cred", "env key X missing", []string{"env_keys"}, "field:env_key_X@missing", "export X")
		}
		return ProbeResult{Passed: true, InputsHash: spec.InputsHash}
	}

	spec1 := ProbeSpec{InputsHash: "ih-1", Model: "m1"}
	if r := cache.CheckUnseen(spec1, fn); !r.Passed || calls != 1 {
		t.Fatalf("first unseen check: passed=%v calls=%d, want true, 1", r.Passed, calls)
	}
	if r := cache.CheckUnseen(spec1, fn); !r.Passed || calls != 1 {
		t.Fatalf("cached check should not re-run: passed=%v calls=%d, want true, 1", r.Passed, calls)
	}

	spec2 := ProbeSpec{InputsHash: "ih-2", Model: "m2"}
	if r := cache.CheckUnseen(spec2, fn); !r.Passed || calls != 2 {
		t.Fatalf("second unseen hash should probe: passed=%v calls=%d, want true, 2", r.Passed, calls)
	}

	// When T3 trips on ih-1, CheckOnT3 re-probes once even though ih-1 was cached.
	passing = false
	res, ran := cache.CheckOnT3("fp-t3", spec1, fn)
	if !ran || res.Passed || calls != 3 {
		t.Fatalf("T3 re-probe: ran=%v passed=%v calls=%d, want true, false, 3", ran, res.Passed, calls)
	}
	// A second CheckOnT3 for the same (t3FP, ih-1) does not re-probe.
	if _, ran := cache.CheckOnT3("fp-t3", spec1, fn); ran || calls != 3 {
		t.Fatalf("duplicate T3 re-probe should be skipped: ran=%v calls=%d", ran, calls)
	}
}

func TestRecordProbeFailureTxWritesCompleteTicket(t *testing.T) {
	t.Parallel()
	_ = event.Register(diagnosisTicketOpenedKind, "drain")
	_ = event.Register(diagnosisTicketUpdatedKind, "drain")
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	res := RunProbe(ProbeSpec{
		InputsHash: "ih-bad",
		Model:      "anthropic/claude-sonnet-4",
		Provider:   "run-pi",
		HasEnv:     func(string) bool { return false },
		LookPath:   func(string) (string, error) { return "/bin/true", nil },
	})
	if res.Passed {
		t.Fatal("expected probe failure")
	}

	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		fp, err := RecordProbeFailureTx(tx, "item-1", "sess-1", res, now)
		if err != nil {
			return err
		}
		if fp != res.Fingerprint {
			t.Fatalf("returned fp=%q, want %q", fp, res.Fingerprint)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var status, cause, evidence, implicated, clearing, remedy, ih string
		if err := r.QueryRow(
			`SELECT status, cause, quoted_evidence, implicated_inputs, clearing_condition, remedy, inputs_hash FROM diagnosis_tickets WHERE fingerprint = ?`,
			res.Fingerprint,
		).Scan(&status, &cause, &evidence, &implicated, &clearing, &remedy, &ih); err != nil {
			return err
		}
		if status != TicketStatusOpen || cause == "" || evidence == "" || implicated == "" || clearing == "" || remedy == "" || ih != "ih-bad" {
			t.Fatalf("incomplete ticket: status=%q cause=%q evidence=%q implicated=%q clearing=%q remedy=%q ih=%q", status, cause, evidence, implicated, clearing, remedy, ih)
		}
		var evCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, diagnosisTicketOpenedKind, "item-1").Scan(&evCount); err != nil {
			return err
		}
		if evCount != 1 {
			t.Fatalf("diagnosis-ticket-opened events = %d, want 1", evCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
