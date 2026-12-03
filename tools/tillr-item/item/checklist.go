package item

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	// MaxChecklistSteps bounds the number of steps in one tracked checklist file.
	MaxChecklistSteps = 8
	// ChecklistVersion is the supported schema version for config/tillr/checklists/<name>.json.
	ChecklistVersion = 1

	maxChecklistSummaryBytes = 300
	maxChecklistStepBytes    = 500
)

var (
	checklistNamePattern   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	checklistStepIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

// ChecklistStep is one checkable requirement inside a tracked checklist file.
type ChecklistStep struct {
	ID         string `json:"id,omitempty"`
	Text       string `json:"text"`
	ClaimClass string `json:"claim_class,omitempty"`
}

// Checklist is one decoded config/tillr/checklists/<name>.json declaration.
type Checklist struct {
	Checklist string          `json:"checklist"`
	Version   int             `json:"version"`
	Summary   string          `json:"summary,omitempty"`
	Steps     []ChecklistStep `json:"steps"`
	SHA256    string          `json:"-"`
}

// AppliedChecklist records which tracked checklist supplied which criteria on an item.
type AppliedChecklist struct {
	Name         string   `json:"name"`
	SHA256       string   `json:"sha256"`
	CriterionIDs []string `json:"criterion_ids"`
}

// ReadChecklists loads and validates each named checklist strictly inside
// <root>/config/tillr/checklists/<name>.json, deduplicating names in first-seen order.
// It never falls back to $TILLR_INSTALL_ROOT and runs before any store transaction opens.
func ReadChecklists(root string, names []string) ([]Checklist, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, Internalf("resolving repository root %q: %v", root, err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			evalRoot = absRoot
		} else {
			return nil, Internalf("resolving repository root %q: %v", root, err)
		}
	}

	seen := make(map[string]bool, len(names))
	var out []Checklist
	for _, name := range names {
		if !checklistNamePattern.MatchString(name) {
			return nil, Rejectionf("checklist-name", "", "checklist name %q must match ^[a-z][a-z0-9-]{0,62}$ (bare slug, no path or .json suffix)", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true

		relPath := filepath.Join("config", "tillr", "checklists", name+".json")
		fullPath := filepath.Join(absRoot, relPath)
		info, err := os.Lstat(fullPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, Rejectionf("checklist-missing", "", "checklist %q not found at %s under %s", name, filepath.ToSlash(relPath), root)
			}
			return nil, Rejectionf("checklist-missing", "", "checklist %q at %s under %s: %v", name, filepath.ToSlash(relPath), root, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			evalFile, err := filepath.EvalSymlinks(fullPath)
			if err != nil {
				return nil, Rejectionf("checklist-name", "", "checklist %q at %s is an invalid symlink: %v", name, filepath.ToSlash(relPath), err)
			}
			if !isContainedInRoot(evalRoot, evalFile) {
				return nil, Rejectionf("checklist-name", "", "checklist %q at %s escapes repository root %s", name, filepath.ToSlash(relPath), root)
			}
			fullPath = evalFile
		} else {
			evalFile, err := filepath.EvalSymlinks(fullPath)
			if err != nil {
				return nil, Rejectionf("checklist-missing", "", "checklist %q at %s under %s: %v", name, filepath.ToSlash(relPath), root, err)
			}
			if !isContainedInRoot(evalRoot, evalFile) {
				return nil, Rejectionf("checklist-name", "", "checklist %q at %s escapes repository root %s", name, filepath.ToSlash(relPath), root)
			}
			fullPath = evalFile
		}
		fileInfo, err := os.Stat(fullPath)
		if err != nil {
			return nil, Rejectionf("checklist-missing", "", "checklist %q at %s under %s: %v", name, filepath.ToSlash(relPath), root, err)
		}
		if fileInfo.IsDir() || !fileInfo.Mode().IsRegular() {
			return nil, Rejectionf("checklist-name", "", "checklist %q at %s is not a regular file", name, filepath.ToSlash(relPath))
		}

		raw, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, Rejectionf("checklist-missing", "", "reading %s: %v", filepath.ToSlash(relPath), err)
		}
		cl, err := parseChecklist(name, filepath.ToSlash(relPath), raw)
		if err != nil {
			return nil, err
		}
		out = append(out, cl)
	}
	return out, nil
}

func isContainedInRoot(evalRoot, evalPath string) bool {
	rel, err := filepath.Rel(evalRoot, evalPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func parseChecklist(name, relPath string, raw []byte) (Checklist, error) {
	if !utf8.Valid(raw) {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: content must be valid UTF-8", relPath)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var rawObj json.RawMessage
	if err := dec.Decode(&rawObj); err != nil {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: invalid JSON: %v", relPath, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Checklist{}, Rejectionf("checklist-invalid", "", "%s: expected one JSON object, found trailing tokens", relPath)
		}
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: trailing data: %v", relPath, err)
	}
	if err := checkChecklistJSONKeys(rawObj, reflect.TypeFor[Checklist](), "checklist"); err != nil {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: %v", relPath, err)
	}
	var cl Checklist
	strict := json.NewDecoder(bytes.NewReader(rawObj))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&cl); err != nil {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: %v", relPath, err)
	}
	if cl.Checklist != name {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: \"checklist\" must equal %q (got %q)", relPath, name, cl.Checklist)
	}
	if cl.Version != ChecklistVersion {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: \"version\" must equal %d (got %d)", relPath, ChecklistVersion, cl.Version)
	}
	summary := strings.TrimSpace(cl.Summary)
	if strings.ContainsAny(summary, "\r\n") || len(summary) > maxChecklistSummaryBytes {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: \"summary\" must be a single line of at most %d bytes", relPath, maxChecklistSummaryBytes)
	}
	cl.Summary = summary
	if len(cl.Steps) == 0 || len(cl.Steps) > MaxChecklistSteps {
		return Checklist{}, Rejectionf("checklist-invalid", "", "%s: \"steps\" must contain 1..%d entries (got %d)", relPath, MaxChecklistSteps, len(cl.Steps))
	}
	seenIDs := make(map[string]bool, len(cl.Steps))
	seenTexts := make(map[string]bool, len(cl.Steps))
	for i := range cl.Steps {
		st := &cl.Steps[i]
		if st.ID != "" {
			if !checklistStepIDPattern.MatchString(st.ID) {
				return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].id %q must match ^[a-z][a-z0-9-]{0,31}$", relPath, i, st.ID)
			}
			if seenIDs[st.ID] {
				return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].id %q is duplicated", relPath, i, st.ID)
			}
			seenIDs[st.ID] = true
		}
		text := strings.TrimSpace(st.Text)
		if text == "" || len(text) > maxChecklistStepBytes || strings.ContainsAny(text, "\r\n") {
			return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].text must be a non-empty single line of at most %d bytes", relPath, i, maxChecklistStepBytes)
		}
		if strings.Contains(text, "{{") {
			return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].text carries literal `{{`, which the brief template reads as a placeholder", relPath, i)
		}
		if seenTexts[text] {
			return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].text duplicates an earlier step", relPath, i)
		}
		seenTexts[text] = true
		st.Text = text
		if st.ClaimClass == "" {
			st.ClaimClass = ClaimVerification
		} else if err := validateClaimClass(st.ClaimClass, ""); err != nil {
			return Checklist{}, Rejectionf("checklist-invalid", "", "%s: steps[%d].claim_class: %v", relPath, i, err)
		}
		if ownerCriterion.MatchString(st.Text) && st.ClaimClass != ClaimOwnerOnly {
			return Checklist{}, Rejectionf("owner-criterion-untyped", "", "%s: steps[%d] is an owner decision criterion and must have claim_class %q", relPath, i, ClaimOwnerOnly)
		}
	}
	cl.SHA256 = fmt.Sprintf("%x", sha256.Sum256(raw))
	return cl, nil
}

func checkChecklistJSONKeys(raw json.RawMessage, shape reflect.Type, key string) error {
	if shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.String, reflect.Int, reflect.Bool:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: null is not a %s", key, shape.Kind())
		}
	case reflect.Struct:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: expected an object, got null", key)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		opening, err := dec.Token()
		if err != nil || opening != json.Delim('{') {
			return fmt.Errorf("%s: expected an object", key)
		}
		fields := make(map[string]reflect.Type, shape.NumField())
		for i := 0; i < shape.NumField(); i++ {
			field := shape.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			fields[name] = field.Type
		}
		seen := make(map[string]bool, len(fields))
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			name, ok := tok.(string)
			if !ok {
				return fmt.Errorf("%s: expected a key", key)
			}
			if seen[name] {
				return fmt.Errorf("%s: duplicate key %q", key, name)
			}
			seen[name] = true
			fieldType, ok := fields[name]
			if !ok {
				return fmt.Errorf("%s: unknown key %q", key, name)
			}
			var val json.RawMessage
			if err := dec.Decode(&val); err != nil {
				return fmt.Errorf("%s.%s: %w", key, name, err)
			}
			if err := checkChecklistJSONKeys(val, fieldType, key+"."+name); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: expected an array, got null", key)
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		for i, entry := range entries {
			if err := checkChecklistJSONKeys(entry, shape.Elem(), fmt.Sprintf("%s[%d]", key, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// CriterionOrderSQL returns a SQLite ORDER BY expression sorting c<N> criteria numerically
// (c1, c2, ..., c10, c16) followed by non-c<N> criterion IDs in lexical order.
func CriterionOrderSQL(col string) string {
	if col == "" {
		col = "criterion_id"
	}
	return fmt.Sprintf(
		"CASE WHEN %s GLOB 'c[0-9]*' AND SUBSTR(%s, 2) NOT GLOB '*[^0-9]*' THEN 0 ELSE 1 END, "+
			"CASE WHEN %s GLOB 'c[0-9]*' AND SUBSTR(%s, 2) NOT GLOB '*[^0-9]*' THEN CAST(SUBSTR(%s, 2) AS INTEGER) ELSE 0 END, %s",
		col, col, col, col, col, col,
	)
}

func parseCriterionNum(id string) (int, bool) {
	if len(id) < 2 || id[0] != 'c' {
		return 0, false
	}
	for i := 1; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(id[1:])
	if err != nil {
		return 0, false
	}
	return n, true
}

// CompareCriterionID orders c<N> criterion IDs numerically and non-c<N> IDs lexically after them.
func CompareCriterionID(a, b string) int {
	na, oka := parseCriterionNum(a)
	nb, okb := parseCriterionNum(b)
	if oka != okb {
		if oka {
			return -1
		}
		return 1
	}
	if oka && na != nb {
		return cmp.Compare(na, nb)
	}
	return cmp.Compare(a, b)
}

// SortCriteria sorts items in place by natural c<N> criterion ID order.
func SortCriteria[T any](items []T, id func(T) string) {
	slices.SortStableFunc(items, func(a, b T) int {
		return CompareCriterionID(id(a), id(b))
	})
}

func hasChecklistCriteriaTable(r *store.Reader) (bool, error) {
	var present bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_checklist_criteria')`).Scan(&present); err != nil {
		return false, Internalf("checking item_checklist_criteria table: %v", err)
	}
	return present, nil
}

func readChecklistCriterionIDs(r *store.Reader, itemID string) (map[string]bool, error) {
	present, err := hasChecklistCriteriaTable(r)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	rows, err := r.Query(`SELECT criterion_id FROM item_checklist_criteria WHERE item_id = ?`, itemID)
	if err != nil {
		return nil, Internalf("reading checklist criteria for %q: %v", itemID, err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, Internalf("scanning checklist criterion for %q: %v", itemID, err)
		}
		out[cid] = true
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading checklist criteria for %q: %v", itemID, err)
	}
	return out, nil
}

func readAppliedChecklists(r *store.Reader, itemID string) ([]AppliedChecklist, error) {
	present, err := hasChecklistCriteriaTable(r)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT criterion_id, checklist_name, checklist_sha256 FROM item_checklist_criteria WHERE item_id = ? ORDER BY `+CriterionOrderSQL("criterion_id"),
		itemID,
	)
	if err != nil {
		return nil, Internalf("reading applied checklists for %q: %v", itemID, err)
	}
	defer rows.Close()
	var order []string
	byName := map[string]*AppliedChecklist{}
	for rows.Next() {
		var cid, name, sha string
		if err := rows.Scan(&cid, &name, &sha); err != nil {
			return nil, Internalf("scanning applied checklist for %q: %v", itemID, err)
		}
		ac, ok := byName[name]
		if !ok {
			ac = &AppliedChecklist{Name: name, SHA256: sha}
			byName[name] = ac
			order = append(order, name)
		}
		ac.CriterionIDs = append(ac.CriterionIDs, cid)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading applied checklists for %q: %v", itemID, err)
	}
	if len(order) == 0 {
		return nil, nil
	}
	out := make([]AppliedChecklist, 0, len(order))
	for _, name := range order {
		ac := byName[name]
		SortCriteria(ac.CriterionIDs, func(s string) string { return s })
		out = append(out, *ac)
	}
	return out, nil
}

func init() {
	if err := store.RegisterDDL("item-checklist-criteria", `CREATE TABLE IF NOT EXISTS item_checklist_criteria (
 item_id TEXT NOT NULL REFERENCES items(item_id),
 criterion_id TEXT NOT NULL,
 checklist_name TEXT NOT NULL,
 checklist_sha256 TEXT NOT NULL,
 step_index INTEGER NOT NULL,
 step_id TEXT NOT NULL DEFAULT '',
 PRIMARY KEY (item_id, criterion_id),
 FOREIGN KEY (item_id, criterion_id) REFERENCES item_criteria(item_id, criterion_id) ON DELETE CASCADE
);`); err != nil {
		panic(err)
	}
}
