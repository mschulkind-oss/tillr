package gatehints

import (
	"path"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr/disabledtests"
)

// GoSelectorSource maps a go-test selector to the red trunk source it names. The module
// suite check gets the module-relative form; go-affected gets the repository-relative form
// for a directory selector and the import path for an import-path selector.
func GoSelectorSource(checkID string) (RedTrunkHintSource, bool) {
	sel, ok := parseSelector(checkID)
	if !ok {
		return RedTrunkHintSource{}, false
	}
	ids := gatespans.GoSuiteProofIDs(checkID)
	if len(ids) == 0 {
		return RedTrunkHintSource{}, false
	}
	suiteUnit, affectedUnit := sel.Package+":"+sel.Test, sel.Package+":"+sel.Test
	if isDirSelector(sel.Package) {
		rel := strings.TrimPrefix(sel.Package, "./")
		suiteUnit = rel + ":" + sel.Test
		affectedUnit = path.Join(sel.Module, rel) + ":" + sel.Test
	}
	return RedTrunkHintSource{
		SourceCheckID: ids[0],
		ScopePaths:    []string{sel.Module + "/"},
		PriorityUnitsByCheck: map[string][]string{
			ids[0]:        {suiteUnit},
			"go-affected": {affectedUnit},
		},
	}, true
}

// GoSelectorDisabled reports whether a disabled entry covers the go-test selector. A
// directory selector is expanded with modulePath before comparison, so it matches
// import-path entries. A disabled parent covers its subtests; a disabled subtest does not
// cover its parent.
func GoSelectorDisabled(checkID, modulePath string, disabled disabledtests.List) bool {
	sel, ok := parseSelector(checkID)
	if !ok {
		return false
	}
	target, ok := importPathOf(sel.Package, modulePath)
	if !ok {
		return false
	}
	for _, g := range disabled.GoSelectors(sel.Module) {
		pkg, ok := importPathOf(g.Package, modulePath)
		if !ok || pkg != target {
			continue
		}
		if sel.Test == g.Test || strings.HasPrefix(sel.Test, g.Test+"/") {
			return true
		}
	}
	return false
}

// importPathOf expands a directory package with modulePath. A directory package matches
// nothing when modulePath is empty.
func importPathOf(pkg, modulePath string) (string, bool) {
	if !isDirSelector(pkg) {
		return pkg, true
	}
	if modulePath == "" {
		return "", false
	}
	return path.Join(modulePath, strings.TrimPrefix(pkg, "./")), true
}

func isDirSelector(pkg string) bool {
	return pkg == "." || strings.HasPrefix(pkg, "./")
}

// parseSelector parses a go-test selector whose package is an import path or a directory
// ("." or "./rel"). ParseGoSelector accepts only import paths, so a directory package is
// validated with a placeholder import path and then restored.
func parseSelector(checkID string) (disabledtests.GoSelector, bool) {
	if g, ok := disabledtests.ParseGoSelector(checkID); ok {
		return g, true
	}
	rest, found := strings.CutPrefix(checkID, "go-test:")
	if !found {
		return disabledtests.GoSelector{}, false
	}
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 || !isDirSelector(parts[1]) {
		return disabledtests.GoSelector{}, false
	}
	g, ok := disabledtests.ParseGoSelector("go-test:" + parts[0] + ":placeholder:" + parts[2])
	if !ok {
		return disabledtests.GoSelector{}, false
	}
	g.Package = parts[1]
	return g, true
}
