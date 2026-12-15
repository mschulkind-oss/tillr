package item

import (
	"encoding/json"

	"github.com/mschulkind-oss/tillr/settings"
)

// checkSharedPaths refuses a shared_paths entry that is not a repo-relative scope glob, or
// that overlaps a deny-list entry. shared_paths can widen a drain's [scope] owns, never the
// repository deny-list, so the check runs at filing and at edit.
func checkSharedPaths(itemID string, paths []string, denyList DenyList) error {
	for _, p := range paths {
		if !settings.ValidScopePattern(p) {
			return Rejectionf("shared-path-invalid", itemID, "shared_paths carries %q: a shared path is a repo-relative glob with no leading /, no leading ./, and no .. segment", p)
		}
		for _, entry := range denyList.Entries {
			denied, ok := cleanDenyCheckPath(entry.Path)
			if !ok {
				continue
			}
			// A directory entry denies everything beneath it, so a glob that overlaps the
			// directory's contents is refused as well as one that overlaps its name.
			if settings.ScopePatternsOverlap(p, denied) || settings.ScopePatternsOverlap(p, denied+"/") {
				return Rejectionf("denied-path", itemID, "shared path %q overlaps denied entry %q (%s)", p, entry.Path, entry.Reason)
			}
		}
	}
	return denyList.CheckPaths(itemID, paths)
}

// encodeSharedPaths is the column's value: the list as JSON text.
func encodeSharedPaths(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(paths)
	if err != nil {
		return "", Internalf("encoding shared_paths: %v", err)
	}
	return string(raw), nil
}

// decodeSharedPaths reads the column back. An empty value is no shared path, which is every
// item stored before the column existed.
func decodeSharedPaths(stored string) ([]string, error) {
	if stored == "" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(stored), &paths); err != nil {
		return nil, Internalf("reading shared_paths: %v", err)
	}
	return paths, nil
}
