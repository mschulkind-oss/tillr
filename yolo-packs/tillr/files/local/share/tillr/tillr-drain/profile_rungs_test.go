package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/settings"
)

// profileDoc is a minimal valid policy; extra is spliced in as additional top-level keys.
func profileDoc(extra string) string {
	return `{` + extra + `"default_backend":"b","backends":{"b":{"adapter":"run-pi","model":"m","effort":"low"}}}`
}

func rungFixture(t *testing.T) (root, cfg string) {
	t.Helper()
	root, cfg = t.TempDir(), t.TempDir()
	t.Setenv("TILLR_CONFIG_DIR", cfg)
	for _, k := range []string{"TILLR_DRAIN_POLICY", "TILLR_DRAIN_PROFILE", "TILLR_DRAIN_PROFILES"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	return root, cfg
}

func writeCfg(t *testing.T, cfg, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cfg, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveSoleProfileRung(t *testing.T) {
	root, cfg := rungFixture(t)
	writeCfg(t, cfg, "backend-policy.mine.json", profileDoc(""))
	ref, names, _, src, _, skipped, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if src != sourceSoleProfile || len(names) != 1 || names[0] != "mine" || filepath.Base(ref) != "backend-policy.mine.json" {
		t.Fatalf("got ref=%q names=%v src=%q", ref, names, src)
	}
	if len(skipped) != 5 {
		t.Fatalf("skipped = %v, want the five rungs above sole-profile", skipped)
	}
	line := policyStartLine(ref, src, "", skipped)
	if !strings.Contains(line, "chosen by sole-profile") || !strings.Contains(line, "skipped rungs:") {
		t.Fatalf("start line = %q", line)
	}
}

func TestResolveSoleProfileSkipsHeldExampleAndAmbiguous(t *testing.T) {
	root, cfg := rungFixture(t)
	writeCfg(t, cfg, "backend-policy.held.json", profileDoc(`"hold":{"reason":"waits","depends_on":["x"]},`))
	writeCfg(t, cfg, "backend-policy.spec.json", profileDoc(`"example":true,`))
	_, _, _, _, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err == nil || !strings.Contains(err.Error(), "no usable backend policy") || !strings.Contains(err.Error(), "none ready") {
		t.Fatalf("no ready profile: err = %v", err)
	}
	writeCfg(t, cfg, "backend-policy.a.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.b.json", profileDoc(""))
	_, _, _, _, _, _, err = resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err == nil || !strings.Contains(err.Error(), "2 ready profiles") {
		t.Fatalf("two ready profiles must skip the rung: err = %v", err)
	}
}

func TestResolveUserDefaultRung(t *testing.T) {
	root, cfg := rungFixture(t)
	writeCfg(t, cfg, "backend-policy.a.json", profileDoc(""))
	writeCfg(t, cfg, "backend-policy.b.json", profileDoc(""))
	writeCfg(t, cfg, "drain.json", `{"profiles":["b","a"]}`)
	ref, names, refs, src, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if src != sourceUserDefault || strings.Join(names, ",") != "b,a" || len(refs) != 2 || filepath.Base(ref) != "backend-policy.b.json" {
		t.Fatalf("got ref=%q names=%v src=%q", ref, names, src)
	}
	writeCfg(t, cfg, "drain.json", `{"profile":"a"}`)
	if _, names, _, _, _, _, err = resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{}); err != nil || names[0] != "a" {
		t.Fatalf("profile form: names=%v err=%v", names, err)
	}
	writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":5,"express_lanes":2}`)
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeCfg(t, filepath.Join(root, "config", "tillr"), "backend-policy.json", profileDoc(""))
	if _, names, _, src, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{}); err != nil || src != sourceBuiltinDefault || len(names) != 0 {
		t.Fatalf("lane-only user defaults must not select a profile: names=%v src=%q err=%v", names, src, err)
	}
}

func TestResolveUserDefaultRungRefuses(t *testing.T) {
	cases := map[string]string{
		"malformed":           `{`,
		"unknown key":         `{"profil":"a"}`,
		"both":                `{"profile":"a","profiles":["a"]}`,
		"missing":             `{"profile":"nope"}`,
		"held":                `{"profile":"held"}`,
		"example":             `{"profile":"spec"}`,
		"empty":               `{}`,
		"lane alias conflict": `{"lanes":2,"ordinary_lanes":3}`,
		"negative lane":       `{"express_lanes":-1}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			root, cfg := rungFixture(t)
			writeCfg(t, cfg, "backend-policy.a.json", profileDoc(""))
			writeCfg(t, cfg, "backend-policy.held.json", profileDoc(`"hold":{"reason":"waits"},`))
			writeCfg(t, cfg, "backend-policy.spec.json", profileDoc(`"example":true,`))
			writeCfg(t, cfg, "drain.json", doc)
			_, _, _, _, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
			if err == nil || !strings.Contains(err.Error(), "rungs checked") {
				t.Fatalf("err = %v, want a refusal carrying the rung report", err)
			}
		})
	}
}

func TestResolveRungsWorkOnReadOnlyConfigDir(t *testing.T) {
	root, cfg := rungFixture(t)
	writeCfg(t, cfg, "backend-policy.mine.json", profileDoc(""))
	if err := os.Chmod(cfg, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cfg, 0o755) })
	if _, _, _, src, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{}); err != nil || src != sourceSoleProfile {
		t.Fatalf("read-only config dir: src=%q err=%v", src, err)
	}
}

func TestResolveBuiltInDefaultWhenNoProfiles(t *testing.T) {
	root, _ := rungFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := filepath.Join(root, "config", "tillr", "backend-policy.json")
	if err := os.WriteFile(def, []byte(profileDoc("")), 0o644); err != nil {
		t.Fatal(err)
	}
	ref, _, _, src, _, skipped, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err != nil || ref != def || src != sourceBuiltinDefault || len(skipped) != 6 {
		t.Fatalf("ref=%q src=%q skipped=%v err=%v", ref, src, skipped, err)
	}
}

func TestRefuseDispatchHeldAndExample(t *testing.T) {
	held, err := policy.DecodePolicy("held.json", []byte(profileDoc(`"hold":{"reason":"needs quota","depends_on":["OQ-1"]},`)))
	if err != nil {
		t.Fatal(err)
	}
	err = held.RefuseDispatch(`profile "claude-sub"`)
	if err == nil || !strings.Contains(err.Error(), "needs quota") || !strings.Contains(err.Error(), "OQ-1") {
		t.Fatalf("held refusal = %v", err)
	}
	ex, err := policy.DecodePolicy("ex.json", []byte(profileDoc(`"example":true,`)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ex.RefuseDispatch("policy ex.json"); err == nil || !strings.Contains(err.Error(), "example") {
		t.Fatalf("example refusal = %v", err)
	}
	if _, err := policy.DecodePolicy("bad.json", []byte(profileDoc(`"hold":{"reason":""},`))); err == nil || !strings.Contains(err.Error(), "hold.reason") {
		t.Fatalf("empty hold.reason must be refused, got %v", err)
	}
	sum, _ := policy.DecodePolicy("s.json", []byte(profileDoc(`"about":"long","summary":"short",`)))
	about, _ := policy.DecodePolicy("a.json", []byte(profileDoc(`"about":"long",`)))
	if sum.EffectiveSummary() != "short" || about.EffectiveSummary() != "long" {
		t.Fatalf("EffectiveSummary = %q / %q", sum.EffectiveSummary(), about.EffectiveSummary())
	}
}

func TestRefusalsCarryTheRungReport(t *testing.T) {
	t.Run("example repository file", func(t *testing.T) {
		root, _ := rungFixture(t)
		if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "config", "tillr", "backend-policy.json"), []byte(profileDoc(`"example":true,`)), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, _, _, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), "example policy") || !strings.Contains(err.Error(), "7. <root>/config/tillr/backend-policy.json: refused") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("held profile from the environment", func(t *testing.T) {
		root, cfg := rungFixture(t)
		writeCfg(t, cfg, "backend-policy.h.json", profileDoc(`"hold":{"reason":"waits"},`))
		t.Setenv("TILLR_DRAIN_PROFILES", "h")
		_, _, _, _, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), "waits") || !strings.Contains(err.Error(), "4. environment (TILLR_DRAIN_POLICY") || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "5. <config-dir>/drain.json: not consulted") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing command-line profile marks the command line", func(t *testing.T) {
		root, _ := rungFixture(t)
		_, _, _, _, _, _, err := resolvePolicyAndProfileOptions(root, map[string]bool{"profile": true}, "", "nosuch", "", settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), "1. command line (--policy, --profiles, --profile): refused") || !strings.Contains(err.Error(), "not consulted") {
			t.Fatalf("err = %v", err)
		}
	})
}
