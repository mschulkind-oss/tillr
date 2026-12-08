package pack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
