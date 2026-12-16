package pack_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/pack"
)

// itemByName returns the resolved item of kind with the given qualified name.
func itemByName(t *testing.T, g *pack.ResolvedGraph, kind pack.ItemKind, qualified string) pack.Item {
	t.Helper()
	for _, it := range g.Items {
		if it.Kind == kind && it.Qualified == qualified {
			return it
		}
	}
	t.Fatalf("no %s item %q in %+v", kind, qualified, g.Items)
	return pack.Item{}
}

// writePortablePacks lays out root -> {dep_a, dep_b} with identically named items.
func writePortablePacks(t *testing.T, base string) string {
	t.Helper()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(base, "dep_a", "pack.toml"), "[pack]\nname = \"dep-a\"\nschema = 1\n[defaults]\ncheck_timeout = \"7m\"\n")
	writeFile(t, filepath.Join(base, "dep_a", "loops", "review.toml"), "workflow = \"review\"\nversion = 1\nseat = \"review\"\n")
	writeFile(t, filepath.Join(base, "dep_a", "escalation", "default.toml"), "schema = 1\n[ladder.default]\nrungs = [\"worker\", \"owner\"]\noptional_rungs = []\n")
	writeFile(t, filepath.Join(base, "dep_a", "checks", "lint.json"), "{\"command\": [\"lint\"]}\n")
	writeFile(t, filepath.Join(base, "dep_b", "pack.toml"), "[pack]\nname = \"dep-b\"\nschema = 1\n")
	writeFile(t, filepath.Join(base, "dep_b", "loops", "review.toml"), "workflow = \"review\"\nversion = 1\nseat = \"review\"\n")
	writeFile(t, filepath.Join(base, "dep_b", "checks", "lint.json"), "{\"command\": [\"lint\"], \"required\": true}\n")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.dep_a]\nsource = \"../dep_a\"\n\n[imports.dep_b]\nsource = \"../dep_b\"\n")
	return root
}

func TestNamespaceQualifiesImportedItems(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	for _, q := range []string{"dep_a.review", "dep_b.review"} {
		itemByName(t, g, pack.KindLoop, q)
	}
	itemByName(t, g, pack.KindEscalation, "dep_a.default")
	itemByName(t, g, pack.KindCheck, "dep_a.lint")
	itemByName(t, g, pack.KindCheck, "dep_b.lint")
}

func TestNamespaceRejectsDuplicateWithinPack(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n")
	writeFile(t, filepath.Join(root, "loops", "x.toml"), "workflow = \"dup\"\nversion = 1\n")
	writeFile(t, filepath.Join(root, "loops", "y.toml"), "workflow = \"dup\"\nversion = 1\n")
	if _, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache"))); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("Resolve error = %v, want duplicate item error", err)
	}
}

func TestDefaultsFillUnsetFieldsOnly(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	writeFile(t, filepath.Join(base, "dep_a", "loops", "explicit.toml"), "workflow = \"explicit\"\nversion = 1\ncheck_timeout = \"1m\"\n")
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := itemByName(t, g, pack.KindCheck, "dep_a.lint").Fields["timeout"]; got != "7m" {
		t.Fatalf("default timeout = %v, want 7m", got)
	}
	if got := itemByName(t, g, pack.KindLoop, "dep_a.review").Fields["check_timeout"]; got != "7m" {
		t.Fatalf("default check_timeout = %v, want 7m", got)
	}
	if got := itemByName(t, g, pack.KindLoop, "dep_a.explicit").Fields["check_timeout"]; got != "1m" {
		t.Fatalf("explicit check_timeout = %v, want 1m (defaults must not overwrite)", got)
	}
}

func TestPatchAppliesLoopEscalationAndCheck(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	writeFile(t, filepath.Join(root, "pack.toml"), `[pack]
name = "root"
schema = 1

[imports.dep_a]
source = "../dep_a"

[imports.dep_b]
source = "../dep_b"

[[patches.loop]]
target = "dep_a.review"
seat = "build"
check_timeout = "2m"
infra_retry_max = 5
description_file = "../assets/p.md"
vars = { k = "v" }

[[patches.escalation]]
target = "dep_a.default"
timeout = "9m"
on_timeout = "escalate:owner"
optional_rungs = []

[[patches.check]]
target = "dep_a.lint"
enabled = false
timeout = "3m"
`)
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	loop := itemByName(t, g, pack.KindLoop, "dep_a.review")
	if loop.Fields["seat"] != "build" || loop.Fields["check_timeout"] != "2m" || loop.Fields["infra_retry_max"] != 5 {
		t.Fatalf("loop patch not applied: %+v", loop.Fields)
	}
	if loop.Fields["description_file"] != "../assets/p.md" {
		t.Fatalf("description_file = %v", loop.Fields["description_file"])
	}
	esc := itemByName(t, g, pack.KindEscalation, "dep_a.default")
	if esc.Fields["timeout"] != "9m" || esc.Fields["on_timeout"] != "escalate:owner" {
		t.Fatalf("escalation patch not applied: %+v", esc.Fields)
	}
	chk := itemByName(t, g, pack.KindCheck, "dep_a.lint")
	if chk.Fields["enabled"] != false || chk.Fields["timeout"] != "3m" {
		t.Fatalf("check patch not applied: %+v", chk.Fields)
	}
}

func TestPatchDanglingTargetFails(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.dep_a]\nsource = \"../dep_a\"\n\n[[patches.loop]]\ntarget = \"dep_a.missing\"\nseat = \"build\"\n")
	_, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Resolve error = %v, want dangling target error", err)
	}
}

func TestPrecedenceUserLocalWinsOverRepoLocal(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.dep_a]\nsource = \"../dep_a\"\n\n[[patches.loop]]\ntarget = \"dep_a.review\"\nseat = \"build\"\n")
	user := pack.Patches{Loop: []pack.LoopPatch{{Target: "dep_a.review", Seat: "owner-seat"}}}
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")), pack.WithUserPatches(user))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := itemByName(t, g, pack.KindLoop, "dep_a.review").Fields["seat"]; got != "owner-seat" {
		t.Fatalf("seat = %v, want user-local owner-seat", got)
	}
}

func TestPrecedenceTransitiveBeforeDirect(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(base, "sub", "pack.toml"), "[pack]\nname = \"sub\"\nschema = 1\n")
	writeFile(t, filepath.Join(base, "sub", "loops", "review.toml"), "workflow = \"review\"\nversion = 1\nseat = \"review\"\n")
	writeFile(t, filepath.Join(base, "mid", "pack.toml"), "[pack]\nname = \"mid\"\nschema = 1\n\n[imports.sub]\nsource = \"../sub\"\n\n[[patches.loop]]\ntarget = \"sub.review\"\nseat = \"transitive\"\n")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.mid]\nsource = \"../mid\"\n\n[[patches.loop]]\ntarget = \"mid.sub.review\"\nseat = \"direct\"\n")
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := itemByName(t, g, pack.KindLoop, "mid.sub.review").Fields["seat"]; got != "direct" {
		t.Fatalf("seat = %v, want direct (repo-local layer applies after transitive)", got)
	}
}

func TestPrecedenceStrictRefusesDisablingRequiredCheck(t *testing.T) {
	base := t.TempDir()
	root := writePortablePacks(t, base)
	user := pack.Patches{Check: []pack.CheckPatch{{Target: "dep_b.lint", Enabled: boolPtr(false)}}}
	opts := []pack.Option{pack.WithCacheRoot(filepath.Join(base, "cache")), pack.WithUserPatches(user)}

	if _, err := pack.Resolve(root, opts...); err != nil {
		t.Fatalf("non-strict Resolve: %v", err)
	}
	if _, err := pack.Resolve(root, append(opts, pack.WithStrictAttestation())...); err == nil || !strings.Contains(err.Error(), "--strict") {
		t.Fatalf("strict Resolve error = %v, want --strict refusal", err)
	}
}

func TestPrecedenceRejectsSeatPolicyInPackItems(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n")
	writeFile(t, filepath.Join(root, "loops", "x.toml"), "workflow = \"x\"\nversion = 1\nbackend = \"claude\"\n")
	if _, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache"))); err == nil || !strings.Contains(err.Error(), "seat policy") {
		t.Fatalf("Resolve error = %v, want seat-policy rejection", err)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestNamespaceCoversWorkflowsHoldsAndFragments(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	dep := filepath.Join(base, "dep")
	writeFile(t, filepath.Join(dep, "pack.toml"), "[pack]\nname = \"dep\"\nschema = 1\n")
	writeFile(t, filepath.Join(dep, "workflows", "compose.toml"), "extends = \"base\"\n")
	writeFile(t, filepath.Join(dep, "workflows", "build.json"), "{\"id\": \"build\"}\n")
	writeFile(t, filepath.Join(dep, "escalation", "holds.toml"), "schema = 1\n[[holds]]\nid = \"stalled\"\nclass = \"alarm\"\n")
	writeFile(t, filepath.Join(dep, "template-fragments", "notes.md"), "fragment\n")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.dep]\nsource = \"../dep\"\n")
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	itemByName(t, g, pack.KindWorkflow, "dep.compose")
	itemByName(t, g, pack.KindWorkflow, "dep.build")
	itemByName(t, g, pack.KindHold, "dep.stalled")
	itemByName(t, g, pack.KindFragment, "dep.notes")
}

func TestDefaultsPreserveExplicitAppendFragments(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[defaults]\nappend_fragments = [\"house\"]\n")
	writeFile(t, filepath.Join(root, "loops", "mine.toml"), "workflow = \"mine\"\nversion = 1\nappend_fragments = [\"own\"]\n")
	writeFile(t, filepath.Join(root, "loops", "bare.toml"), "workflow = \"bare\"\nversion = 1\n")
	g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := itemByName(t, g, pack.KindLoop, "mine").Fields["append_fragments"]; fmt.Sprint(got) != "[own]" {
		t.Fatalf("explicit append_fragments = %v, want [own]", got)
	}
	if got := itemByName(t, g, pack.KindLoop, "bare").Fields["append_fragments"]; fmt.Sprint(got) != "[house]" {
		t.Fatalf("default append_fragments = %v, want [house]", got)
	}
}

// writeDepthChain lays out root -> org -> mid -> leaf -> core. Each pack imports
// the next one under its own binding name, and leaf patches core.review.
func writeDepthChain(t *testing.T, base string) (root, org, mid string) {
	t.Helper()
	root = filepath.Join(base, "root")
	org = filepath.Join(base, "org")
	mid = filepath.Join(base, "mid")
	leaf := filepath.Join(base, "leaf")
	core := filepath.Join(base, "core")
	writeFile(t, filepath.Join(core, "pack.toml"), "[pack]\nname = \"core\"\nschema = 1\n")
	writeFile(t, filepath.Join(core, "loops", "review.toml"), "workflow = \"review\"\nversion = 1\nseat = \"core-seat\"\n")
	writeFile(t, filepath.Join(leaf, "pack.toml"), "[pack]\nname = \"leaf\"\nschema = 1\n\n[imports.core]\nsource = \"../core\"\n\n[[patches.loop]]\ntarget = \"core.review\"\nseat = \"leaf-seat\"\ncheck_timeout = \"4m\"\n")
	writeFile(t, filepath.Join(mid, "pack.toml"), "[pack]\nname = \"mid\"\nschema = 1\n\n[imports.leaf]\nsource = \"../leaf\"\n\n[[patches.loop]]\ntarget = \"leaf.core.review\"\nseat = \"mid-seat\"\n")
	writeFile(t, filepath.Join(org, "pack.toml"), "[pack]\nname = \"org\"\nschema = 1\n\n[imports.mid]\nsource = \"../mid\"\n")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.org]\nsource = \"../org\"\n")
	return root, org, mid
}

func TestPatchMultiLevelTransitiveDepthPrecedence(t *testing.T) {
	base := t.TempDir()
	root, org, mid := writeDepthChain(t, base)
	opts := []pack.Option{pack.WithCacheRoot(filepath.Join(base, "cache"))}

	// Transitive patches: the deepest dependency's patch applies before its importer.
	gMid, err := pack.Resolve(mid, opts...)
	if err != nil {
		t.Fatalf("Resolve(mid): %v", err)
	}
	if f := itemByName(t, gMid, pack.KindLoop, "leaf.core.review").Fields; f["seat"] != "mid-seat" || f["check_timeout"] != "4m" {
		t.Fatalf("mid view = %+v, want seat mid-seat and check_timeout 4m", f)
	}
	gOrg, err := pack.Resolve(org, opts...)
	if err != nil {
		t.Fatalf("Resolve(org): %v", err)
	}
	if f := itemByName(t, gOrg, pack.KindLoop, "mid.leaf.core.review").Fields; f["seat"] != "mid-seat" || f["check_timeout"] != "4m" {
		t.Fatalf("org view = %+v, want seat mid-seat and check_timeout 4m", f)
	}
	gRoot, err := pack.Resolve(root, opts...)
	if err != nil {
		t.Fatalf("Resolve(root): %v", err)
	}
	if f := itemByName(t, gRoot, pack.KindLoop, "org.mid.leaf.core.review").Fields; f["seat"] != "mid-seat" || f["check_timeout"] != "4m" {
		t.Fatalf("root view = %+v, want seat mid-seat and check_timeout 4m", f)
	}

	// Layering: direct org patch, then repo-local root patch, then user-local seat policy.
	writeFile(t, filepath.Join(org, "pack.toml"), "[pack]\nname = \"org\"\nschema = 1\n\n[imports.mid]\nsource = \"../mid\"\n\n[[patches.loop]]\ntarget = \"mid.leaf.core.review\"\nseat = \"org-seat\"\n")
	gOrg, err = pack.Resolve(org, opts...)
	if err != nil {
		t.Fatalf("Resolve(org) with patch: %v", err)
	}
	if got := itemByName(t, gOrg, pack.KindLoop, "mid.leaf.core.review").Fields["seat"]; got != "org-seat" {
		t.Fatalf("direct layer seat = %v, want org-seat", got)
	}
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.org]\nsource = \"../org\"\n\n[[patches.loop]]\ntarget = \"org.mid.leaf.core.review\"\nseat = \"repo-seat\"\n")
	gRoot, err = pack.Resolve(root, opts...)
	if err != nil {
		t.Fatalf("Resolve(root) with patch: %v", err)
	}
	if got := itemByName(t, gRoot, pack.KindLoop, "org.mid.leaf.core.review").Fields["seat"]; got != "repo-seat" {
		t.Fatalf("repo-local seat = %v, want repo-seat", got)
	}
	user := pack.Patches{Loop: []pack.LoopPatch{{Target: "org.mid.leaf.core.review", Seat: "user-seat"}}}
	gUser, err := pack.Resolve(root, append(opts, pack.WithUserPatches(user))...)
	if err != nil {
		t.Fatalf("Resolve(root) with user patches: %v", err)
	}
	if got := itemByName(t, gUser, pack.KindLoop, "org.mid.leaf.core.review").Fields["seat"]; got != "user-seat" {
		t.Fatalf("user-local seat = %v, want user-seat", got)
	}
}

func TestPatchEqualDepthTransitiveImportsAreDeterministic(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	writeFile(t, filepath.Join(base, "sub", "pack.toml"), "[pack]\nname = \"sub\"\nschema = 1\n")
	writeFile(t, filepath.Join(base, "sub", "loops", "review.toml"), "workflow = \"review\"\nversion = 1\nseat = \"review\"\n")
	writeFile(t, filepath.Join(base, "a", "pack.toml"), "[pack]\nname = \"a\"\nschema = 1\n\n[imports.sub]\nsource = \"../sub\"\n\n[[patches.loop]]\ntarget = \"sub.review\"\nseat = \"a-seat\"\n")
	writeFile(t, filepath.Join(base, "b", "pack.toml"), "[pack]\nname = \"b\"\nschema = 1\n\n[imports.sub]\nsource = \"../sub\"\n\n[[patches.loop]]\ntarget = \"sub.review\"\nseat = \"b-seat\"\n")
	writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n\n[imports.a]\nsource = \"../a\"\n\n[imports.b]\nsource = \"../b\"\n")
	for i := 0; i < 3; i++ {
		g, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache")))
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got := itemByName(t, g, pack.KindLoop, "a.sub.review").Fields["seat"]; got != "a-seat" {
			t.Fatalf("a.sub.review seat = %v, want a-seat", got)
		}
		if got := itemByName(t, g, pack.KindLoop, "b.sub.review").Fields["seat"]; got != "b-seat" {
			t.Fatalf("b.sub.review seat = %v, want b-seat", got)
		}
	}
}

func TestPrecedenceRejectsSeatPolicyInReservedDirs(t *testing.T) {
	cases := []struct {
		name, file, body string
	}{
		{"escalation top-level backend", "escalation/default.toml", "backend = \"claude\"\n"},
		{"escalation retry model", "escalation/default.toml", "[retry.transient]\nmodel = \"opus\"\n"},
		{"charter backend", "charter/definition.json", "{\"backend\": \"claude\"}\n"},
		{"watch quota_share", "watch/rules.toml", "quota_share = 0.8\n"},
		{"workflow backend", "workflows/compose.toml", "backend = \"claude\"\n"},
		{"loop default_backend", "loops/review.toml", "workflow = \"review\"\nversion = 1\ndefault_backend = \"claude\"\n"},
		{"loop hyphenated fallback", "loops/review.toml", "workflow = \"review\"\nversion = 1\n\"fallback-chain\" = [\"a\", \"b\"]\n"},
		{"loop plural fallback", "loops/review.toml", "workflow = \"review\"\nversion = 1\nfallback_chains = [\"a\", \"b\"]\n"},
		{"loop hyphenated quota", "loops/review.toml", "workflow = \"review\"\nversion = 1\n\"quota-share\" = 0.8\n"},
		{"loop plural quota", "loops/review.toml", "workflow = \"review\"\nversion = 1\nquota_shares = { review = 0.8 }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "root")
			writeFile(t, filepath.Join(root, "pack.toml"), "[pack]\nname = \"root\"\nschema = 1\n")
			writeFile(t, filepath.Join(root, tc.file), tc.body)
			if _, err := pack.Resolve(root, pack.WithCacheRoot(filepath.Join(base, "cache"))); err == nil || !strings.Contains(err.Error(), "seat policy") {
				t.Fatalf("Resolve error = %v, want seat-policy rejection", err)
			}
		})
	}
}
