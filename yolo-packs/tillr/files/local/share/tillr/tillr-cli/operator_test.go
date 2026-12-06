package main_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOperatorHelpAndUsageRefusals(t *testing.T) {
	emptyPath := t.TempDir()

	code, stdout, stderr := runWrapper(t, emptyPath, "", "operator", "--help")
	if code != 0 || !strings.Contains(stdout, "contract") || !strings.Contains(stdout, "brief") || stderr != "" {
		t.Fatalf("operator --help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runWrapper(t, emptyPath, "", "operator", "brief", "--help")
	if code != 0 || !strings.Contains(stdout, "brief") || !strings.Contains(stdout, "--json") || stderr != "" {
		t.Fatalf("operator brief --help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runWrapper(t, emptyPath, "", "operator", "contract", "--help")
	if code != 0 || !strings.Contains(stdout, "contract") || !strings.Contains(stdout, "--json") || stderr != "" {
		t.Fatalf("operator contract --help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, argv := range [][]string{
		{"operator"},
		{"operator", "bogus"},
		{"operator", "brief", "extra"},
		{"operator", "brief", "--unknown-flag"},
		{"operator", "brief", "--root", ""},
		{"operator", "contract", "extra"},
		{"operator", "contract", "--unknown-flag"},
	} {
		code, stdout, stderr := runWrapper(t, emptyPath, "", argv...)
		if code != 2 || stdout != "" || stderr == "" {
			t.Fatalf("argv %v: code=%d stdout=%q stderr=%q, want exit 2 on stderr", argv, code, stdout, stderr)
		}
	}
}

func TestOperatorContractJSONAndText(t *testing.T) {
	emptyPath := t.TempDir()

	code1, out1, err1 := runWrapper(t, emptyPath, "", "operator", "contract", "--json")
	if code1 != 0 || err1 != "" {
		t.Fatalf("operator contract --json (1): code=%d stderr=%q", code1, err1)
	}
	code2, out2, err2 := runWrapper(t, emptyPath, "", "operator", "contract", "--json")
	if code2 != 0 || err2 != "" {
		t.Fatalf("operator contract --json (2): code=%d stderr=%q", code2, err2)
	}

	var doc1, doc2 map[string]any
	if err := json.Unmarshal([]byte(out1), &doc1); err != nil {
		t.Fatalf("unmarshal json (1): %v\n%s", err, out1)
	}
	if err := json.Unmarshal([]byte(out2), &doc2); err != nil {
		t.Fatalf("unmarshal json (2): %v\n%s", err, out2)
	}

	ver, ok := doc1["contract_version"].(float64)
	if !ok || int(ver) != 1 {
		t.Fatalf("contract_version = %v, want 1", doc1["contract_version"])
	}
	sha, ok := doc1["tillr_build_sha"].(string)
	if !ok || strings.TrimSpace(sha) == "" {
		t.Fatalf("tillr_build_sha = %v, want non-empty string", doc1["tillr_build_sha"])
	}
	hash1, ok := doc1["content_hash"].(string)
	if !ok || !strings.HasPrefix(hash1, "sha256:") || len(hash1) <= len("sha256:") {
		t.Fatalf("content_hash = %v, want sha256:<hex>", doc1["content_hash"])
	}
	if hash2, _ := doc2["content_hash"].(string); hash1 != hash2 {
		t.Fatalf("content_hash not deterministic: %q != %q", hash1, hash2)
	}

	normativeSections := []string{
		"authority",
		"triage_order",
		"priority_rules",
		"direct_vs_file",
		"owner_escalation",
		"standing_invariants",
	}
	for _, sec := range normativeSections {
		val, exists := doc1[sec]
		if !exists || val == nil {
			t.Fatalf("missing normative section %q in JSON output", sec)
		}
		switch typed := val.(type) {
		case map[string]any:
			if len(typed) == 0 {
				t.Fatalf("normative section %q is empty map", sec)
			}
		case []any:
			if len(typed) == 0 {
				t.Fatalf("normative section %q is empty array", sec)
			}
		default:
			t.Fatalf("normative section %q has unexpected type %T", sec, val)
		}
	}

	codeText, outText, errText := runWrapper(t, emptyPath, "", "operator", "contract")
	if codeText != 0 || errText != "" {
		t.Fatalf("operator contract (text): code=%d stderr=%q", codeText, errText)
	}
	for _, sec := range normativeSections {
		if !strings.Contains(outText, sec) {
			t.Fatalf("text output missing normative section %q:\n%s", sec, outText)
		}
	}
	if !strings.Contains(outText, hash1) {
		t.Fatalf("text output missing content_hash %q", hash1)
	}
}

func TestOperatorContractRepoAndLanguageAgnostic(t *testing.T) {
	emptyPath := t.TempDir()

	codeJSON, outJSON, errJSON := runWrapper(t, emptyPath, "", "operator", "contract", "--json")
	if codeJSON != 0 || errJSON != "" {
		t.Fatalf("operator contract --json: code=%d stderr=%q", codeJSON, errJSON)
	}
	codeText, outText, errText := runWrapper(t, emptyPath, "", "operator", "contract")
	if codeText != 0 || errText != "" {
		t.Fatalf("operator contract: code=%d stderr=%q", codeText, errText)
	}

	forbiddenTokens := []string{
		"go test",
		"*.test",
		"/proc",
		"python",
		"cargo",
		"pytest",
		"rustc",
		"SIGQUIT",
		"/tmp/",
		"/home/",
	}

	for _, output := range []struct {
		name string
		body string
	}{
		{"json", outJSON},
		{"text", outText},
	} {
		lower := strings.ToLower(output.body)
		for _, tok := range forbiddenTokens {
			if strings.Contains(lower, strings.ToLower(tok)) {
				t.Errorf("%s output contains forbidden language/host-specific token %q", output.name, tok)
			}
		}
	}
}
