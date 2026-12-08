// Architecture and invariants: docs/reference/tillr-request-amendment.md Section 5
package item

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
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

var (
	watchInvestigateCmdRe = regexp.MustCompile(`(?m)(?:^|[\s` + "`" + `"'|(;&])tillr(?:\s+watch|-watch)\s+investigate\b([^\r\n]*)`)
	storeOrStateFlagRe    = regexp.MustCompile(`(?:^|\s)--(?:store|state)(?:=|\s|$)`)
	deniedStorePathRe     = regexp.MustCompile(`(?:^|\s)--(?:store|state)(?:=|\s+)(\.?/)?\.tillr(?:/|\s|$)`)
	itemDeclarationAttrRe = regexp.MustCompile(`<!--\s*tillr:\s*item\b[^>]*-->`)
)

func (d DenyList) pathEntry(target string) (DenyEntry, bool) {
	want, ok := cleanDenyCheckPath(target)
	if !ok {
		return DenyEntry{}, false
	}
	for _, entry := range d.Entries {
		if entry.Path == "" {
			continue
		}
		if clean, ok := cleanDenyCheckPath(entry.Path); ok && clean == want {
			return entry, true
		}
	}
	return DenyEntry{}, false
}

func (d DenyList) contentEntry(target string) (DenyEntry, bool) {
	for _, entry := range d.Entries {
		if entry.Content == target {
			return entry, true
		}
	}
	return DenyEntry{}, false
}

// CheckRequestBoilerplate rejects known deny-list-violating command or directive
// boilerplate in request words and criteria at filing time while sparing
// negative mentions of path names in prose (D-RA13).
func (d DenyList) CheckRequestBoilerplate(itemID string, words []byte, criteria []string) error {
	if len(d.Entries) == 0 {
		return nil
	}
	texts := make([]string, 0, 1+len(criteria))
	if len(words) > 0 {
		texts = append(texts, string(words))
	}
	texts = append(texts, criteria...)

	if entry, ok := d.pathEntry(".tillr"); ok {
		for _, text := range texts {
			for _, m := range watchInvestigateCmdRe.FindAllStringSubmatch(text, -1) {
				rest := ""
				if len(m) > 1 {
					rest = m[1]
				}
				if !storeOrStateFlagRe.MatchString(rest) {
					return Rejectionf("denied-boilerplate", itemID, "request text contains `tillr watch investigate` without `--store` or `--state`, which targets denied path %q (%s); remove the store-mutating command or pass an explicit non-denied store path", entry.Path, entry.Reason)
				}
			}
			if deniedStorePathRe.MatchString(text) {
				return Rejectionf("denied-boilerplate", itemID, "request text targets denied path %q via `--store`/`--state` (%s); remove the store-mutating command", entry.Path, entry.Reason)
			}
		}
	}

	if entry, ok := d.contentEntry("item-declaration"); ok {
		for _, text := range texts {
			for _, m := range itemDeclarationAttrRe.FindAllString(text, -1) {
				if strings.Contains(m, "=") {
					return Rejectionf("denied-boilerplate", itemID, "request text contains an item declaration (`<!-- tillr: item ... -->`), which is forbidden (%s); file a plain request without document item blocks", entry.Reason)
				}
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
