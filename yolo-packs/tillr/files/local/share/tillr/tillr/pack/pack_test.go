package pack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mschulkind-oss/tillr/pack"
)

func TestStrictTOMLManifestAndLockfile(t *testing.T) {
	t.Run("valid manifest", func(t *testing.T) {
		raw := []byte(`
requires_credentials = ["chart_api"]

[pack]
name = "my-repo-policy"
schema = 1
description = "Test pack"

[imports.base]
source = "builtin://default-pack"

[imports.local_shared]
source = "./shared"

[imports.org_review]
source = "https://example.com/packs.git//pr-review"
version = "sha:0123456789abcdef0123456789abcdef01234567"

[defaults]
check_timeout = "5m"
append_fragments = ["repo-conventions"]
infra_retry_max = 2
malformed_retry_max = 1

[[patches.loop]]
target = "org_review.review"
seat = "review"
check_timeout = "3m"
infra_retry_max = 3
description_file = "assets/review.md"
vars = { strict = "true" }

[[patches.escalation]]
target = "base.default"
timeout = "10m"
on_timeout = "owner"
optional_rungs = ["whale"]

[[patches.check]]
target = "org_review.lint"
enabled = false
timeout = "2m"
`)
		m, err := pack.DecodeManifest("pack.toml", raw)
		if err != nil {
			t.Fatalf("DecodeManifest: %v", err)
		}
		if err := pack.ValidateManifest("pack.toml", m); err != nil {
			t.Fatalf("ValidateManifest: %v", err)
		}
	})

	t.Run("rejects unknown keys in pack.toml", func(t *testing.T) {
		cases := []struct {
			name string
			toml string
		}{
			{
				name: "top-level unknown",
				toml: `
unknown_top = true
[pack]
name = "demo"
schema = 1
`,
			},
			{
				name: "pack section unknown",
				toml: `
[pack]
name = "demo"
schema = 1
extra = "nope"
`,
			},
			{
				name: "import section unknown",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.a]
source = "builtin://default-pack"
branch = "main"
`,
			},
			{
				name: "defaults section unknown",
				toml: `
[pack]
name = "demo"
schema = 1
[defaults]
bogus = 1
`,
			},
			{
				name: "patches section unknown",
				toml: `
[pack]
name = "demo"
schema = 1
[[patches.loop]]
target = "a.b"
nope = 1
`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := pack.DecodeManifest("pack.toml", []byte(tc.toml)); err == nil {
					t.Fatalf("expected strict TOML error for %s, got nil", tc.name)
				}
			})
		}
	})

	t.Run("rejects malformed import version", func(t *testing.T) {
		cases := []struct {
			name string
			toml string
		}{
			{
				name: "floating branch on remote",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.org]
source = "https://example.com/repo.git"
version = "main"
`,
			},
			{
				name: "short sha on remote",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.org]
source = "https://example.com/repo.git"
version = "sha:deadbeef"
`,
			},
			{
				name: "uppercase hex sha on remote",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.org]
source = "https://example.com/repo.git"
version = "sha:0123456789ABCDEF0123456789ABCDEF01234567"
`,
			},
			{
				name: "missing version on remote",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.org]
source = "https://example.com/repo.git"
`,
			},
			{
				name: "version on builtin",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.base]
source = "builtin://default-pack"
version = "sha:0123456789abcdef0123456789abcdef01234567"
`,
			},
			{
				name: "version on local path",
				toml: `
[pack]
name = "demo"
schema = 1
[imports.local]
source = "./sub"
version = "1.0.0"
`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				m, err := pack.DecodeManifest("pack.toml", []byte(tc.toml))
				if err != nil {
					t.Fatalf("unexpected decode error: %v", err)
				}
				if err := pack.ValidateManifest("pack.toml", m); err == nil {
					t.Fatalf("expected ValidateManifest error for %s, got nil", tc.name)
				}
			})
		}
	})

	t.Run("packs.lock strict decoding and validation", func(t *testing.T) {
		badUnknown := `
schema = 1
[[entries]]
binding = "org"
source = "https://example.com/repo.git"
subpath = ""
resolved_sha = "0123456789abcdef0123456789abcdef01234567"
tree_sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
extra_field = "nope"
`
		if _, err := pack.DecodeLockfile("packs.lock", []byte(badUnknown)); err == nil {
			t.Fatal("expected unknown key error in packs.lock")
		}

		badSHA := `
schema = 1
[[entries]]
binding = "org"
source = "https://example.com/repo.git"
subpath = ""
resolved_sha = "not-a-sha"
tree_sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
`
		lf, err := pack.DecodeLockfile("packs.lock", []byte(badSHA))
		if err != nil {
			t.Fatalf("DecodeLockfile: %v", err)
		}
		if err := pack.ValidateLockfile("packs.lock", lf); err == nil {
			t.Fatal("expected ValidateLockfile error for bad resolved_sha")
		}

		valid := pack.Lockfile{
			Schema: pack.SchemaVersion,
			Entries: []pack.LockEntry{
				{
					Binding:     "org",
					Source:      "https://example.com/repo.git",
					Subpath:     "pr-review",
					ResolvedSHA: "0123456789abcdef0123456789abcdef01234567",
					TreeSHA256:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				},
			},
		}
		encoded, err := pack.EncodeLockfile(valid)
		if err != nil {
			t.Fatalf("EncodeLockfile: %v", err)
		}
		roundTrip, err := pack.DecodeLockfile("packs.lock", encoded)
		if err != nil {
			t.Fatalf("DecodeLockfile round-trip: %v", err)
		}
		if err := pack.ValidateLockfile("packs.lock", roundTrip); err != nil {
			t.Fatalf("ValidateLockfile round-trip: %v", err)
		}
	})
}

func TestParseSource(t *testing.T) {
	t.Run("valid sources", func(t *testing.T) {
		cases := []struct {
			raw     string
			kind    pack.SourceKind
			name    string
			repoURL string
			subpath string
			local   string
		}{
			{
				raw:  "builtin://default-pack",
				kind: pack.SourceKindBuiltin,
				name: "default-pack",
			},
			{
				raw:   "./shared",
				kind:  pack.SourceKindLocal,
				local: "./shared",
			},
			{
				raw:     "https://example.com/packs.git//pr-review/sub",
				kind:    pack.SourceKindRemote,
				repoURL: "https://example.com/packs.git",
				subpath: "pr-review/sub",
			},
			{
				raw:     "git@github.com:org/packs.git//checks",
				kind:    pack.SourceKindRemote,
				repoURL: "git@github.com:org/packs.git",
				subpath: "checks",
			},
		}
		for _, tc := range cases {
			got, err := pack.ParseSource(tc.raw)
			if err != nil {
				t.Fatalf("ParseSource(%q): %v", tc.raw, err)
			}
			if got.Kind != tc.kind || got.Name != tc.name || got.RepoURL != tc.repoURL || got.Subpath != tc.subpath || got.Local != tc.local {
				t.Fatalf("ParseSource(%q) = %+v, want kind=%q name=%q repo=%q subpath=%q local=%q",
					tc.raw, got, tc.kind, tc.name, tc.repoURL, tc.subpath, tc.local)
			}
		}
	})

	t.Run("invalid sources", func(t *testing.T) {
		for _, raw := range []string{
			"",
			"builtin://",
			"builtin://a/b",
			"/abs/path",
			".",
			"https://example.com/packs.git//../escape",
			"https://example.com/packs.git//",
		} {
			if _, err := pack.ParseSource(raw); err == nil {
				t.Fatalf("ParseSource(%q) expected error, got nil", raw)
			}
		}
	})
}

func TestReservedDirectoryValidation(t *testing.T) {
	dir := t.TempDir()
	for _, d := range pack.ReservedDirs() {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// .git is allowed (e.g., repo root or checked-out pack)
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := pack.ValidatePackDir(dir); err != nil {
		t.Fatalf("expected all reserved dirs to pass, got: %v", err)
	}

	// Add unknown machine-readable directories in reverse order to verify deterministic sorted diagnostics.
	for _, bad := range []string{"zebra-scripts", "alpha-formulas"} {
		if err := os.MkdirAll(filepath.Join(dir, bad), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	err := pack.ValidatePackDir(dir)
	if err == nil {
		t.Fatal("expected error for unknown top-level directories")
	}
	msg := err.Error()
	if !strings.Contains(msg, "alpha-formulas, zebra-scripts") {
		t.Fatalf("expected deterministic sorted diagnostic listing unknown dirs, got: %s", msg)
	}
}

func TestDefaultCacheRootNeverTmp(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/tmp/bad-cache")
	if _, err := pack.DefaultCacheRoot(); err == nil {
		t.Fatal("expected DefaultCacheRoot to reject /tmp XDG_CACHE_HOME")
	}

	t.Setenv("XDG_CACHE_HOME", "/var/cache/durable")
	got, err := pack.DefaultCacheRoot()
	if err != nil {
		t.Fatalf("DefaultCacheRoot: %v", err)
	}
	want := filepath.Join("/var/cache/durable", "tillr", "packs")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTransitiveResolutionOrderAndLocalBuiltin(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	cacheRoot := filepath.Join(base, "cache")

	builtinFS := fstest.MapFS{
		"pack.toml": &fstest.MapFile{
			Data: []byte("[pack]\nname = \"default-pack\"\nschema = 1\n"),
		},
		"loops/default.toml": &fstest.MapFile{
			Data: []byte("workflow = \"default\"\nversion = 1\n"),
		},
	}

	// Create sibling local packs: z_pack, a_pack -> sub_pack
	writeFile(t, filepath.Join(base, "z_pack", "pack.toml"), "[pack]\nname = \"z-pack\"\nschema = 1\n")
	writeFile(t, filepath.Join(base, "a_pack", "pack.toml"), `
[pack]
name = "a-pack"
schema = 1

[imports.sub]
source = "../sub_pack"
`)
	writeFile(t, filepath.Join(base, "sub_pack", "pack.toml"), "[pack]\nname = \"sub-pack\"\nschema = 1\n")

	writeFile(t, filepath.Join(root, "pack.toml"), `
[pack]
name = "root-pack"
schema = 1

[imports.z_local]
source = "../z_pack"

[imports.m_builtin]
source = "builtin://default-pack"

[imports.a_local]
source = "../a_pack"
`)

	graph, err := pack.Resolve(root,
		pack.WithCacheRoot(cacheRoot),
		pack.WithBuiltinFS("default-pack", builtinFS),
		pack.WithGitBinary("/nonexistent/git"),
	)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	wantOrder := []string{"a_local", "a_local.sub", "m_builtin", "z_local"}
	if len(graph.Order) != len(wantOrder) {
		t.Fatalf("order = %v, want %v", graph.Order, wantOrder)
	}
	for i := range wantOrder {
		if graph.Order[i] != wantOrder[i] {
			t.Fatalf("order[%d] = %q, want %q (full: %v)", i, graph.Order[i], wantOrder[i], graph.Order)
		}
	}
}

func TestResolveAndCheckLockedRemotePacks(t *testing.T) {
	const (
		orgSHA1   = "1111111111111111111111111111111111111111"
		orgSHA2   = "2222222222222222222222222222222222222222"
		sharedSHA = "3333333333333333333333333333333333333333"
		orgRepo   = "https://example.com/org/packs.git"
		sharedURL = "https://example.com/org/shared.git"
	)

	tmp := t.TempDir()
	cacheRoot := filepath.Join(tmp, "durable-cache")

	// Seed two cached remote pack trees and compute their tree_sha256 digests.
	orgStage := filepath.Join(tmp, "stage-org")
	writeFile(t, filepath.Join(orgStage, "pack.toml"), "[pack]\nname = \"org-review\"\nschema = 1\n")
	writeFile(t, filepath.Join(orgStage, "checks", "lint.toml"), "enabled = true\n")
	orgDigest, err := pack.ComputeTreeSHA256Dir(orgStage)
	if err != nil {
		t.Fatalf("ComputeTreeSHA256Dir(org): %v", err)
	}
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	orgCached := pack.CacheEntryDir(cacheRoot, orgDigest)
	if err := os.Rename(orgStage, orgCached); err != nil {
		t.Fatal(err)
	}

	sharedStage := filepath.Join(tmp, "stage-shared")
	writeFile(t, filepath.Join(sharedStage, "pack.toml"), "[pack]\nname = \"shared-pack\"\nschema = 1\n")
	sharedDigest, err := pack.ComputeTreeSHA256Dir(sharedStage)
	if err != nil {
		t.Fatalf("ComputeTreeSHA256Dir(shared): %v", err)
	}
	sharedCached := pack.CacheEntryDir(cacheRoot, sharedDigest)
	if err := os.Rename(sharedStage, sharedCached); err != nil {
		t.Fatal(err)
	}

	builtinFS := fstest.MapFS{
		"pack.toml": &fstest.MapFile{
			Data: []byte("[pack]\nname = \"default-pack\"\nschema = 1\n"),
		},
	}

	t.Run("resolve without git, deterministic order, cache miss, tamper detection", func(t *testing.T) {
		ws := filepath.Join(tmp, "ws1")
		consumer := filepath.Join(ws, "consumer")
		writeFile(t, filepath.Join(ws, "local_sub", "pack.toml"), "[pack]\nname = \"local-sub\"\nschema = 1\n")
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "consumer-one"
schema = 1

[imports.z_shared]
source = "`+sharedURL+`"
version = "sha:`+sharedSHA+`"

[imports.m_builtin]
source = "builtin://default-pack"

[imports.a_local]
source = "../local_sub"

[imports.b_org]
source = "`+orgRepo+`//pr-review"
version = "sha:`+orgSHA1+`"
`)

		lf := pack.Lockfile{
			Schema: pack.SchemaVersion,
			Entries: []pack.LockEntry{
				{
					Binding:     "b_org",
					Source:      orgRepo,
					Subpath:     "pr-review",
					ResolvedSHA: orgSHA1,
					TreeSHA256:  orgDigest,
				},
				{
					Binding:     "z_shared",
					Source:      sharedURL,
					Subpath:     "",
					ResolvedSHA: sharedSHA,
					TreeSHA256:  sharedDigest,
				},
			},
		}
		rawLock, err := pack.EncodeLockfile(lf)
		if err != nil {
			t.Fatalf("EncodeLockfile: %v", err)
		}
		writeFile(t, filepath.Join(consumer, "packs.lock"), string(rawLock))

		// Resolve & Check must NEVER call git (enforced by bogus git binary path).
		graph, err := pack.Resolve(consumer,
			pack.WithCacheRoot(cacheRoot),
			pack.WithBuiltinFS("default-pack", builtinFS),
			pack.WithGitBinary("/nonexistent/git"),
		)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if err := pack.Check(consumer,
			pack.WithCacheRoot(cacheRoot),
			pack.WithBuiltinFS("default-pack", builtinFS),
			pack.WithGitBinary("/nonexistent/git"),
		); err != nil {
			t.Fatalf("Check: %v", err)
		}

		wantOrder := []string{"a_local", "b_org", "m_builtin", "z_shared"}
		if len(graph.Order) != len(wantOrder) {
			t.Fatalf("order = %v, want %v", graph.Order, wantOrder)
		}
		for i := range wantOrder {
			if graph.Order[i] != wantOrder[i] {
				t.Fatalf("order[%d] = %q, want %q (full: %v)", i, graph.Order[i], wantOrder[i], graph.Order)
			}
		}
		if graph.Nodes["b_org"].SHA != orgSHA1 || graph.Nodes["b_org"].TreeSHA256 != orgDigest {
			t.Fatalf("unexpected b_org node: %+v", graph.Nodes["b_org"])
		}

		// Tamper with cached file and verify tree_sha256 check fails loudly.
		writeFile(t, filepath.Join(sharedCached, "pack.toml"), "[pack]\nname = \"tampered\"\nschema = 1\n")
		err = pack.Check(consumer,
			pack.WithCacheRoot(cacheRoot),
			pack.WithBuiltinFS("default-pack", builtinFS),
			pack.WithGitBinary("/nonexistent/git"),
		)
		if err == nil || !strings.Contains(err.Error(), "tree_sha256 mismatch") {
			t.Fatalf("expected tree_sha256 mismatch error, got: %v", err)
		}

		// Missing cache entry fails read-only without mutating cache.
		emptyCache := filepath.Join(tmp, "empty-cache")
		err = pack.Check(consumer,
			pack.WithCacheRoot(emptyCache),
			pack.WithBuiltinFS("default-pack", builtinFS),
			pack.WithGitBinary("/nonexistent/git"),
		)
		if err == nil || !strings.Contains(err.Error(), "pack cache miss") {
			t.Fatalf("expected pack cache miss error, got: %v", err)
		}
		if _, statErr := os.Stat(emptyCache); !os.IsNotExist(statErr) {
			t.Fatalf("expected read-only Check not to create cache dir %s", emptyCache)
		}
	})

	t.Run("diamond SHA conflict fails loudly", func(t *testing.T) {
		diamondBase := filepath.Join(tmp, "diamond-ws")
		consumer := filepath.Join(diamondBase, "consumer-diamond")
		writeFile(t, filepath.Join(diamondBase, "local_a", "pack.toml"), `
[pack]
name = "local-a"
schema = 1

[imports.org]
source = "`+orgRepo+`//pr-review"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(diamondBase, "local_b", "pack.toml"), `
[pack]
name = "local-b"
schema = 1

[imports.org]
source = "`+orgRepo+`//pr-review"
version = "sha:`+orgSHA2+`"
`)
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "diamond-consumer"
schema = 1

[imports.a]
source = "../local_a"

[imports.b]
source = "../local_b"
`)
		lf := pack.Lockfile{
			Schema: pack.SchemaVersion,
			Entries: []pack.LockEntry{
				{
					Binding:     "a.org",
					Source:      orgRepo,
					Subpath:     "pr-review",
					ResolvedSHA: orgSHA1,
					TreeSHA256:  orgDigest,
				},
				{
					Binding:     "b.org",
					Source:      orgRepo,
					Subpath:     "pr-review",
					ResolvedSHA: orgSHA2,
					TreeSHA256:  orgDigest,
				},
			},
		}
		rawLock, err := pack.EncodeLockfile(lf)
		if err != nil {
			t.Fatalf("EncodeLockfile: %v", err)
		}
		writeFile(t, filepath.Join(consumer, "packs.lock"), string(rawLock))

		_, err = pack.Resolve(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git"))
		if err == nil || !strings.Contains(err.Error(), "diamond SHA conflict") {
			t.Fatalf("expected diamond SHA conflict error from Resolve, got: %v", err)
		}
	})

	t.Run("diamond same SHA succeeds", func(t *testing.T) {
		sameBase := filepath.Join(tmp, "same-ws")
		consumer := filepath.Join(sameBase, "consumer-same")
		writeFile(t, filepath.Join(sameBase, "local_a", "pack.toml"), `
[pack]
name = "local-a"
schema = 1

[imports.org]
source = "`+orgRepo+`//pr-review"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(sameBase, "local_b", "pack.toml"), `
[pack]
name = "local-b"
schema = 1

[imports.org]
source = "`+orgRepo+`//pr-review"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "same-consumer"
schema = 1

[imports.a]
source = "../local_a"

[imports.b]
source = "../local_b"
`)
		lf := pack.Lockfile{
			Schema: pack.SchemaVersion,
			Entries: []pack.LockEntry{
				{
					Binding:     "a.org",
					Source:      orgRepo,
					Subpath:     "pr-review",
					ResolvedSHA: orgSHA1,
					TreeSHA256:  orgDigest,
				},
				{
					Binding:     "b.org",
					Source:      orgRepo,
					Subpath:     "pr-review",
					ResolvedSHA: orgSHA1,
					TreeSHA256:  orgDigest,
				},
			},
		}
		rawLock, err := pack.EncodeLockfile(lf)
		if err != nil {
			t.Fatalf("EncodeLockfile: %v", err)
		}
		writeFile(t, filepath.Join(consumer, "packs.lock"), string(rawLock))

		if err := pack.Check(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git")); err != nil {
			t.Fatalf("Check with matching diamond SHA failed: %v", err)
		}
	})
}

func TestSyncLockAndResolveWithLocalBareGitRepos(t *testing.T) {
	// Build two local bare git repos with zero external network access:
	// 1. orgBare: contains //pr-review subpath
	// 2. sharedBare: standalone pack
	tmp := t.TempDir()
	cacheRoot := filepath.Join(tmp, "durable-cache")

	orgBare, orgSHA1, orgSHA2 := createBarePackRepo(t, filepath.Join(tmp, "org-src"), filepath.Join(tmp, "org.git"), "pr-review")
	sharedBare, sharedSHA, _ := createBarePackRepo(t, filepath.Join(tmp, "shared-src"), filepath.Join(tmp, "shared.git"), "")

	orgURL := "file://" + filepath.ToSlash(orgBare) + "//pr-review"
	sharedURL := "file://" + filepath.ToSlash(sharedBare)

	t.Run("lock, resolve without git, sync missing cache, tamper detection", func(t *testing.T) {
		consumer := filepath.Join(tmp, "consumer1")
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "consumer-one"
schema = 1

[imports.org_review]
source = "`+orgURL+`"
version = "sha:`+orgSHA1+`"

[imports.shared]
source = "`+sharedURL+`"
version = "sha:`+sharedSHA+`"
`)

		// Explicit Lock invokes system git and materializes into cacheRoot/<tree_sha256>.
		lf, err := pack.Lock(consumer, pack.WithCacheRoot(cacheRoot))
		if err != nil {
			t.Fatalf("Lock: %v", err)
		}
		if len(lf.Entries) != 2 {
			t.Fatalf("expected 2 lock entries, got %d: %+v", len(lf.Entries), lf.Entries)
		}

		// Verify no leftover .tmp-* directories in cacheRoot.
		entries, err := os.ReadDir(cacheRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				t.Fatalf("unexpected leftover temp dir in cache: %s", e.Name())
			}
		}

		// Resolve & Check must NEVER call git (enforced by bogus git binary path).
		graph, err := pack.Resolve(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git"))
		if err != nil {
			t.Fatalf("Resolve after Lock: %v", err)
		}
		if err := pack.Check(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git")); err != nil {
			t.Fatalf("Check after Lock: %v", err)
		}
		if graph.Nodes["org_review"].SHA != orgSHA1 {
			t.Fatalf("org_review SHA = %q, want %q", graph.Nodes["org_review"].SHA, orgSHA1)
		}

		// Clear cache and verify Resolve fails (read-only), then Sync repopulates it.
		if err := os.RemoveAll(cacheRoot); err != nil {
			t.Fatal(err)
		}
		if err := pack.Check(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git")); err == nil {
			t.Fatal("expected Check to fail on missing cache entry")
		}
		if _, err := pack.Sync(consumer, pack.WithCacheRoot(cacheRoot)); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if err := pack.Check(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git")); err != nil {
			t.Fatalf("Check after Sync: %v", err)
		}

		// Tamper with cached file and verify tree_sha256 check fails loudly.
		cachedFile := filepath.Join(graph.Nodes["shared"].Dir, "pack.toml")
		writeFile(t, cachedFile, "[pack]\nname = \"tampered\"\nschema = 1\n")
		err = pack.Check(consumer, pack.WithCacheRoot(cacheRoot), pack.WithGitBinary("/nonexistent/git"))
		if err == nil || !strings.Contains(err.Error(), "tree_sha256 mismatch") {
			t.Fatalf("expected tree_sha256 mismatch error, got: %v", err)
		}
	})

	t.Run("diamond SHA conflict fails loudly on Lock", func(t *testing.T) {
		diamondCache := filepath.Join(tmp, "diamond-cache")
		diamondBase := filepath.Join(tmp, "diamond-ws")
		consumer := filepath.Join(diamondBase, "consumer-diamond")
		writeFile(t, filepath.Join(diamondBase, "local_a", "pack.toml"), `
[pack]
name = "local-a"
schema = 1

[imports.org]
source = "`+orgURL+`"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(diamondBase, "local_b", "pack.toml"), `
[pack]
name = "local-b"
schema = 1

[imports.org]
source = "`+orgURL+`"
version = "sha:`+orgSHA2+`"
`)
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "consumer-diamond"
schema = 1

[imports.a]
source = "../local_a"

[imports.b]
source = "../local_b"
`)

		_, err := pack.Lock(consumer, pack.WithCacheRoot(diamondCache))
		if err == nil || !strings.Contains(err.Error(), "diamond SHA conflict") {
			t.Fatalf("expected diamond SHA conflict error from Lock, got: %v", err)
		}
	})

	t.Run("diamond same SHA succeeds on Lock", func(t *testing.T) {
		sameCache := filepath.Join(tmp, "same-cache")
		sameBase := filepath.Join(tmp, "same-ws")
		consumer := filepath.Join(sameBase, "consumer-same")
		writeFile(t, filepath.Join(sameBase, "local_a", "pack.toml"), `
[pack]
name = "local-a"
schema = 1

[imports.org]
source = "`+orgURL+`"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(sameBase, "local_b", "pack.toml"), `
[pack]
name = "local-b"
schema = 1

[imports.org]
source = "`+orgURL+`"
version = "sha:`+orgSHA1+`"
`)
		writeFile(t, filepath.Join(consumer, "pack.toml"), `
[pack]
name = "consumer-same"
schema = 1

[imports.a]
source = "../local_a"

[imports.b]
source = "../local_b"
`)

		lf, err := pack.Lock(consumer, pack.WithCacheRoot(sameCache))
		if err != nil {
			t.Fatalf("Lock with matching diamond SHA failed: %v", err)
		}
		if len(lf.Entries) != 2 {
			t.Fatalf("expected 2 lock entries, got %d", len(lf.Entries))
		}
		if err := pack.Check(consumer, pack.WithCacheRoot(sameCache), pack.WithGitBinary("/nonexistent/git")); err != nil {
			t.Fatalf("Check with matching diamond SHA failed: %v", err)
		}
	})
}

func createBarePackRepo(t *testing.T, workDir, bareDir, subpath string) (string, string, string) {
	t.Helper()
	packDir := workDir
	if subpath != "" {
		packDir = filepath.Join(workDir, subpath)
	}
	writeFile(t, filepath.Join(packDir, "pack.toml"), "[pack]\nname = \"remote-pack\"\nschema = 1\n")
	writeFile(t, filepath.Join(packDir, "checks", "lint.toml"), "enabled = true\n")

	runGitTest(t, "", "init", "--bare", bareDir)
	runGitTest(t, "", "init", workDir)
	runGitTest(t, workDir, "config", "user.name", "Test Author")
	runGitTest(t, workDir, "config", "user.email", "test@example.com")
	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "initial pack")
	sha1 := strings.TrimSpace(runGitTest(t, workDir, "rev-parse", "HEAD"))

	writeFile(t, filepath.Join(packDir, "checks", "lint.toml"), "enabled = false\n")
	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "second pack")
	sha2 := strings.TrimSpace(runGitTest(t, workDir, "rev-parse", "HEAD"))

	runGitTest(t, workDir, "remote", "add", "origin", bareDir)
	runGitTest(t, workDir, "push", "origin", "HEAD:refs/heads/main")
	return bareDir, sha1, sha2
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
