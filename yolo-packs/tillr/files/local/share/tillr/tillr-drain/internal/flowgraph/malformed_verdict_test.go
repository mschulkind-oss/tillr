package flowgraph

import (
	"errors"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
)

func TestMalformedConflictVerdictPromptNamesContradictionFields(t *testing.T) {
	prompt := MalformedConflictVerdictPrompt("/out/verdict", errors.New("unknown field \"message\""))
	for _, field := range []string{"category", "path", "claim", "checked", "symbol_or_key", "actual"} {
		if !strings.Contains(prompt, field) {
			t.Fatalf("prompt does not name contradictions field %q: %s", field, prompt)
		}
	}
	if !strings.Contains(prompt, "no other field") {
		t.Fatalf("prompt does not forbid extra fields: %s", prompt)
	}
	if !strings.Contains(prompt, "message") {
		t.Fatalf("prompt does not name the unknown field message as forbidden: %s", prompt)
	}
	if strings.Contains(prompt, "artifacts/verdict") {
		t.Fatalf("prompt names the relative artifacts/verdict path the read-only checkout refuses: %s", prompt)
	}
	if !strings.Contains(prompt, "/out/verdict") {
		t.Fatalf("prompt does not name the absolute verdict path: %s", prompt)
	}
	if !strings.Contains(prompt, "unknown field") {
		t.Fatalf("prompt does not carry the decoder error: %s", prompt)
	}
}

// The prompt's field list must agree with what conflictcheck.ValidateVerdict enforces:
// a contradiction carrying exactly the named fields is accepted, and one carrying an
// extra field such as message is refused.
func TestMalformedConflictVerdictPromptMatchesValidator(t *testing.T) {
	in := conflictcheck.Inputs{}
	valid := `{"verdict":"contradiction","read_paths":[],"contradictions":[{"category":"missing-path","path":"docs/design/example.md","claim":"claim","checked":"checked","symbol_or_key":"key","actual":"actual"}]}`
	if _, err := conflictcheck.ValidateVerdict([]byte(valid), in); err != nil {
		t.Fatalf("validator refused the exact prompt field set: %v", err)
	}
	extra := `{"verdict":"contradiction","read_paths":[],"contradictions":[{"category":"missing-path","path":"docs/design/example.md","claim":"claim","checked":"checked","symbol_or_key":"key","actual":"actual","message":"x"}]}`
	if _, err := conflictcheck.ValidateVerdict([]byte(extra), in); err == nil {
		t.Fatalf("validator accepted a contradiction with the extra field message that the prompt forbids")
	}
	prompt := MalformedConflictVerdictPrompt("/out/verdict", errors.New("x"))
	for _, field := range []string{"category", "path", "claim", "checked", "symbol_or_key", "actual"} {
		if !strings.Contains(valid, "\""+field+"\"") {
			t.Fatalf("valid fixture missing field %q", field)
		}
		if !strings.Contains(prompt, field) {
			t.Fatalf("prompt missing field %q that the validator requires", field)
		}
	}
}
