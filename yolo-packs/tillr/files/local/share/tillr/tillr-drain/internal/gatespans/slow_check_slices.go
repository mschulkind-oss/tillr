package gatespans

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// SlowCheckSliceKindPackage identifies a per-package slice of a slow check.
	SlowCheckSliceKindPackage = "pkg"

	// SlowCheckSliceKindTest identifies a per-test slice of a slow check or package.
	SlowCheckSliceKindTest = "test"

	// MaxSlowCheckSlicesPerCheck caps how many focused per-package or per-test
	// slices are filed for one slow check or package so a single slow run does
	// not flood the queue.
	MaxSlowCheckSlicesPerCheck = 3

	// MinSlowTestSliceElapsedMS is the minimum individual test duration (ms)
	// required for a test to merit its own per-test slice.
	MinSlowTestSliceElapsedMS = 1000
)

type slowCheckSlice struct {
	BaseID       string
	Title        string
	SliceKind    string // "", SlowCheckSliceKindPackage, or SlowCheckSliceKindTest
	SliceTarget  string // package path or test name (empty for whole-check fallback)
	AllowedPaths []string
	Profile      SlownessCheckProfile
	ProfileBytes []byte
}

func sanitizeSlowCheckSlug(raw string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(raw))
	for strings.Contains(slug, "--") {
		slug = strings.ReplaceAll(slug, "--", "-")
	}
	return strings.Trim(slug, "-")
}

func shortDisplayPackage(pkg string) string {
	trimmed := strings.TrimSpace(pkg)
	if _, after, ok := strings.Cut(trimmed, "github.com/mschulkind-oss/"); ok && after != "" {
		return strings.Trim(after, "/")
	}
	return strings.Trim(strings.TrimPrefix(trimmed, "tools/"), "/")
}

func boundedSlowCheckSlug(raw string, maxLen int) string {
	slug := sanitizeSlowCheckSlug(raw)
	if slug == "" {
		return "slice"
	}
	if maxLen > 0 && len(slug) > maxLen {
		slug = strings.TrimRight(slug[:maxLen], "-._")
		if slug == "" {
			return "slice"
		}
	}
	return slug
}

// SlowCheckSliceID answers a deterministic, collision-free item id
// (`slow-check-<check>-<kind>-<target>-<hash>`) for a scoped per-package or
// per-test slice of checkID. When kind or target is empty it falls back to
// SlowCheckBaseID(checkID).
func SlowCheckSliceID(checkID, kind, target string) string {
	checkID = strings.TrimSpace(checkID)
	kind = strings.TrimSpace(kind)
	target = strings.TrimSpace(target)
	if kind == "" || target == "" {
		return SlowCheckBaseID(checkID)
	}
	kindSlug := sanitizeSlowCheckSlug(kind)
	if kindSlug == "" {
		return SlowCheckBaseID(checkID)
	}
	checkDisplay := shortDisplayPackage(checkID)
	if checkDisplay == "" {
		checkDisplay = checkID
	}
	targetDisplay := shortDisplayPackage(target)
	if kind == SlowCheckSliceKindTest {
		if idx := strings.LastIndex(target, "/"); idx >= 0 && idx+1 < len(target) {
			candidate := target[idx+1:]
			if strings.HasPrefix(candidate, "Test") {
				targetDisplay = candidate
			}
		}
	}
	if targetDisplay == "" {
		targetDisplay = target
	}
	sum := sha256.Sum256([]byte(checkID + "\x00" + kind + "\x00" + target))
	hash := hex.EncodeToString(sum[:4])
	return fmt.Sprintf("%s%s-%s-%s-%s",
		drainmodel.SlowCheckPrefix,
		boundedSlowCheckSlug(checkDisplay, 28),
		kindSlug,
		boundedSlowCheckSlug(targetDisplay, 28),
		hash,
	)
}

func fallbackSlowCheckSlice(checkID string, allowedPaths []string, prof SlownessCheckProfile, profBytes []byte) slowCheckSlice {
	return slowCheckSlice{
		BaseID:       SlowCheckBaseID(checkID),
		Title:        fmt.Sprintf("speed up slow check `%s`", checkID),
		AllowedPaths: allowedPaths,
		Profile:      prof,
		ProfileBytes: profBytes,
	}
}

func planCheckSlowSlices(root, checkID string, prof SlownessCheckProfile, rawProfileBytes []byte) []slowCheckSlice {
	type testKey struct {
		pkg  string
		test string
	}
	bestByKey := map[testKey]SlownessTestEntry{}
	for _, tt := range prof.TopTests {
		if tt.Cached {
			continue
		}
		testName := strings.TrimSpace(tt.Test)
		if testName == "" || tt.ElapsedMS < MinSlowTestSliceElapsedMS {
			continue
		}
		pkg := strings.TrimSpace(tt.Package)
		k := testKey{pkg: pkg, test: testName}
		if prev, ok := bestByKey[k]; !ok || tt.ElapsedMS > prev.ElapsedMS {
			tt.Package = pkg
			tt.Test = testName
			bestByKey[k] = tt
		}
	}

	qualifying := make([]SlownessTestEntry, 0, len(bestByKey))
	pkgTotals := map[string]int64{}
	pkgTests := map[string][]SlownessTestEntry{}
	for _, tt := range bestByKey {
		qualifying = append(qualifying, tt)
		if tt.Package != "" {
			pkgTotals[tt.Package] += tt.ElapsedMS
			pkgTests[tt.Package] = append(pkgTests[tt.Package], tt)
		}
	}

	// Branch 1: Multiple distinct packages -> file per-package slices (capped to MaxSlowCheckSlicesPerCheck).
	if len(pkgTotals) >= 2 {
		pkgs := make([]string, 0, len(pkgTotals))
		for pkg := range pkgTotals {
			pkgs = append(pkgs, pkg)
		}
		sort.Slice(pkgs, func(i, j int) bool {
			if pkgTotals[pkgs[i]] != pkgTotals[pkgs[j]] {
				return pkgTotals[pkgs[i]] > pkgTotals[pkgs[j]]
			}
			return pkgs[i] < pkgs[j]
		})
		if len(pkgs) > MaxSlowCheckSlicesPerCheck {
			pkgs = pkgs[:MaxSlowCheckSlicesPerCheck]
		}
		slices := make([]slowCheckSlice, 0, len(pkgs))
		for _, pkg := range pkgs {
			tests := pkgTests[pkg]
			sort.Slice(tests, func(i, j int) bool {
				if tests[i].ElapsedMS != tests[j].ElapsedMS {
					return tests[i].ElapsedMS > tests[j].ElapsedMS
				}
				return tests[i].Test < tests[j].Test
			})
			dirRel := resolvePackageDirRel(root, pkg)
			var allowed []string
			if dirRel != "" {
				allowed = []string{dirRel}
			}
			scopedProf := filterProfileForPackage(prof, pkg, dirRel, tests)
			scopedBytes := rewriteProfileBytes(rawProfileBytes, scopedProf)
			label := shortDisplayPackage(pkg)
			if label == "" {
				label = pkg
			}
			slices = append(slices, slowCheckSlice{
				BaseID:       SlowCheckSliceID(checkID, SlowCheckSliceKindPackage, pkg),
				Title:        fmt.Sprintf("speed up slow check `%s` (%s)", checkID, label),
				SliceKind:    SlowCheckSliceKindPackage,
				SliceTarget:  pkg,
				AllowedPaths: allowed,
				Profile:      scopedProf,
				ProfileBytes: scopedBytes,
			})
		}
		return slices
	}

	// Branch 2: Single package (or package-less) with multiple slow individual tests -> file per-test slices.
	if len(qualifying) >= 2 {
		sort.Slice(qualifying, func(i, j int) bool {
			if qualifying[i].ElapsedMS != qualifying[j].ElapsedMS {
				return qualifying[i].ElapsedMS > qualifying[j].ElapsedMS
			}
			if qualifying[i].Package != qualifying[j].Package {
				return qualifying[i].Package < qualifying[j].Package
			}
			return qualifying[i].Test < qualifying[j].Test
		})
		if len(qualifying) > MaxSlowCheckSlicesPerCheck {
			qualifying = qualifying[:MaxSlowCheckSlicesPerCheck]
		}
		slices := make([]slowCheckSlice, 0, len(qualifying))
		for _, tt := range qualifying {
			sliceKey := tt.Test
			if tt.Package != "" && tt.Package != checkID {
				sliceKey = tt.Package + "/" + tt.Test
			}
			dirRel := resolvePackageDirRel(root, tt.Package)
			var allowed []string
			if dirRel != "" {
				allowed = []string{dirRel}
			}
			scopedProf := filterProfileForTest(prof, tt, dirRel)
			scopedBytes := rewriteProfileBytes(rawProfileBytes, scopedProf)
			slices = append(slices, slowCheckSlice{
				BaseID:       SlowCheckSliceID(checkID, SlowCheckSliceKindTest, sliceKey),
				Title:        fmt.Sprintf("speed up slow test `%s` in `%s`", tt.Test, checkID),
				SliceKind:    SlowCheckSliceKindTest,
				SliceTarget:  sliceKey,
				AllowedPaths: allowed,
				Profile:      scopedProf,
				ProfileBytes: scopedBytes,
			})
		}
		return slices
	}

	// Branch 3: No multi-slice breakdown -> fallback to single coarse check item.
	return []slowCheckSlice{fallbackSlowCheckSlice(checkID, nil, prof, rawProfileBytes)}
}

func planPackageSlowSlices(
	root, pkg string,
	entries []SlownessTestEntry,
	topN int,
	allowedPaths []string,
	prof SlownessCheckProfile,
	profBytes []byte,
) []slowCheckSlice {
	qualifying := make([]SlownessTestEntry, 0, len(entries))
	for _, tt := range entries {
		if tt.Cached {
			continue
		}
		if strings.TrimSpace(tt.Test) == "" || tt.ElapsedMS < MinSlowTestSliceElapsedMS {
			continue
		}
		qualifying = append(qualifying, tt)
	}
	if len(qualifying) == 0 {
		return []slowCheckSlice{fallbackSlowCheckSlice(pkg, allowedPaths, prof, profBytes)}
	}
	maxSlices := MaxSlowCheckSlicesPerCheck
	if topN > 0 && topN < maxSlices {
		maxSlices = topN
	}
	if len(qualifying) > maxSlices {
		qualifying = qualifying[:maxSlices]
	}
	dirRel := resolvePackageDirRel(root, pkg)
	label := shortDisplayPackage(pkg)
	if label == "" {
		label = pkg
	}
	slices := make([]slowCheckSlice, 0, len(qualifying))
	for _, tt := range qualifying {
		scopedProf := filterProfileForTest(prof, tt, dirRel)
		scopedBytes := rewriteProfileBytes(profBytes, scopedProf)
		slices = append(slices, slowCheckSlice{
			BaseID:       SlowCheckSliceID(pkg, SlowCheckSliceKindTest, tt.Test),
			Title:        fmt.Sprintf("speed up slow test `%s` in `%s`", tt.Test, label),
			SliceKind:    SlowCheckSliceKindTest,
			SliceTarget:  tt.Test,
			AllowedPaths: allowedPaths,
			Profile:      scopedProf,
			ProfileBytes: scopedBytes,
		})
	}
	return slices
}

func fileMatchesPackageScope(file, pkg, dirRel string) bool {
	f := filepath.ToSlash(strings.TrimSpace(file))
	if f == "" {
		return false
	}
	if dirRel != "" {
		prefix := strings.TrimSuffix(filepath.ToSlash(dirRel), "/") + "/"
		if strings.HasPrefix(f, prefix) || f == strings.TrimSuffix(prefix, "/") {
			return true
		}
	}
	if short := shortDisplayPackage(pkg); short != "" {
		if strings.HasPrefix(f, short+"/") || strings.HasPrefix(f, "tools/"+short+"/") {
			return true
		}
	}
	return false
}

func testNameMatches(entryTest, candidate string) bool {
	a := strings.TrimSpace(entryTest)
	b := strings.TrimSpace(candidate)
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func filterProfileForPackage(base SlownessCheckProfile, pkg, dirRel string, pkgTests []SlownessTestEntry) SlownessCheckProfile {
	out := base
	out.TopTests = append([]SlownessTestEntry(nil), pkgTests...)
	var subBuilds []SlownessSubprocessBuild
	for _, sb := range base.Builds.TestSubprocessBuilds {
		if fileMatchesPackageScope(sb.File, pkg, dirRel) {
			subBuilds = append(subBuilds, sb)
		}
	}
	out.Builds.TestSubprocessBuilds = subBuilds
	var findings []SlownessStructuralFinding
	for _, sf := range base.StructuralFindings {
		if fileMatchesPackageScope(sf.File, pkg, dirRel) {
			findings = append(findings, sf)
		}
	}
	out.StructuralFindings = findings
	return out
}

func filterProfileForTest(base SlownessCheckProfile, tt SlownessTestEntry, dirRel string) SlownessCheckProfile {
	out := base
	out.TopTests = []SlownessTestEntry{tt}
	var subBuilds []SlownessSubprocessBuild
	for _, sb := range base.Builds.TestSubprocessBuilds {
		if testNameMatches(tt.Test, sb.Test) && (dirRel == "" || fileMatchesPackageScope(sb.File, tt.Package, dirRel)) {
			subBuilds = append(subBuilds, sb)
		}
	}
	out.Builds.TestSubprocessBuilds = subBuilds
	var findings []SlownessStructuralFinding
	for _, sf := range base.StructuralFindings {
		if testNameMatches(tt.Test, sf.Symbol) && (dirRel == "" || fileMatchesPackageScope(sf.File, tt.Package, dirRel)) {
			findings = append(findings, sf)
		}
	}
	out.StructuralFindings = findings
	return out
}

func rewriteProfileBytes(raw []byte, scoped SlownessCheckProfile) []byte {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil && obj != nil {
		if checksRaw, err := json.Marshal([]SlownessCheckProfile{scoped}); err == nil {
			obj["checks"] = checksRaw
			if merged, err := json.MarshalIndent(obj, "", "  "); err == nil {
				return append(merged, '\n')
			}
		}
	}
	prof := SlownessProfile{
		RecordVersion: 1,
		Kind:          "gate.slowness-profile",
		Checks:        []SlownessCheckProfile{scoped},
	}
	fallback, _ := json.MarshalIndent(prof, "", "  ")
	return append(fallback, '\n')
}

func hasOpenSlowCheckBase(ctx context.Context, s *store.Store, baseID string) (bool, error) {
	var open bool
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, qErr := r.Query(`SELECT state FROM items WHERE item_id = ? OR item_id GLOB ? ORDER BY item_id ASC`,
			baseID, baseID+"-[0-9]*")
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var state string
			if err := rows.Scan(&state); err != nil {
				return err
			}
			if !declared.Parsed.IsFinished(state) {
				open = true
				return nil
			}
		}
		return rows.Err()
	})
	return open, err
}

func goTestRunPattern(testName string) string {
	parts := strings.Split(strings.TrimSpace(testName), "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}
