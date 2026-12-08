package pack

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	slugPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	pinnedSHAReg = regexp.MustCompile(`^sha:([0-9a-f]{40})$`)
	hex40Pattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hex64Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reservedDirs = []string{
		"assets",
		"charter",
		"checks",
		"escalation",
		"loops",
		"template-fragments",
		"watch",
		"workflows",
	}
	reservedDirSet = func() map[string]bool {
		m := make(map[string]bool, len(reservedDirs))
		for _, d := range reservedDirs {
			m[d] = true
		}
		return m
	}()
)

// ReservedDirs returns a copy of the reserved top-level pack directory names
// in deterministic sorted order.
func ReservedDirs() []string {
	out := make([]string, len(reservedDirs))
	copy(out, reservedDirs)
	return out
}

// ValidateManifest validates a decoded pack.toml Manifest.
func ValidateManifest(path string, m Manifest) error {
	cleanPath := filepath.ToSlash(path)
	if m.Pack.Schema != SchemaVersion {
		return fmt.Errorf("%s: pack.schema must be %d, got %d", cleanPath, SchemaVersion, m.Pack.Schema)
	}
	if !slugPattern.MatchString(m.Pack.Name) {
		return fmt.Errorf("%s: pack.name %q must match %s", cleanPath, m.Pack.Name, slugPattern.String())
	}
	if m.Defaults.CheckTimeout != "" {
		d, err := time.ParseDuration(m.Defaults.CheckTimeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("%s: defaults.check_timeout %q must be a positive duration", cleanPath, m.Defaults.CheckTimeout)
		}
	}
	if m.Defaults.InfraRetryMax != nil && *m.Defaults.InfraRetryMax < 0 {
		return fmt.Errorf("%s: defaults.infra_retry_max must be >= 0", cleanPath)
	}
	if m.Defaults.MalformedRetryMax != nil && *m.Defaults.MalformedRetryMax < 0 {
		return fmt.Errorf("%s: defaults.malformed_retry_max must be >= 0", cleanPath)
	}

	bindings := SortedBindings(m.Imports)
	for _, binding := range bindings {
		imp := m.Imports[binding]
		if !isValidBinding(binding) {
			return fmt.Errorf("%s: imports.%s: invalid binding name", cleanPath, binding)
		}
		src, err := ParseSource(imp.Source)
		if err != nil {
			return fmt.Errorf("%s: imports.%s: %w", cleanPath, binding, err)
		}
		switch src.Kind {
		case SourceKindRemote:
			if !pinnedSHAReg.MatchString(imp.Version) {
				return fmt.Errorf("%s: imports.%s.version %q must be a pinned sha:<40-hex>", cleanPath, binding, imp.Version)
			}
		case SourceKindBuiltin, SourceKindLocal:
			if strings.TrimSpace(imp.Version) != "" {
				return fmt.Errorf("%s: imports.%s.version %q is only valid for remote Git imports", cleanPath, binding, imp.Version)
			}
		}
	}
	return nil
}

// ValidateLockfile validates a decoded packs.lock Lockfile.
func ValidateLockfile(path string, l Lockfile) error {
	cleanPath := filepath.ToSlash(path)
	if l.Schema != SchemaVersion {
		return fmt.Errorf("%s: schema must be %d, got %d", cleanPath, SchemaVersion, l.Schema)
	}
	seenBindings := make(map[string]bool, len(l.Entries))
	for i, e := range l.Entries {
		if !isValidBindingPath(e.Binding) {
			return fmt.Errorf("%s: entries[%d].binding %q is invalid", cleanPath, i, e.Binding)
		}
		if seenBindings[e.Binding] {
			return fmt.Errorf("%s: duplicate lock entry for binding %q", cleanPath, e.Binding)
		}
		seenBindings[e.Binding] = true

		if strings.TrimSpace(e.Source) == "" {
			return fmt.Errorf("%s: entries[%d].source must be non-empty", cleanPath, i)
		}
		if e.Subpath != "" {
			if _, err := cleanSubpath(e.Subpath); err != nil {
				return fmt.Errorf("%s: entries[%d].subpath: %w", cleanPath, i, err)
			}
		}
		if !hex40Pattern.MatchString(e.ResolvedSHA) {
			return fmt.Errorf("%s: entries[%d].resolved_sha %q must be a 40-hex commit SHA", cleanPath, i, e.ResolvedSHA)
		}
		if !hex64Pattern.MatchString(e.TreeSHA256) {
			return fmt.Errorf("%s: entries[%d].tree_sha256 %q must be a 64-hex SHA-256 digest", cleanPath, i, e.TreeSHA256)
		}
	}
	return nil
}

// ValidatePackDir validates that dir is a pack directory whose top-level
// directories are only the reserved pack directories (ignoring .git).
func ValidatePackDir(dir string) error {
	cleanDir := filepath.ToSlash(dir)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", cleanDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: expected a directory", cleanDir)
	}
	return ValidatePackFS(os.DirFS(dir), ".", cleanDir)
}

// ValidatePackFS validates top-level directories in an fs.FS pack root,
// permitting only the reserved pack directories (and ignoring .git).
func ValidatePackFS(fsys fs.FS, root string, diagPath string) error {
	cleanDiag := filepath.ToSlash(diagPath)
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return fmt.Errorf("%s: %w", cleanDiag, err)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	var unknown []string
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			continue
		}
		if name == ".git" {
			continue
		}
		if !reservedDirSet[name] {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%s: unknown top-level pack directory %q (allowed: %s)", cleanDiag, strings.Join(unknown, ", "), strings.Join(reservedDirs, ", "))
	}
	return nil
}

// SortedBindings returns the import bindings in deterministic lexicographical order.
func SortedBindings(imports map[string]Import) []string {
	bindings := make([]string, 0, len(imports))
	for b := range imports {
		bindings = append(bindings, b)
	}
	sort.Strings(bindings)
	return bindings
}

func isValidBinding(binding string) bool {
	if binding == "" {
		return false
	}
	return slugPattern.MatchString(strings.ReplaceAll(binding, "_", "-"))
}

func isValidBindingPath(bindingPath string) bool {
	if bindingPath == "" {
		return false
	}
	parts := strings.Split(bindingPath, ".")
	for _, p := range parts {
		if !isValidBinding(p) {
			return false
		}
	}
	return true
}

func parsePinnedSHA(version string) (string, bool) {
	m := pinnedSHAReg.FindStringSubmatch(version)
	if len(m) != 2 {
		return "", false
	}
	return m[1], true
}
