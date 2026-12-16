package cred

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCredLoadRequiresMode0600(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "credentials.toml")
	writeFile(t, p, "[slots.chart_api]\nsource = \"env:CHART_API_TOKEN\"\n", 0o644)
	_, err := Load(p)
	if CodeOf(err) != CodeMode {
		t.Fatalf("want mode error, got %v", err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if f.Slots["chart_api"].Source != "env:CHART_API_TOKEN" {
		t.Fatalf("unexpected slots %+v", f.Slots)
	}
}

func TestCredRejectsUnknownKeysAndBadPointers(t *testing.T) {
	cases := map[string]string{
		"unknown key":      "[slots.a]\nsource = \"env:A_B\"\nbogus = 1\n",
		"bad env name":     "[slots.a]\nsource = \"env:lower_case\"\n",
		"bad slot name":    "[slots.Bad-Slot]\nsource = \"env:A_B\"\n",
		"unknown source":   "[slots.a]\nsource = \"vault:x\"\n",
		"helper no argv":   "[slots.a]\nsource = \"helper\"\n",
		"bad timeout":      "[slots.a]\nsource = \"helper\"\nargv = [\"x\"]\nhelper_timeout = \"soon\"\n",
		"argv on env slot": "[slots.a]\nsource = \"env:A_B\"\nargv = [\"x\"]\n",
	}
	for name, body := range cases {
		if _, err := Parse("credentials.toml", []byte(body)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestCredEnvPointerResolves(t *testing.T) {
	t.Setenv("CRED_TEST_OK_VAR", "value-one")
	v, err := Resolve(context.Background(), "a", Slot{Source: "env:CRED_TEST_OK_VAR"})
	if err != nil || v != "value-one" {
		t.Fatalf("got %q, %v", v, err)
	}
	_, err = Resolve(context.Background(), "a", Slot{Source: "env:CRED_TEST_UNSET_VAR_XYZ"})
	if CodeOf(err) != CodeEnvUnset {
		t.Fatalf("want env_unset, got %v", err)
	}
}

func TestCredFilePointerRequires0600(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "token")
	writeFile(t, secret, "file-value\n", 0o644)
	s := Slot{Source: "file:" + secret}
	if _, err := Resolve(context.Background(), "a", s); CodeOf(err) != CodeMode {
		t.Fatalf("want mode error for 0644, got %v", err)
	}
	if err := os.Chmod(secret, 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := Resolve(context.Background(), "a", s)
	if err != nil || v != "file-value" {
		t.Fatalf("got %q, %v", v, err)
	}
}

func TestCredHelperJSONAndFailures(t *testing.T) {
	ctx := context.Background()
	ok := Slot{Source: "helper", Argv: []string{"sh", "-c", `printf '{"value":"helper-value"}'`}}
	v, err := Resolve(ctx, "a", ok)
	if err != nil || v != "helper-value" {
		t.Fatalf("got %q, %v", v, err)
	}
	if d, _ := HelperTimeout(ok); d != 10*time.Second {
		t.Fatalf("default helper timeout = %s", d)
	}

	slow := Slot{Source: "helper", Argv: []string{"sh", "-c", "sleep 5"}, HelperTimeout: "100ms"}
	if _, err := Resolve(ctx, "a", slow); CodeOf(err) != CodeHelperTimeout {
		t.Fatalf("want helper_timeout, got %v", err)
	}

	bad := Slot{Source: "helper", Argv: []string{"sh", "-c", "echo 'not json'"}}
	if _, err := Resolve(ctx, "a", bad); CodeOf(err) != CodeHelperOutput {
		t.Fatalf("want helper_output, got %v", err)
	}

	failing := Slot{Source: "helper", Argv: []string{"sh", "-c", "echo 'LEAKED-SECRET-TEXT' >&2; exit 3"}}
	_, err = Resolve(ctx, "a", failing)
	if CodeOf(err) != CodeHelperFailed || strings.Contains(err.Error(), "LEAKED") {
		t.Fatalf("want secret-safe helper_failed, got %v", err)
	}
}

func TestCredLiteralSecretRefusal(t *testing.T) {
	values := []string{
		"ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"github_pat_11AAAAAA_x",
		"sk-proj-abcdef123456",
		"AKIAIOSFODNN7EXAMPLE",
		"xoxb-123-456-abc",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE",
	}
	for _, v := range values {
		body := "[slots.a]\nsource = \"env:A_B\"\n[slots.b]\nsource = \"" + strings.ReplaceAll(v, "\n", `\n`) + "\"\n"
		_, err := Parse("credentials.toml", []byte(body))
		if CodeOf(err) != CodeLiteralSecret {
			t.Errorf("value %q: want literal_secret, got %v", v, err)
		}
		if err != nil && !strings.Contains(err.Error(), "pointer") {
			t.Errorf("error should direct caller to a pointer: %v", err)
		}
		if err != nil && strings.Contains(err.Error(), v) {
			t.Errorf("error must not echo the secret value")
		}
	}
	if err := refuseLiteralSlot("a", Slot{Source: "ghp_literalvalue123456"}); CodeOf(err) != CodeLiteralSecret {
		t.Fatalf("AddPointer input not refused: %v", err)
	}
	if err := RefuseLiteralSecrets("pack.toml", []byte("[pack]\ndescription = \"risk-free words\"\nname = \"ok\"\n")); err != nil {
		// "risk-free" must not trip the sk- rule because it is not at a token start.
		t.Fatalf("false positive: %v", err)
	}
}

func TestCredAddPointerWrites0600(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "credentials.toml")
	if err := AddPointer(p, "chart_api", Slot{Source: "env:CHART_API_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	if err := AddPointer(p, "other", Slot{Source: "env:OTHER_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil || len(f.Slots) != 2 {
		t.Fatalf("reload: %+v, %v", f, err)
	}
	if err := AddPointer(p, "leak", Slot{Source: "sk-literal-value"}); CodeOf(err) != CodeLiteralSecret {
		t.Fatalf("want literal refusal, got %v", err)
	}
}

func TestEnvScrubStripsAmbientSecrets(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin", "GITHUB_TOKEN=a", "OPENAI_API_KEY=b", "AWS_SECRET_ACCESS_KEY=c",
		"DB_PASSWORD=d", "SSH_PRIVATE_KEY=e", "MY_CREDENTIAL=f", "HOME=/home/x",
	}
	got := ScrubbedEnv(inherited)
	if strings.Join(got, " ") != "PATH=/usr/bin HOME=/home/x" {
		t.Fatalf("scrubbed = %v", got)
	}
}

func TestEnvScrubInjectsOnlyRequiredBoundSlots(t *testing.T) {
	t.Setenv("ENVSCRUB_CHART_SRC", "chart-value")
	t.Setenv("ENVSCRUB_OTHER_SRC", "other-value")
	f := File{Slots: map[string]Slot{
		"chart_api": {Source: "env:ENVSCRUB_CHART_SRC"},
		"unused":    {Source: "env:ENVSCRUB_OTHER_SRC"},
	}}
	inherited := []string{"PATH=/bin", "GITHUB_TOKEN=ambient"}
	env, secrets, err := BuildEnv(context.Background(), inherited, []string{"chart_api"}, f)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "CHART_API=chart-value") {
		t.Fatalf("required slot not injected: %v", env)
	}
	if strings.Contains(joined, "GITHUB_TOKEN") || strings.Contains(joined, "other-value") || strings.Contains(joined, "UNUSED") {
		t.Fatalf("leaked ambient or unrequired values: %v", env)
	}
	if len(secrets) != 1 || secrets[0] != "chart-value" {
		t.Fatalf("secrets = %v", secrets)
	}
	if _, _, err := BuildEnv(context.Background(), inherited, []string{"missing"}, f); CodeOf(err) != CodeUnbound {
		t.Fatalf("want unbound_slot, got %v", err)
	}
}

func TestRedactReplacesResolvedSecrets(t *testing.T) {
	out := Redact("token=abc123 and long abc123456 leaked", []string{"abc123", "abc123456", ""})
	if strings.Contains(out, "abc123") || !strings.Contains(out, RedactedMarker) {
		t.Fatalf("not redacted: %q", out)
	}
	if got := Redact("plain", nil); got != "plain" {
		t.Fatalf("no-op redact changed text: %q", got)
	}
}
