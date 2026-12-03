// Architecture and invariants: docs/reference/tillr-request-amendment.md Section 5
package item

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// DenyListPath is the repository-relative path of the tracked deny-list policy.
const DenyListPath = "config/tillr/deny-list.json"

// DenyEntry is one entry in config/tillr/deny-list.json.
type DenyEntry struct {
	Path    string `json:"path,omitempty"`
	Content string `json:"content,omitempty"`
	Reason  string `json:"reason"`
}

// DenyList holds the entries read from a repository's config/tillr/deny-list.json.
// Repositories without that file have an empty DenyList.
type DenyList struct {
	Entries []DenyEntry
}

// ReadDenyList reads root/config/tillr/deny-list.json before a store transaction opens.
// An absent file returns an empty DenyList and no error.
func ReadDenyList(root string) (DenyList, error) {
	if root == "" {
		return DenyList{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(DenyListPath)))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DenyList{}, nil
		}
		return DenyList{}, Usagef("reading %s: %v", DenyListPath, err)
	}
	var file struct {
		Entries []DenyEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return DenyList{}, Usagef("parsing %s: %v", DenyListPath, err)
	}
	for _, entry := range file.Entries {
		if strings.TrimSpace(entry.Reason) == "" || !((strings.TrimSpace(entry.Path) != "" && entry.Content == "") || (entry.Path == "" && entry.Content == "item-declaration")) {
			return DenyList{}, Usagef("invalid entry in %s: %+v", DenyListPath, entry)
		}
	}
	return DenyList{Entries: file.Entries}, nil
}

// CheckPaths refuses when any declared path falls under a path entry of d.
// Content entries name candidate-diff rules rather than path prefixes and are skipped here.
func (d DenyList) CheckPaths(itemID string, paths []string) error {
	if len(d.Entries) == 0 || len(paths) == 0 {
		return nil
	}
	for _, raw := range paths {
		clean, ok := cleanDenyCheckPath(raw)
		if !ok {
			continue
		}
		for _, entry := range d.Entries {
			if entry.Path == "" {
				continue
			}
			denied, ok := cleanDenyCheckPath(entry.Path)
			if !ok {
				continue
			}
			if denied == ".forks" {
				if _, _, _, isCheckout := ForkCheckoutPath(strings.TrimSpace(filepath.ToSlash(raw))); isCheckout {
					continue
				}
			}
			if clean == denied || strings.HasPrefix(clean, denied+"/") {
				return Rejectionf("denied-path", itemID, "declared path %q matches denied entry %q (%s)", raw, entry.Path, entry.Reason)
			}
		}
	}
	return nil
}

func cleanDenyCheckPath(raw string) (string, bool) {
	s := strings.TrimSpace(filepath.ToSlash(raw))
	s = strings.TrimLeft(s, "/")
	if s == "" {
		return "", false
	}
	clean := path.Clean(s)
	if clean == "." || clean == "" {
		return "", false
	}
	return clean, true
}

func addedAllowedPaths(stored, next []string) []string {
	if len(stored) == 0 || len(next) == 0 {
		return next
	}
	seen := make(map[string]bool, len(stored))
	for _, p := range stored {
		if clean, ok := cleanDenyCheckPath(p); ok {
			seen[clean] = true
		}
	}
	var added []string
	for _, p := range next {
		clean, ok := cleanDenyCheckPath(p)
		if !ok || !seen[clean] {
			added = append(added, p)
		}
	}
	return added
}
