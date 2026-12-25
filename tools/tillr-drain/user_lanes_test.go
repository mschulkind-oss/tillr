package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

// Each case starts with the lane variables unset: TestMain removes them before any test runs,
// and t.Setenv restores them after each set.

func TestUserLaneDefaultPrecedence(t *testing.T) {
	t.Run("drain.json rung", func(t *testing.T) {
		_, cfg := rungFixture(t)
		writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":6}`)
		lim, _, src, detail, err := resolveLaneLimitOptions(map[string]bool{}, -1, -1, settings.Settings{})
		if err != nil || lim != 6 || src != sourceUserDefault || !strings.HasSuffix(detail, "drain.json ordinary_lanes") {
			t.Fatalf("drain.json rung: lim=%d src=%q detail=%q err=%v", lim, src, detail, err)
		}
	})
	t.Run("env outranks drain.json", func(t *testing.T) {
		_, cfg := rungFixture(t)
		writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":6}`)
		t.Setenv("TILLR_DRAIN_LANES", "3")
		if lim, _, src, _, _ := resolveLaneLimitOptions(map[string]bool{}, -1, -1, settings.Settings{}); lim != 3 || src != sourceEnv {
			t.Fatalf("env must outrank drain.json: lim=%d src=%q", lim, src)
		}
	})
	t.Run(".tillr.toml and CLI outrank drain.json", func(t *testing.T) {
		_, cfg := rungFixture(t)
		writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":6}`)
		s := settings.Settings{}
		s.Drain.MaxAgents, s.Drain.MaxAgentsSet = 5, true
		if lim, _, src, _, _ := resolveLaneLimitOptions(map[string]bool{}, -1, -1, s); lim != 5 || src != sourceSettings {
			t.Fatalf(".tillr.toml must outrank drain.json: lim=%d src=%q", lim, src)
		}
		if lim, _, src, _, _ := resolveLaneLimitOptions(map[string]bool{"max-agents": true}, 7, -1, s); lim != 7 || src != sourceOption {
			t.Fatalf("CLI must outrank everything: lim=%d src=%q", lim, src)
		}
	})
	t.Run("empty object refuses naming the file", func(t *testing.T) {
		_, cfg := rungFixture(t)
		writeCfg(t, cfg, "drain.json", `{}`)
		if _, _, _, _, err := resolveLaneLimitOptions(map[string]bool{}, -1, -1, settings.Settings{}); err == nil || !strings.Contains(err.Error(), "drain.json") {
			t.Fatalf("empty drain.json must refuse naming the file, got %v", err)
		}
	})
}

func TestUserLaneDefaultZeroAndNegative(t *testing.T) {
	_, cfg := rungFixture(t)

	writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":0,"express_lanes":0}`)
	lim, _, src, _, err := resolveLaneLimitOptions(map[string]bool{}, -1, -1, settings.Settings{})
	if err != nil || lim != 0 || src != sourceUserDefault {
		t.Fatalf("zero ordinary_lanes: lim=%d src=%q err=%v", lim, src, err)
	}
	if ord, exp, _, err := readUserLaneDefaults(); err != nil || ord == nil || exp == nil || *ord != 0 || *exp != 0 {
		t.Fatalf("zero express_lanes must read as set: ord=%v exp=%v err=%v", ord, exp, err)
	}

	for _, doc := range []string{`{"ordinary_lanes":-1}`, `{"express_lanes":-2}`} {
		writeCfg(t, cfg, "drain.json", doc)
		_, _, _, _, err := resolveLaneLimitOptions(map[string]bool{}, -1, -1, settings.Settings{})
		if err == nil || !strings.Contains(err.Error(), "drain.json") || !strings.Contains(err.Error(), "nonnegative") {
			t.Fatalf("%s: negative count must refuse naming the source, got %v", doc, err)
		}
	}
}

func TestLaneOnlyDrainJSONSkipsPolicyRung(t *testing.T) {
	root, cfg := rungFixture(t)
	writeCfg(t, cfg, "backend-policy.mine.json", profileDoc(""))
	writeCfg(t, cfg, "drain.json", `{"express_lanes":1}`)
	ref, names, _, src, _, skipped, err := resolvePolicyAndProfileOptions(root, map[string]bool{}, "", "", "", settings.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if src != sourceSoleProfile || len(names) > 1 || filepath.Base(ref) != "backend-policy.mine.json" || len(skipped) == 0 {
		t.Fatalf("lane-only drain.json must skip the policy rung: src=%q ref=%q skipped=%v", src, ref, skipped)
	}
}

func TestExpressFallbackPrecedenceAndZero(t *testing.T) {
	_, cfg := rungFixture(t)

	if v, _, _, err := resolveExpressFallback(settings.Settings{}); err != nil || v != nil {
		t.Fatalf("unset express must leave the ratio default: v=%v err=%v", v, err)
	}

	writeCfg(t, cfg, "drain.json", `{"express_lanes":4}`)
	if v, src, detail, err := resolveExpressFallback(settings.Settings{}); err != nil || v == nil || *v != 4 || src != sourceUserDefault || !strings.HasSuffix(detail, "express_lanes") {
		t.Fatalf("drain.json express: v=%v src=%q detail=%q err=%v", v, src, detail, err)
	}

	t.Setenv("TILLR_DRAIN_EXPRESS_LANES", "0")
	if v, src, _, err := resolveExpressFallback(settings.Settings{}); err != nil || v == nil || *v != 0 || src != sourceEnv {
		t.Fatalf("env zero must bind over drain.json: v=%v src=%q err=%v", v, src, err)
	}

	t.Setenv("TILLR_DRAIN_EXPRESS_LANES", "-1")
	if _, _, _, err := resolveExpressFallback(settings.Settings{}); err == nil || !strings.Contains(err.Error(), "TILLR_DRAIN_EXPRESS_LANES") {
		t.Fatalf("negative env must refuse naming the variable, got %v", err)
	}

	t.Setenv("TILLR_DRAIN_EXPRESS_LANES", "2")
	s := settings.Settings{}
	s.Lanes.Express = 3
	if v, _, _, err := resolveExpressFallback(s); err != nil || v != nil {
		t.Fatalf("[lanes] express must outrank env and drain.json: v=%v err=%v", v, err)
	}
}

func TestExpressFallbackReadSurface(t *testing.T) {
	root, cfg := rungFixture(t)
	_, storePath := configFixture(t)
	writeCfg(t, cfg, "drain.json", `{"ordinary_lanes":4,"express_lanes":0}`)

	by := configJSON(t, root, storePath)
	if got := by["ordinary_lanes"]; got.Source != sourceUserDefault || asInt(got.Value) != 4 {
		t.Fatalf("config ordinary_lanes = %+v, want 4 from drain.json", got)
	}
	if got := by["express_lanes"]; got.Source != sourceUserDefault || asInt(got.Value) != 0 {
		t.Fatalf("config express_lanes = %+v, want 0 from drain.json", got)
	}
}
