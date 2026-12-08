package pack

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// SourceKind classifies an import's source URI/path.
type SourceKind string

const (
	SourceKindBuiltin SourceKind = "builtin"
	SourceKindLocal   SourceKind = "local"
	SourceKindRemote  SourceKind = "remote"
)

// ParsedSource is the normalized representation of an [imports.<binding>].source.
type ParsedSource struct {
	Kind    SourceKind
	Raw     string
	Name    string // populated for builtin://<name>
	RepoURL string // populated for remote Git URLs (without //subpath)
	Subpath string // optional clean relative subpath after //
	Local   string // populated for relative local paths
}

// ParseSource classifies and normalizes an import source string.
func ParseSource(raw string) (ParsedSource, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedSource{}, fmt.Errorf("source must be non-empty")
	}

	if strings.HasPrefix(s, BuiltinScheme) {
		name := strings.TrimPrefix(s, BuiltinScheme)
		if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || name == "." || name == ".." {
			return ParsedSource{}, fmt.Errorf("invalid builtin source %q", raw)
		}
		return ParsedSource{
			Kind: SourceKindBuiltin,
			Raw:  s,
			Name: name,
		}, nil
	}

	if isRemoteGitSource(s) {
		repoURL, subpath, err := splitRepoAndSubpath(s)
		if err != nil {
			return ParsedSource{}, fmt.Errorf("invalid remote source %q: %w", raw, err)
		}
		return ParsedSource{
			Kind:    SourceKindRemote,
			Raw:     s,
			RepoURL: repoURL,
			Subpath: subpath,
		}, nil
	}

	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) {
		return ParsedSource{}, fmt.Errorf("local import source %q must be a relative path (or use file:// for a Git repo)", raw)
	}

	cleaned := filepath.Clean(filepath.FromSlash(s))
	if cleaned == "." {
		return ParsedSource{}, fmt.Errorf("local import source %q must not refer to the pack itself", raw)
	}
	return ParsedSource{
		Kind:  SourceKindLocal,
		Raw:   s,
		Local: s,
	}, nil
}

func isRemoteGitSource(s string) bool {
	for _, prefix := range []string{"https://", "http://", "ssh://", "git://", "file://"} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	// SCP-like syntax: [user@]host:path (must have ':' before any '/' and not be a Windows drive letter)
	colon := strings.IndexByte(s, ':')
	if colon > 1 {
		slash := strings.IndexByte(s, '/')
		if slash == -1 || colon < slash {
			return true
		}
	}
	return false
}

func splitRepoAndSubpath(s string) (string, string, error) {
	searchFrom := 0
	if schemeIdx := strings.Index(s, "://"); schemeIdx >= 0 {
		searchFrom = schemeIdx + 3
	}
	subIdx := strings.Index(s[searchFrom:], "//")
	if subIdx < 0 {
		return s, "", nil
	}
	splitAt := searchFrom + subIdx
	repoURL := s[:splitAt]
	rawSub := s[splitAt+2:]
	if repoURL == "" {
		return "", "", fmt.Errorf("empty repository URL")
	}
	subpath, err := cleanSubpath(rawSub)
	if err != nil {
		return "", "", err
	}
	return repoURL, subpath, nil
}

func cleanSubpath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("empty subpath after //")
	}
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("subpath %q must be a clean relative path", raw)
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("subpath %q escapes repository root", raw)
	}
	return cleaned, nil
}
