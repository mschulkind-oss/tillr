package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRedactProbeSecrets(t *testing.T) {
	t.Parallel()
	secrets := []string{
		"Authorization: Bearer abc123def456", "Bearer abcdefgh12345", "Basic dXNlcjpwYXNz1234",
		"sk-ant-api03-abcdefghijkl", "https://user:hunter2@example.com/x", "Cookie: session=zzz999",
		"Set-Cookie: sid=qqq888; Path=/", "ANTHROPIC_API_KEY=topsecretvalue", `{"api_key": "topsecretvalue"}`,
		"password=hunter2hunter2",
	}
	for _, in := range secrets {
		got := RedactCredentials("before " + in + " after")
		for _, leak := range []string{"abc123def456", "abcdefgh12345", "dXNlcjpwYXNz1234", "abcdefghijkl", "hunter2", "zzz999", "qqq888", "topsecretvalue"} {
			if strings.Contains(got, leak) {
				t.Errorf("%q leaked %q: %q", in, leak, got)
			}
		}
	}
}

func TestProbeSummaryOneLineCapped(t *testing.T) {
	t.Parallel()
	got := ProbeSummary("a\nb\r\n  c " + strings.Repeat("é", 400))
	if strings.ContainsAny(got, "\r\n") || len(got) > ProbeSummaryLimit || !utf8.ValidString(got) {
		t.Fatalf("bad summary len=%d", len(got))
	}
}

func TestProbeOutputTruncatesAt64KiB(t *testing.T) {
	t.Parallel()
	var b limitedBuffer
	for i := 0; i < 100; i++ {
		_, _ = b.Write([]byte(strings.Repeat("x", 1000)))
	}
	if b.buf.Len() != ProbeOutputLimit || !b.truncated {
		t.Fatalf("len=%d truncated=%v", b.buf.Len(), b.truncated)
	}
}

func TestProbeEvidenceFileIsOwnerOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p, err := WriteProbeEvidence(root, "a/b", time.Now(), []byte("token=abcdefghijk"))
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	di, _ := os.Stat(filepath.Dir(p))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes %v %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "abcdefghijk") {
		t.Fatalf("evidence leaked: %s", b)
	}
}

func TestLegacyBackendProbeEventsStayReadable(t *testing.T) {
	t.Parallel()
	var legacy BackendProbePayload
	if err := json.Unmarshal([]byte(`{"success":true}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if !legacy.Success || legacy.Trigger != "" || legacy.ClosingOutcomeSeq != 0 {
		t.Fatalf("legacy success event decoded as %+v", legacy)
	}
	raw, err := json.Marshal(BackendProbePayload{Success: true, Trigger: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if v, ok := top["success"].(bool); !ok || !v {
		t.Fatalf("top-level success must stay a bool: %s", raw)
	}
}
