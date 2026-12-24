package docquestions

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/pelletier/go-toml/v2"
)

// StageRole constants describe what a document's stage owes.
const (
	StageRoleOpen  = "open"
	StageRoleReady = "ready"
	StageRoleBuilt = "built"
	StageRoleDone  = "done"
)

// QuestionAnswered is the one state that settles a question. Every other state is
// unanswered.
const QuestionAnswered = "answered"

// DefaultStages returns the built-in stage-role defaults used when .vantage.toml
// is absent or declares no [planning.stages] table.
func DefaultStages() map[string]string {
	return map[string]string{
		"SKETCH":     StageRoleOpen,
		"DESIGN":     StageRoleOpen,
		"DECIDED":    StageRoleReady,
		"BUILT":      StageRoleBuilt,
		"GRADUATED":  StageRoleDone,
		"SUPERSEDED": StageRoleDone,
		"CURRENT":    StageRoleDone,
	}
}

// Question is one question parsed from a design document.
type Question struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Title      string   `json:"title"`
	Line       int      `json:"line"`
	Preference bool     `json:"preference"`
	Leaning    string   `json:"leaning"`
	BlockedOn  Blockers `json:"blockedOn"`
	SourceDoc  string   `json:"sourceDoc,omitempty"`
}

// BlockerKind classifies one entry in a question's blockedOn list.
type BlockerKind string

const (
	BlockerKindTarget   BlockerKind = "target"
	BlockerKindExternal BlockerKind = "external"
	BlockerKindUnknown  BlockerKind = "unknown"
)

// Blocker is one structured entry in a question's blockedOn list.
type Blocker struct {
	Kind     BlockerKind `json:"kind"`
	Name     string      `json:"name,omitempty"`
	Raw      string      `json:"raw,omitempty"`
	Target   string      `json:"target,omitempty"`
	Fragment string      `json:"fragment,omitempty"`
}

// Display returns a stable human-readable string for the blocker.
func (b Blocker) Display() string {
	switch b.Kind {
	case BlockerKindTarget:
		if b.Target != "" && b.Fragment != "" {
			return b.Target + "#" + b.Fragment
		}
		if b.Target != "" {
			return b.Target
		}
		if b.Raw != "" {
			return b.Raw
		}
		return b.Name
	case BlockerKindExternal, BlockerKindUnknown:
		if b.Name != "" {
			return b.Name
		}
		return b.Raw
	default:
		if b.Name != "" {
			return b.Name
		}
		if b.Target != "" && b.Fragment != "" {
			return b.Target + "#" + b.Fragment
		}
		if b.Target != "" {
			return b.Target
		}
		return b.Raw
	}
}

// Blockers is a question's blockedOn list.
type Blockers []Blocker

// UnmarshalJSON accepts strings and structured blocker objects in one list.
func (b *Blockers) UnmarshalJSON(data []byte) error {
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	out := make(Blockers, 0, len(entries))
	for _, entry := range entries {
		var text string
		if json.Unmarshal(entry, &text) == nil {
			out = append(out, Blocker{
				Kind: BlockerKindExternal,
				Name: strings.TrimSpace(text),
			})
			continue
		}
		var object struct {
			Kind     string `json:"kind"`
			Name     string `json:"name"`
			Raw      string `json:"raw"`
			Target   string `json:"target"`
			Fragment string `json:"fragment"`
		}
		if err := json.Unmarshal(entry, &object); err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(object.Kind)) {
		case string(BlockerKindTarget):
			target := strings.TrimSpace(object.Target)
			if target != "" {
				target = cleanDocumentPath(target)
			}
			out = append(out, Blocker{
				Kind:     BlockerKindTarget,
				Raw:      strings.TrimSpace(object.Raw),
				Target:   target,
				Fragment: strings.TrimSpace(object.Fragment),
			})
		case string(BlockerKindExternal):
			out = append(out, Blocker{
				Kind: BlockerKindExternal,
				Name: strings.TrimSpace(object.Name),
			})
		default:
			var compact bytes.Buffer
			if err := json.Compact(&compact, entry); err != nil {
				return err
			}
			out = append(out, Blocker{
				Kind: BlockerKindUnknown,
				Name: compact.String(),
			})
		}
	}
	*b = out
	return nil
}

// FirstUnanswered answers the first question in document order that is not settled.
func FirstUnanswered(questions []Question) (Question, bool) {
	for _, question := range questions {
		if question.State != QuestionAnswered {
			return question, true
		}
	}
	return Question{}, false
}

// WithoutQuestions answers the questions whose ids are not in ids, in the same order.
func WithoutQuestions(questions []Question, ids []string) []Question {
	if len(ids) == 0 {
		return questions
	}
	kept := make([]Question, 0, len(questions))
	for _, question := range questions {
		if !slices.Contains(ids, question.ID) {
			kept = append(kept, question)
		}
	}
	return kept
}

// DocumentQuestions is one design document's presence, questions, ledger IDs, and anchor IDs.
type DocumentQuestions struct {
	Present   bool
	Questions []Question
	LedgerIDs []string
	AnchorIDs []string
}

// Dependency is one entry in a document's `depends-on` frontmatter list.
type Dependency struct {
	Raw      string `json:"raw"`
	Target   string `json:"target"`
	Fragment string `json:"fragment"`
	Line     int    `json:"line"`
}

// DocumentInfo holds all parsed planning metadata for one Markdown document.
type DocumentInfo struct {
	Path            string       `json:"path"`
	Status          string       `json:"status"`
	Stage           string       `json:"stage"`
	StageRole       string       `json:"stageRole,omitempty"`
	PlanningActions string       `json:"planningActions,omitempty"`
	DependsOn       []Dependency `json:"dependsOn"`
	Questions       []Question   `json:"questions"`
	LedgerIDs       []string     `json:"ledgerIds"`
	AnchorIDs       []string     `json:"ids,omitempty"`
}

// QuestionSource answers, for a design document an item names, whether the tree holds it
// and what questions it carries.
type QuestionSource interface {
	Document(path string) (DocumentQuestions, error)
}

var errIndexNotRead = errors.New("the question index was never read")

// Index holds parsed planning metadata for every indexed Markdown document in a tree.
// Its zero value refuses all queries, failing closed.
type Index struct {
	stages          map[string]string
	docs            []DocumentInfo
	documents       map[string][]Question
	ledger          map[string][]string
	anchorIDs       map[string][]string
	stageRoles      map[string]string
	statuses        map[string]string
	planningActions map[string]string
	dependsOn       map[string][]Dependency
	read            bool
	err             error
}

// ErrorIndex returns an Index that fails all queries with err.
func ErrorIndex(err error) Index {
	return Index{err: err}
}

// NewIndex builds an Index from stage-role mappings and parsed documents.
func NewIndex(stages map[string]string, docs []DocumentInfo) Index {
	normStages := normalizeStages(stages)
	documents := make(map[string][]Question, len(docs))
	ledger := make(map[string][]string, len(docs))
	anchorIDs := make(map[string][]string, len(docs))
	stageRoles := make(map[string]string, len(docs))
	statuses := make(map[string]string, len(docs))
	planningActions := make(map[string]string, len(docs))
	dependsOn := make(map[string][]Dependency, len(docs))
	copiedDocs := make([]DocumentInfo, len(docs))
	for i, doc := range docs {
		key := cleanDocumentPath(doc.Path)
		doc.Path = key
		if doc.StageRole == "" {
			if stage := strings.ToUpper(strings.TrimSpace(doc.Stage)); stage != "" {
				doc.StageRole = normStages[stage]
			}
		}
		copiedDocs[i] = doc
		documents[key] = doc.Questions
		ledger[key] = doc.LedgerIDs
		anchorIDs[key] = doc.AnchorIDs
		statuses[key] = doc.Status
		planningActions[key] = doc.PlanningActions
		dependsOn[key] = doc.DependsOn
		if doc.StageRole != "" {
			stageRoles[key] = doc.StageRole
		}
	}
	return Index{
		stages:          normStages,
		docs:            copiedDocs,
		documents:       documents,
		ledger:          ledger,
		anchorIDs:       anchorIDs,
		stageRoles:      stageRoles,
		statuses:        statuses,
		planningActions: planningActions,
		dependsOn:       dependsOn,
		read:            true,
	}
}

func normalizeStages(stages map[string]string) map[string]string {
	if len(stages) == 0 {
		return DefaultStages()
	}
	out := make(map[string]string, len(stages))
	for word, role := range stages {
		w := strings.ToUpper(strings.TrimSpace(word))
		r := strings.ToLower(strings.TrimSpace(role))
		switch r {
		case StageRoleOpen, StageRoleReady, StageRoleBuilt, StageRoleDone:
			out[w] = r
		}
	}
	return out
}

func cleanDocumentPath(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}

// Err returns the index error, if any, or errIndexNotRead for a zero Index.
func (idx Index) Err() error {
	if idx.err != nil {
		return idx.err
	}
	if !idx.read {
		return errIndexNotRead
	}
	return nil
}

// Documents returns a copy of all indexed documents.
func (idx Index) Documents() ([]DocumentInfo, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	out := make([]DocumentInfo, len(idx.docs))
	copy(out, idx.docs)
	return out, nil
}

// Questions answers one document's questions, keyed by repository-relative path.
func (idx Index) Questions(p string) ([]Question, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	return idx.documents[cleanDocumentPath(p)], nil
}

// LedgerIDs returns the Decision Ledger IDs for p.
func (idx Index) LedgerIDs(p string) ([]string, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	return idx.ledger[cleanDocumentPath(p)], nil
}

// AnchorIDs returns the HTML anchor IDs for p.
func (idx Index) AnchorIDs(p string) ([]string, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	return idx.anchorIDs[cleanDocumentPath(p)], nil
}

// StageRole returns the four-valued stage role ("open", "ready", "built", "done", or "") for p.
func (idx Index) StageRole(p string) (string, error) {
	if err := idx.Err(); err != nil {
		return "", err
	}
	return idx.stageRoles[cleanDocumentPath(p)], nil
}

// Done answers whether the document's stage has the done role.
func (idx Index) Done(p string) (bool, error) {
	role, err := idx.StageRole(p)
	if err != nil {
		return false, err
	}
	return role == StageRoleDone, nil
}

// Status returns the document's frontmatter status.
func (idx Index) Status(p string) (string, error) {
	if err := idx.Err(); err != nil {
		return "", err
	}
	return idx.statuses[cleanDocumentPath(p)], nil
}

// PlanningActions returns the document's top-level planning-actions frontmatter value.
func (idx Index) PlanningActions(p string) (string, error) {
	if err := idx.Err(); err != nil {
		return "", err
	}
	return idx.planningActions[cleanDocumentPath(p)], nil
}

// DependsOn returns a copy of the document's depends-on entries.
func (idx Index) DependsOn(p string) ([]Dependency, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	deps := idx.dependsOn[cleanDocumentPath(p)]
	if len(deps) == 0 {
		return nil, nil
	}
	out := make([]Dependency, len(deps))
	copy(out, deps)
	return out, nil
}

// DesignUnansweredQuestions returns every unanswered question on p itself plus any
// unanswered question referenced by a #OQ-* fragment in p's depends-on list.
func (idx Index) DesignUnansweredQuestions(p string) ([]Question, error) {
	own, err := idx.Questions(p)
	if err != nil {
		return nil, err
	}
	key := cleanDocumentPath(p)
	type qKey struct {
		doc string
		id  string
	}
	seen := make(map[qKey]bool)
	var out []Question
	for _, q := range own {
		if q.State == QuestionAnswered {
			continue
		}
		k := qKey{doc: key, id: strings.ToUpper(q.ID)}
		if !seen[k] {
			seen[k] = true
			q.SourceDoc = key
			out = append(out, q)
		}
	}
	for _, dep := range idx.dependsOn[key] {
		frag := strings.TrimSpace(dep.Fragment)
		if frag == "" {
			continue
		}
		targetKey := cleanDocumentPath(dep.Target)
		if targetKey == "" || targetKey == "." {
			targetKey = key
		}
		for _, q := range idx.documents[targetKey] {
			if !strings.EqualFold(q.ID, frag) {
				continue
			}
			if q.State == QuestionAnswered {
				break
			}
			k := qKey{doc: targetKey, id: strings.ToUpper(q.ID)}
			if !seen[k] {
				seen[k] = true
				q.SourceDoc = targetKey
				out = append(out, q)
			}
			break
		}
	}
	return out, nil
}

// FragmentKind classifies the resolution of a dependsOn or blockedOn target reference.
type FragmentKind string

const (
	FragmentWholeDocument   FragmentKind = "whole-document"
	FragmentActiveQuestion  FragmentKind = "active-question"
	FragmentSettled         FragmentKind = "settled"
	FragmentMissingDocument FragmentKind = "missing-document"
	FragmentMissingFragment FragmentKind = "missing-fragment"
)

// FragmentResolution is the outcome of resolving a target document and optional fragment.
type FragmentResolution struct {
	Kind     FragmentKind
	Target   string
	Fragment string
	Question Question
}

// ResolveFragment resolves a target document and optional fragment against the index
// (with Markdown HTML id and ATX heading slug fallback under root when provided).
func (idx Index) ResolveFragment(root, target, fragment string) (FragmentResolution, error) {
	if err := idx.Err(); err != nil {
		return FragmentResolution{}, err
	}
	frag := strings.TrimSpace(fragment)
	if strings.TrimSpace(target) == "" {
		return FragmentResolution{Kind: FragmentMissingDocument, Fragment: frag}, nil
	}
	targetKey := cleanDocumentPath(target)
	if !idx.hasDocument(targetKey) {
		if root == "" {
			return FragmentResolution{Kind: FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
		diskPath := target
		if !filepath.IsAbs(diskPath) {
			diskPath = filepath.Join(root, targetKey)
		}
		if _, err := os.Stat(diskPath); err != nil {
			return FragmentResolution{Kind: FragmentMissingDocument, Target: targetKey, Fragment: frag}, nil
		}
	}
	if frag == "" {
		return FragmentResolution{Kind: FragmentWholeDocument, Target: targetKey}, nil
	}
	for _, q := range idx.documents[targetKey] {
		if strings.EqualFold(q.ID, frag) {
			if q.State == QuestionAnswered {
				return FragmentResolution{
					Kind:     FragmentSettled,
					Target:   targetKey,
					Fragment: frag,
					Question: q,
				}, nil
			}
			return FragmentResolution{
				Kind:     FragmentActiveQuestion,
				Target:   targetKey,
				Fragment: frag,
				Question: q,
			}, nil
		}
	}
	for _, id := range idx.ledger[targetKey] {
		if strings.EqualFold(id, frag) {
			return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	for _, id := range idx.anchorIDs[targetKey] {
		if strings.EqualFold(id, frag) {
			return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
		}
	}
	if root != "" {
		diskPath := target
		if !filepath.IsAbs(diskPath) {
			diskPath = filepath.Join(root, targetKey)
		}
		if raw, err := os.ReadFile(diskPath); err == nil {
			if markdownHasFragment(string(raw), frag) {
				return FragmentResolution{Kind: FragmentSettled, Target: targetKey, Fragment: frag}, nil
			}
		}
	}
	return FragmentResolution{Kind: FragmentMissingFragment, Target: targetKey, Fragment: frag}, nil
}

func (idx Index) hasDocument(key string) bool {
	if _, ok := idx.documents[key]; ok {
		return true
	}
	if _, ok := idx.ledger[key]; ok {
		return true
	}
	if _, ok := idx.anchorIDs[key]; ok {
		return true
	}
	if _, ok := idx.stageRoles[key]; ok {
		return true
	}
	if _, ok := idx.statuses[key]; ok {
		return true
	}
	if _, ok := idx.dependsOn[key]; ok {
		return true
	}
	return false
}

var (
	htmlIDAttrRe   = regexp.MustCompile(`\bid\s*=\s*(?:"([^"]+)"|'([^']+)')`)
	mdInlineLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdHTMLTagRe    = regexp.MustCompile(`<[^>]+>`)
)

func markdownHasFragment(content, fragment string) bool {
	if fragment == "" {
		return false
	}
	seenSlugs := make(map[string]int)
	var fenceChar byte
	fenceLen := 0
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if ch, n, ok := fencePrefix(trimmed); ok {
			if fenceChar == 0 {
				fenceChar = ch
				fenceLen = n
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if fenceChar != 0 {
			continue
		}
		for _, match := range htmlIDAttrRe.FindAllStringSubmatch(line, -1) {
			id := match[1]
			if id == "" {
				id = match[2]
			}
			if strings.EqualFold(strings.TrimSpace(id), fragment) {
				return true
			}
		}
		if heading, ok := parseATXHeadingText(line); ok {
			base := slugifyHeading(heading)
			if base == "" {
				continue
			}
			count := seenSlugs[base]
			seenSlugs[base] = count + 1
			slug := base
			if count > 0 {
				slug = fmt.Sprintf("%s-%d", base, count)
			}
			if strings.EqualFold(slug, fragment) {
				return true
			}
		}
	}
	return false
}

func fencePrefix(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func parseATXHeadingText(line string) (string, bool) {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	if spaces >= 4 || spaces >= len(line) || line[spaces] != '#' {
		return "", false
	}
	rest := line[spaces:]
	hashes := 0
	for hashes < len(rest) && hashes <= 6 && rest[hashes] == '#' {
		hashes++
	}
	if hashes == 0 || hashes > 6 {
		return "", false
	}
	if hashes < len(rest) && rest[hashes] != ' ' && rest[hashes] != '\t' {
		return "", false
	}
	text := strings.TrimSpace(rest[hashes:])
	if trimmed := strings.TrimRight(text, "#"); len(trimmed) < len(text) {
		if trimmed == "" || strings.HasSuffix(trimmed, " ") || strings.HasSuffix(trimmed, "\t") {
			text = strings.TrimSpace(trimmed)
		}
	}
	return text, true
}

func slugifyHeading(heading string) string {
	s := mdInlineLinkRe.ReplaceAllString(heading, "$1")
	s = mdHTMLTagRe.ReplaceAllString(s, "")
	s = strings.NewReplacer("`", "", "*", "", "_", "", "~", "").Replace(s)
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == ' ' || r == '-':
			b.WriteByte('-')
		case r == '_':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// MarshalJSON encodes idx in the same JSON envelope shape as `vantage-check index --format json`.
func (idx Index) MarshalJSON() ([]byte, error) {
	if err := idx.Err(); err != nil {
		return nil, err
	}
	type jsonDoc struct {
		Path            string       `json:"path"`
		Status          string       `json:"status,omitempty"`
		Stage           string       `json:"stage,omitempty"`
		PlanningActions string       `json:"planningActions,omitempty"`
		DependsOn       []Dependency `json:"dependsOn,omitempty"`
		Questions       []Question   `json:"questions"`
		LedgerIDs       []string     `json:"ledgerIds,omitempty"`
	}
	docs := make([]jsonDoc, 0, len(idx.docs))
	for _, d := range idx.docs {
		qs := d.Questions
		if qs == nil {
			qs = []Question{}
		}
		docs = append(docs, jsonDoc{
			Path:            d.Path,
			Status:          d.Status,
			Stage:           d.Stage,
			PlanningActions: d.PlanningActions,
			DependsOn:       d.DependsOn,
			Questions:       qs,
			LedgerIDs:       d.LedgerIDs,
		})
	}
	payload := struct {
		Index struct {
			Config struct {
				Stages map[string]string `json:"stages"`
			} `json:"config"`
			Refused   bool      `json:"refused"`
			Documents []jsonDoc `json:"documents"`
		} `json:"index"`
	}{}
	payload.Index.Config.Stages = idx.stages
	payload.Index.Documents = docs
	return json.Marshal(payload)
}

// ParseIndexJSON decodes a `vantage-check index --format json` envelope into an Index.
func ParseIndexJSON(raw []byte, from string) Index {
	var document struct {
		Index *struct {
			Config struct {
				Stages map[string]string `json:"stages"`
			} `json:"config"`
			Refused   bool            `json:"refused"`
			Documents json.RawMessage `json:"documents"`
		} `json:"index"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return ErrorIndex(fmt.Errorf("reading %s: %w", from, err))
	}
	if document.Index == nil {
		return ErrorIndex(fmt.Errorf("reading %s: it carries no index section", from))
	}
	if document.Index.Refused {
		return ErrorIndex(fmt.Errorf("reading %s: the tool refused the tree", from))
	}
	if len(document.Index.Documents) == 0 || string(document.Index.Documents) == "null" {
		return ErrorIndex(fmt.Errorf("reading %s: it carries no documents", from))
	}
	var entries []DocumentInfo
	if err := json.Unmarshal(document.Index.Documents, &entries); err != nil {
		return ErrorIndex(fmt.Errorf("reading %s: %w", from, err))
	}
	return NewIndex(document.Index.Config.Stages, entries)
}

type vantageConfig struct {
	Planning struct {
		Exclude []string          `toml:"exclude"`
		Stages  map[string]string `toml:"stages"`
	} `toml:"planning"`
}

func readVantageConfig(root string) (stages map[string]string, excludes []string, err error) {
	cfgPath := filepath.Join(root, ".vantage.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DefaultStages(), nil, nil
		}
		return nil, nil, err
	}
	var cfg vantageConfig
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, fmt.Errorf("parsing .vantage.toml: %w", err)
	}
	stages = cfg.Planning.Stages
	if len(stages) == 0 {
		stages = DefaultStages()
	}
	return stages, cfg.Planning.Exclude, nil
}

// ReadTree walks root, reads .vantage.toml if present (falling back to DefaultStages),
// and parses every non-hidden, non-excluded Markdown document.
func ReadTree(root string) Index {
	if root == "" {
		root = "."
	}
	stages, excludes, err := readVantageConfig(root)
	if err != nil {
		return ErrorIndex(err)
	}
	normStages := normalizeStages(stages)
	var docs []DocumentInfo
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isExcluded(rel, d.IsDir(), excludes) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(name), ".md") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		docs = append(docs, ParseDocument(rel, raw, normStages))
		return nil
	})
	if err != nil {
		return ErrorIndex(err)
	}
	return NewIndex(normStages, docs)
}

func isExcluded(rel string, isDir bool, excludes []string) bool {
	for _, pat := range excludes {
		pat = strings.TrimSpace(filepath.ToSlash(pat))
		if pat == "" {
			continue
		}
		if strings.HasSuffix(pat, "/**") {
			prefix := strings.TrimSuffix(pat, "/**")
			if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
				return true
			}
		} else if strings.HasSuffix(pat, "/") {
			prefix := strings.TrimSuffix(pat, "/")
			if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
				return true
			}
		} else if !isDir {
			if matched, _ := path.Match(pat, rel); matched {
				return true
			}
		}
	}
	return false
}

// FileQuestions is a bounded QuestionSource: it reads only the documents requested
// by the planner and their explicitly referenced dependencies. It never walks the tree.
type FileQuestions struct {
	Root string

	mu        sync.Mutex
	config    bool
	stages    map[string]string
	excludes  []string
	configErr error
	docs      map[string]fileQuestionRead
}

type fileQuestionRead struct {
	present bool
	info    DocumentInfo
	err     error
}

// NewFileQuestions returns a question source that parses requested files on demand.
func NewFileQuestions(root string) *FileQuestions {
	return &FileQuestions{Root: root, docs: map[string]fileQuestionRead{}}
}

func (f *FileQuestions) RootDir() string {
	if f == nil {
		return ""
	}
	return f.Root
}

func (f *FileQuestions) read(p string) (DocumentInfo, bool, error) {
	if f == nil || p == "" {
		return DocumentInfo{}, false, nil
	}
	key, err := f.relKey(p)
	if err != nil {
		return DocumentInfo{}, false, err
	}
	key = cleanDocumentPath(key)
	f.mu.Lock()
	defer f.mu.Unlock()
	if cached, ok := f.docs[key]; ok {
		return cached.info, cached.present, cached.err
	}
	if !f.config {
		f.stages, f.excludes, f.configErr = readVantageConfig(f.Root)
		f.stages = normalizeStages(f.stages)
		f.config = true
	}
	if f.configErr != nil {
		f.docs[key] = fileQuestionRead{err: f.configErr}
		return DocumentInfo{}, false, f.configErr
	}
	if isExcluded(key, false, f.excludes) {
		f.docs[key] = fileQuestionRead{}
		return DocumentInfo{}, false, nil
	}
	resolved := p
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(f.Root, filepath.FromSlash(key))
	}
	raw, err := os.ReadFile(resolved)
	if errors.Is(err, fs.ErrNotExist) {
		f.docs[key] = fileQuestionRead{}
		return DocumentInfo{}, false, nil
	}
	if err != nil {
		f.docs[key] = fileQuestionRead{err: err}
		return DocumentInfo{}, false, err
	}
	info := ParseDocument(key, raw, f.stages)
	f.docs[key] = fileQuestionRead{present: true, info: info}
	return info, true, nil
}

func (f *FileQuestions) relKey(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(p), nil
	}
	rootAbs, err := filepath.Abs(f.Root)
	if err != nil {
		return "", fmt.Errorf("resolving question document root: %w", err)
	}
	rel, err := filepath.Rel(rootAbs, p)
	if err != nil {
		return "", fmt.Errorf("resolving question document: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("question document %s is outside root %s", p, f.Root)
	}
	return filepath.ToSlash(rel), nil
}

// Document answers one requested document without indexing unrelated files.
func (f *FileQuestions) Document(p string) (DocumentQuestions, error) {
	info, present, err := f.read(p)
	if err != nil || !present {
		return DocumentQuestions{}, err
	}
	return DocumentQuestions{Present: true, Questions: info.Questions, LedgerIDs: info.LedgerIDs, AnchorIDs: info.AnchorIDs}, nil
}

// DocumentPresence answers presence through the same bounded, cached file read.
func (f *FileQuestions) DocumentPresence(p string) (DocumentQuestions, error) {
	_, present, err := f.read(p)
	return DocumentQuestions{Present: present}, err
}

func (f *FileQuestions) DependsOn(p string) ([]Dependency, error) {
	info, _, err := f.read(p)
	if err != nil {
		return nil, err
	}
	return append([]Dependency(nil), info.DependsOn...), nil
}

func (f *FileQuestions) StageRole(p string) (string, error) {
	info, _, err := f.read(p)
	return info.StageRole, err
}

func (f *FileQuestions) Done(p string) (bool, error) {
	role, err := f.StageRole(p)
	return role == StageRoleDone, err
}

func (f *FileQuestions) Status(p string) (string, error) {
	info, _, err := f.read(p)
	return info.Status, err
}

func (f *FileQuestions) PlanningActions(p string) (string, error) {
	info, _, err := f.read(p)
	return info.PlanningActions, err
}

// DesignUnansweredQuestions reads this design and only the documents named by a
// question-fragment dependency, preserving Index semantics without a tree walk.
func (f *FileQuestions) DesignUnansweredQuestions(p string) ([]Question, error) {
	info, present, err := f.read(p)
	if err != nil || !present {
		return nil, err
	}
	key := cleanDocumentPath(info.Path)
	type questionKey struct{ doc, id string }
	seen := map[questionKey]bool{}
	var out []Question
	for _, q := range info.Questions {
		if q.State == QuestionAnswered {
			continue
		}
		q.SourceDoc = key
		k := questionKey{key, strings.ToUpper(q.ID)}
		if !seen[k] {
			seen[k] = true
			out = append(out, q)
		}
	}
	for _, dep := range info.DependsOn {
		frag := strings.TrimSpace(dep.Fragment)
		if frag == "" {
			continue
		}
		target := cleanDocumentPath(dep.Target)
		if target == "" || target == "." {
			target = key
		}
		dependency, depPresent, depErr := f.read(target)
		if depErr != nil {
			return nil, depErr
		}
		if !depPresent {
			continue
		}
		for _, q := range dependency.Questions {
			if !strings.EqualFold(q.ID, frag) {
				continue
			}
			if q.State != QuestionAnswered {
				q.SourceDoc = target
				k := questionKey{target, strings.ToUpper(q.ID)}
				if !seen[k] {
					seen[k] = true
					out = append(out, q)
				}
			}
			break
		}
	}
	return out, nil
}

// TreeQuestions is a lazy QuestionSource backed by ReadTree (no subprocesses).
type TreeQuestions struct {
	Root  string
	read  bool
	index Index
}

// NewTreeQuestions returns a TreeQuestions for root.
func NewTreeQuestions(root string) *TreeQuestions {
	return &TreeQuestions{Root: root}
}

// RootDir returns the repository root directory.
func (t *TreeQuestions) RootDir() string {
	if t == nil {
		return ""
	}
	return t.Root
}

// DocumentPresence answers only whether the tree holds the document.
func (t *TreeQuestions) DocumentPresence(p string) (DocumentQuestions, error) {
	if p == "" || t == nil {
		return DocumentQuestions{}, nil
	}
	resolved := p
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(t.Root, resolved)
	}
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DocumentQuestions{}, nil
		}
		return DocumentQuestions{}, err
	}
	return DocumentQuestions{Present: true}, nil
}

// Document answers one design document's presence, questions, and ledger IDs.
func (t *TreeQuestions) Document(p string) (DocumentQuestions, error) {
	present, err := t.DocumentPresence(p)
	if err != nil || !present.Present {
		return present, err
	}
	key, err := t.relKey(p)
	if err != nil {
		return DocumentQuestions{}, err
	}
	idx := t.ensure()
	qs, err := idx.Questions(key)
	if err != nil {
		return DocumentQuestions{}, err
	}
	lids, _ := idx.LedgerIDs(key)
	aids, _ := idx.AnchorIDs(key)
	return DocumentQuestions{Present: true, Questions: qs, LedgerIDs: lids, AnchorIDs: aids}, nil
}

func (t *TreeQuestions) relKey(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return p, nil
	}
	rootAbs, err := filepath.Abs(t.Root)
	if err != nil {
		return "", fmt.Errorf("resolving question index root: %w", err)
	}
	rel, err := filepath.Rel(rootAbs, p)
	if err != nil {
		return "", fmt.Errorf("resolving question index document: %w", err)
	}
	return rel, nil
}

func (t *TreeQuestions) ensure() Index {
	if !t.read {
		t.index = ReadTree(t.Root)
		t.read = true
	}
	return t.index
}

// Done answers whether the document's stage has the done role.
func (t *TreeQuestions) Done(p string) (bool, error) {
	return t.ensure().Done(p)
}

// StageRole returns the four-valued stage role for p.
func (t *TreeQuestions) StageRole(p string) (string, error) {
	return t.ensure().StageRole(p)
}

// Status returns the document's frontmatter status.
func (t *TreeQuestions) Status(p string) (string, error) {
	return t.ensure().Status(p)
}

// PlanningActions returns the document's top-level planning-actions frontmatter value.
func (t *TreeQuestions) PlanningActions(p string) (string, error) {
	return t.ensure().PlanningActions(p)
}

// DependsOn returns the document's depends-on entries.
func (t *TreeQuestions) DependsOn(p string) ([]Dependency, error) {
	return t.ensure().DependsOn(p)
}

// DesignUnansweredQuestions returns unanswered questions on p and its #OQ-* dependencies.
func (t *TreeQuestions) DesignUnansweredQuestions(p string) ([]Question, error) {
	return t.ensure().DesignUnansweredQuestions(p)
}

// LoadedIndex returns the index if it has already been read.
func (t *TreeQuestions) LoadedIndex() (Index, bool) {
	if t == nil || !t.read {
		return Index{}, false
	}
	return t.index, true
}

var (
	headingRe         = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	decisionLedgerRe  = regexp.MustCompile(`(?i)^(?:\d+(?:\.\d+)*\.?\s+)?Decision\s+Ledger\b`)
	openQuestionsRe   = regexp.MustCompile(`(?i)^(?:\d+(?:\.\d+)*\.?\s+)?Open\s+Questions\b`)
	oqIDTokenRe       = regexp.MustCompile(`\bOQ-[A-Za-z0-9-]*[0-9][A-Za-z0-9-]*\b`)
	listItemStartRe   = regexp.MustCompile(`^(\s*)(?:(\d+)\.|([-*]))\s+(.*)$`)
	vantageDirective  = regexp.MustCompile(`<!--\s*vantage:\s*question\b(.*?)-->`)
	attrRe            = regexp.MustCompile(`([a-zA-Z0-9_-]+)=("([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	fenceRe           = regexp.MustCompile("^\\s*(```|~~~)")
	answerHeadingRe   = regexp.MustCompile(`^\s*\*\*Answer:?\*\*`)
	leaningLineRe     = regexp.MustCompile(`^\s*(?:_Leaning:_|\*\*Leaning:\*\*|Leaning:)\s*(.*)$`)
	emptyAnswerLineRe = regexp.MustCompile(`(?i)^(?:>\s*)?(?:_\(\s*empty[^)]*\)_|\(\s*empty[^)]*\)|tbd|pending|none|n/a|-)\s*$`)
)

// ParseDocument parses a single Markdown document's frontmatter, Decision Ledger IDs,
// and Open Questions entries.
func ParseDocument(relPath string, raw []byte, stageRoles map[string]string) DocumentInfo {
	relPath = cleanDocumentPath(relPath)
	normStages := normalizeStages(stageRoles)
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	info := DocumentInfo{Path: relPath}
	bodyStart := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		endIdx := -1
		for i := 1; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if t == "---" || t == "..." {
				endIdx = i
				break
			}
		}
		if endIdx > 0 {
			parseFrontmatter(lines[1:endIdx], relPath, &info)
			bodyStart = endIdx + 1
		}
	}
	if stage := strings.ToUpper(strings.TrimSpace(info.Stage)); stage != "" {
		info.StageRole = normStages[stage]
	}

	var (
		inFence         string
		inLedger        bool
		ledgerLevel     int
		inOpenQuestions bool
		oqLevel         int
		ledgerSeen      = make(map[string]bool)
	)

	type rawItem struct {
		startLine int
		indent    int
		firstLine string
		lines     []string
	}
	var currentItem *rawItem
	flushItem := func() {
		if currentItem == nil {
			return
		}
		if q, ok := parseQuestionItem(currentItem.startLine, currentItem.firstLine, currentItem.lines, inOpenQuestions); ok {
			info.Questions = append(info.Questions, q)
		}
		currentItem = nil
	}

	for i := bodyStart; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if m := fenceRe.FindStringSubmatch(line); m != nil {
			marker := m[1]
			if inFence == "" {
				inFence = marker
			} else if strings.HasPrefix(trimmed, inFence) {
				inFence = ""
			}
			if currentItem != nil {
				currentItem.lines = append(currentItem.lines, line)
			}
			continue
		}
		if inFence != "" {
			if currentItem != nil {
				currentItem.lines = append(currentItem.lines, line)
			}
			continue
		}

		if hm := headingRe.FindStringSubmatch(trimmed); hm != nil {
			flushItem()
			level := len(hm[1])
			title := strings.TrimSpace(hm[2])
			if inLedger && level <= ledgerLevel {
				inLedger = false
			}
			if inOpenQuestions && level <= oqLevel {
				inOpenQuestions = false
			}
			if decisionLedgerRe.MatchString(title) {
				inLedger = true
				ledgerLevel = level
			} else if openQuestionsRe.MatchString(title) {
				inOpenQuestions = true
				oqLevel = level
			}
			continue
		}

		if inLedger {
			if strings.HasPrefix(trimmed, "|") {
				cells := strings.Split(trimmed, "|")
				if len(cells) >= 2 {
					firstCell := cells[1]
					for _, id := range oqIDTokenRe.FindAllString(firstCell, -1) {
						if !ledgerSeen[id] {
							ledgerSeen[id] = true
							info.LedgerIDs = append(info.LedgerIDs, id)
						}
					}
				}
			}
			continue
		}

		if lm := listItemStartRe.FindStringSubmatch(line); lm != nil {
			indent := len(lm[1])
			if indent == 0 || (inOpenQuestions && indent <= 2 && (currentItem == nil || indent <= currentItem.indent)) {
				flushItem()
				currentItem = &rawItem{
					startLine: i + 1,
					indent:    indent,
					firstLine: lm[4],
					lines:     []string{line},
				}
				continue
			}
		}

		if !strings.Contains(trimmed, "`<!--") && vantageDirective.MatchString(line) {
			if currentItem != nil && (itemHasDirective(currentItem.lines) || !oqIDTokenRe.MatchString(currentItem.firstLine)) {
				flushItem()
			}
			if currentItem == nil {
				// Bare vantage question directive outside a list item (e.g. paragraph-style question).
				first := line
				if i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
					first = lines[i+1]
				}
				currentItem = &rawItem{
					startLine: i + 1,
					indent:    0,
					firstLine: first,
					lines:     []string{line},
				}
				continue
			}
		}

		if currentItem != nil {
			currentItem.lines = append(currentItem.lines, line)
		}
	}
	flushItem()

	return info
}

func parseFrontmatter(fmLines []string, relPath string, info *DocumentInfo) {
	inDepends := false
	for idx, raw := range fmLines {
		lineNum := idx + 2
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if inDepends {
			if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
				val := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
				val = unquoteYAML(val)
				if val != "" {
					info.DependsOn = append(info.DependsOn, makeDependency(relPath, val, lineNum))
				}
				continue
			}
			if !strings.HasPrefix(raw, " ") && !strings.HasPrefix(raw, "\t") {
				inDepends = false
			}
		}
		if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		switch key {
		case "stage":
			info.Stage = unquoteYAML(val)
		case "status":
			info.Status = unquoteYAML(val)
		case "planning-actions":
			info.PlanningActions = unquoteYAML(val)
		case "depends-on":
			if val == "" {
				inDepends = true
			} else if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
				inner := strings.TrimSpace(val[1 : len(val)-1])
				if inner != "" {
					for _, part := range strings.Split(inner, ",") {
						v := unquoteYAML(strings.TrimSpace(part))
						if v != "" {
							info.DependsOn = append(info.DependsOn, makeDependency(relPath, v, lineNum))
						}
					}
				}
			} else {
				v := unquoteYAML(val)
				if v != "" {
					info.DependsOn = append(info.DependsOn, makeDependency(relPath, v, lineNum))
				}
			}
		}
	}
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func makeDependency(docRelPath, raw string, line int) Dependency {
	rawTarget := raw
	fragment := ""
	if hash := strings.IndexByte(raw, '#'); hash >= 0 {
		rawTarget = raw[:hash]
		fragment = raw[hash+1:]
	}
	var target string
	if rawTarget == "" {
		target = docRelPath
	} else if strings.HasPrefix(rawTarget, "/") {
		target = cleanDocumentPath(strings.TrimPrefix(rawTarget, "/"))
	} else {
		target = cleanDocumentPath(filepath.Join(filepath.Dir(docRelPath), rawTarget))
	}
	return Dependency{
		Raw:      raw,
		Target:   target,
		Fragment: fragment,
		Line:     line,
	}
}

func itemHasDirective(lines []string) bool {
	for _, l := range lines {
		if !strings.Contains(l, "`<!--") && vantageDirective.MatchString(l) {
			return true
		}
	}
	return false
}

func parseQuestionItem(startLine int, firstLine string, lines []string, inOpenQuestions bool) (Question, bool) {
	body := strings.Join(lines, "\n")
	attrs := map[string]string{}
	hasDirective := false
	directiveLine := startLine
	for idx, l := range lines {
		if strings.Contains(l, "`<!--") {
			continue
		}
		if m := vantageDirective.FindStringSubmatch(l); m != nil {
			hasDirective = true
			directiveLine = startLine + idx
			for _, am := range attrRe.FindAllStringSubmatch(m[1], -1) {
				k := strings.ToLower(am[1])
				v := am[3]
				if v == "" {
					v = am[4]
				}
				if v == "" {
					v = am[5]
				}
				attrs[k] = v
			}
			break
		}
	}

	if !inOpenQuestions && !hasDirective {
		return Question{}, false
	}

	id := attrs["id"]
	if id == "" {
		id = oqIDTokenRe.FindString(firstLine)
	}
	if id == "" {
		return Question{}, false
	}

	title := cleanQuestionTitle(firstLine)
	if title == "" {
		title = id
	}

	state := strings.ToLower(strings.TrimSpace(attrs["status"]))
	if strings.Contains(firstLine, "✅") {
		state = QuestionAnswered
	}
	if state == "" {
		if hasFilledAnswerBlock(lines) {
			state = QuestionAnswered
		} else if strings.Contains(firstLine, "🔒") || attrs["blocked-on"] != "" {
			state = "blocked"
		} else {
			state = "open"
		}
	}

	leaning := attrs["leaning"]
	if leaning == "" {
		for _, l := range lines {
			if lm := leaningLineRe.FindStringSubmatch(l); lm != nil {
				leaning = strings.TrimSpace(lm[1])
				break
			}
		}
	}

	var blockedOn Blockers
	if bo := strings.TrimSpace(attrs["blocked-on"]); bo != "" {
		for _, part := range strings.Split(bo, ",") {
			if p := strings.TrimSpace(part); p != "" {
				blockedOn = append(blockedOn, Blocker{Kind: BlockerKindExternal, Name: p})
			}
		}
	}

	pref := strings.EqualFold(attrs["preference"], "true")

	_ = body
	return Question{
		ID:         id,
		State:      state,
		Title:      title,
		Line:       directiveLine,
		Preference: pref,
		Leaning:    leaning,
		BlockedOn:  blockedOn,
	}, true
}

func cleanQuestionTitle(firstLine string) string {
	s := strings.TrimSpace(firstLine)
	for _, prefix := range []string{"💬", "🔒", "✅", "❓", "🚧"} {
		s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
	}
	if strings.HasPrefix(s, "**") {
		if end := strings.Index(s[2:], "**"); end >= 0 {
			inner := strings.TrimSpace(s[2 : 2+end])
			rest := strings.TrimSpace(s[2+end+2:])
			if rest != "" {
				return inner + " " + rest
			}
			return inner
		}
	}
	return s
}

func hasFilledAnswerBlock(lines []string) bool {
	for i, l := range lines {
		if !answerHeadingRe.MatchString(l) {
			continue
		}
		// Check inline text after **Answer:**
		rest := strings.TrimSpace(answerHeadingRe.ReplaceAllString(l, ""))
		if rest != "" && !emptyAnswerLineRe.MatchString(rest) {
			return true
		}
		// Check subsequent lines until blank+non-indented or next heading/question
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "<!--") && strings.HasSuffix(t, "-->") {
				continue
			}
			if answerHeadingRe.MatchString(t) {
				break
			}
			if emptyAnswerLineRe.MatchString(t) {
				return false
			}
			return true
		}
		return false
	}
	return false
}

// Design-audit status values recorded in top-level `design-audit:` YAML frontmatter.
const (
	DesignAuditStatusWaitingOnOwner = "waiting-on-owner"
	DesignAuditStatusPlanReady      = "plan-ready"
)

// AuditEval is the pure evaluation outcome of a document's `design-audit:` frontmatter stamp
// against its canonical content SHA-256 and live unanswered questions.
type AuditEval struct {
	Present  bool
	Fresh    bool
	Status   string
	Reason   string
	OpenKeys []string
}

// CanonicalDesignAuditKeys returns the deduplicated, sorted canonical open-question keys
// for docPath: bare `<OQ-ID>` for own questions and `<repo-relative-target>#<OQ-ID>` for
// inherited `depends-on` questions.
func CanonicalDesignAuditKeys(docPath string, questions []Question) []string {
	if len(questions) == 0 {
		return nil
	}
	docKey := cleanDocumentPath(docPath)
	seen := make(map[string]struct{}, len(questions))
	keys := make([]string, 0, len(questions))
	for _, q := range questions {
		id := strings.TrimSpace(q.ID)
		if id == "" {
			continue
		}
		k := id
		if src := strings.TrimSpace(q.SourceDoc); src != "" {
			srcKey := cleanDocumentPath(src)
			if srcKey != "." && srcKey != docKey {
				k = srcKey + "#" + id
			}
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// CanonicalDesignAuditSHA256 computes the SHA-256 hex digest of content's canonical audit bytes:
// CRLF is normalized to LF and any top-level `design-audit:` mapping (with its indented child
// lines) is stripped from the opening YAML frontmatter block.
func CanonicalDesignAuditSHA256(content []byte) string {
	lines, endIdx, ok := splitFrontmatter(content)
	canonical := strings.Join(lines, "\n")
	if ok {
		fmLines := lines[1:endIdx]
		if start, end, _, found := findTopLevelKeyRange(fmLines, "design-audit"); found {
			kept := make([]string, 0, len(lines)-(end-start))
			kept = append(kept, lines[:1+start]...)
			kept = append(kept, lines[1+end:]...)
			canonical = strings.Join(kept, "\n")
		}
	}
	sum := sha256.Sum256([]byte(canonical))
	return fmt.Sprintf("%x", sum)
}

// EvaluateDesignAudit evaluates a document's `design-audit:` frontmatter stamp against
// CanonicalDesignAuditSHA256(content) and liveUnanswered.
func EvaluateDesignAudit(docPath string, content []byte, liveUnanswered []Question) AuditEval {
	liveKeys := CanonicalDesignAuditKeys(docPath, liveUnanswered)
	lines, endIdx, hasFM := splitFrontmatter(content)
	var (
		start, end int
		inlineVal  string
		hasAudit   bool
	)
	if hasFM {
		start, end, inlineVal, hasAudit = findTopLevelKeyRange(lines[1:endIdx], "design-audit")
	}

	if len(liveKeys) == 0 {
		return AuditEval{
			Present: hasAudit,
			Fresh:   false,
			Reason:  "no-open-oqs",
		}
	}
	if !hasFM || !hasAudit {
		return AuditEval{
			Present:  false,
			Fresh:    false,
			Reason:   "missing-or-invalid",
			OpenKeys: liveKeys,
		}
	}

	contentSHA, openOQs, status, ok := parseDesignAuditBlock(lines[1+start:1+end], inlineVal)
	if !ok {
		return AuditEval{
			Present:  true,
			Fresh:    false,
			Reason:   "missing-or-invalid",
			OpenKeys: liveKeys,
		}
	}

	if CanonicalDesignAuditSHA256(content) != contentSHA {
		return AuditEval{
			Present:  true,
			Fresh:    false,
			Status:   status,
			Reason:   "content-changed",
			OpenKeys: liveKeys,
		}
	}

	stampedKeys := normalizeAuditKeyList(openOQs)
	if !slices.Equal(liveKeys, stampedKeys) {
		return AuditEval{
			Present:  true,
			Fresh:    false,
			Status:   status,
			Reason:   "open-oqs-changed",
			OpenKeys: liveKeys,
		}
	}

	return AuditEval{
		Present:  true,
		Fresh:    true,
		Status:   status,
		OpenKeys: liveKeys,
	}
}

// StampDesignAudit writes or updates the top-level `design-audit:` frontmatter mapping in
// content using CanonicalDesignAuditSHA256(content) and liveUnanswered. It returns an error
// if content has no YAML frontmatter, has zero unanswered questions, or status is invalid.
func StampDesignAudit(docPath string, content []byte, liveUnanswered []Question, status string) ([]byte, error) {
	lines, endIdx, hasFM := splitFrontmatter(content)
	if !hasFM {
		return nil, errors.New("cannot stamp design-audit: document has no YAML frontmatter")
	}
	keys := CanonicalDesignAuditKeys(docPath, liveUnanswered)
	if len(keys) == 0 {
		return nil, errors.New("cannot stamp design-audit: document has no unanswered open questions")
	}
	normStatus := strings.TrimSpace(status)
	switch normStatus {
	case "", DesignAuditStatusWaitingOnOwner:
		normStatus = ""
	case DesignAuditStatusPlanReady:
	default:
		return nil, fmt.Errorf("cannot stamp design-audit: invalid status %q", status)
	}

	sha := CanonicalDesignAuditSHA256(content)
	block := make([]string, 0, 4+len(keys))
	block = append(block,
		"design-audit:",
		fmt.Sprintf("  content-sha256: %q", sha),
		"  open-oqs:",
	)
	for _, k := range keys {
		block = append(block, "    - "+formatYAMLScalar(k))
	}
	if normStatus != "" {
		block = append(block, "  status: "+normStatus)
	}

	fmLines := lines[1:endIdx]
	var outLines []string
	if start, end, _, found := findTopLevelKeyRange(fmLines, "design-audit"); found {
		outLines = make([]string, 0, len(lines)-(end-start)+len(block))
		outLines = append(outLines, lines[:1+start]...)
		outLines = append(outLines, block...)
		outLines = append(outLines, lines[1+end:]...)
	} else {
		outLines = make([]string, 0, len(lines)+len(block))
		outLines = append(outLines, lines[:endIdx]...)
		outLines = append(outLines, block...)
		outLines = append(outLines, lines[endIdx:]...)
	}
	return []byte(strings.Join(outLines, "\n")), nil
}

// ClearDesignAudit removes any top-level `design-audit:` frontmatter mapping from content.
// If content has no YAML frontmatter or no `design-audit:` key, it is returned unchanged.
func ClearDesignAudit(content []byte) ([]byte, error) {
	lines, endIdx, hasFM := splitFrontmatter(content)
	if !hasFM {
		return content, nil
	}
	start, end, _, found := findTopLevelKeyRange(lines[1:endIdx], "design-audit")
	if !found {
		return content, nil
	}
	outLines := make([]string, 0, len(lines)-(end-start))
	outLines = append(outLines, lines[:1+start]...)
	outLines = append(outLines, lines[1+end:]...)
	return []byte(strings.Join(outLines, "\n")), nil
}

func splitFrontmatter(content []byte) (lines []string, endIdx int, ok bool) {
	normalized := strings.ReplaceAll(string(content), "\r\n", "\n")
	lines = strings.Split(normalized, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return lines, -1, false
	}
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" || t == "..." {
			return lines, i, true
		}
	}
	return lines, -1, false
}

func findTopLevelKeyRange(fmLines []string, targetKey string) (start, end int, val string, found bool) {
	for i, raw := range fmLines {
		if strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") {
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		if strings.TrimSpace(trimmed[:colon]) != targetKey {
			continue
		}
		val = strings.TrimSpace(trimmed[colon+1:])
		end = i + 1
		for j := i + 1; j < len(fmLines); j++ {
			line := fmLines[j]
			if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				end = j + 1
				continue
			}
			if strings.TrimSpace(line) == "" {
				hasMoreIndented := false
				for k := j + 1; k < len(fmLines); k++ {
					if strings.TrimSpace(fmLines[k]) == "" {
						continue
					}
					hasMoreIndented = strings.HasPrefix(fmLines[k], " ") || strings.HasPrefix(fmLines[k], "\t")
					break
				}
				if hasMoreIndented {
					end = j + 1
					continue
				}
			}
			break
		}
		return i, end, val, true
	}
	return 0, 0, "", false
}

func parseDesignAuditBlock(blockLines []string, inlineVal string) (contentSHA string, openOQs []string, status string, ok bool) {
	if inlineVal != "" || len(blockLines) <= 1 {
		return "", nil, "", false
	}
	inOpenOQs := false
	openOQsIndent := 0
	for _, raw := range blockLines[1:] {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		if indent == 0 {
			return "", nil, "", false
		}
		if inOpenOQs {
			if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
				item := unquoteYAML(strings.TrimSpace(strings.TrimPrefix(trimmed, "-")))
				if item != "" {
					openOQs = append(openOQs, item)
				}
				continue
			}
			if indent <= openOQsIndent {
				inOpenOQs = false
			} else {
				return "", nil, "", false
			}
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			return "", nil, "", false
		}
		k := strings.TrimSpace(trimmed[:colon])
		v := strings.TrimSpace(trimmed[colon+1:])
		switch k {
		case "content-sha256":
			contentSHA = unquoteYAML(v)
		case "status":
			status = unquoteYAML(v)
		case "open-oqs":
			if v == "" {
				inOpenOQs = true
				openOQsIndent = indent
			} else if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
				inner := strings.TrimSpace(v[1 : len(v)-1])
				if inner != "" {
					for _, part := range strings.Split(inner, ",") {
						item := unquoteYAML(strings.TrimSpace(part))
						if item != "" {
							openOQs = append(openOQs, item)
						}
					}
				}
			} else {
				return "", nil, "", false
			}
		}
	}
	if !isLowerHexSHA256(contentSHA) {
		return "", nil, "", false
	}
	if len(openOQs) == 0 {
		return "", nil, "", false
	}
	switch status {
	case "":
		status = DesignAuditStatusWaitingOnOwner
	case DesignAuditStatusWaitingOnOwner, DesignAuditStatusPlanReady:
	default:
		return "", nil, "", false
	}
	return contentSHA, openOQs, status, true
}

func isLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func normalizeAuditKeyList(keys []string) []string {
	seen := make(map[string]struct{}, len(keys))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func formatYAMLScalar(s string) string {
	if s == "" || strings.ContainsAny(s, ":#[]{}&*!|>'\"%@`") || strings.Contains(s, " ") {
		// Note: `#` without preceding space is valid in plain YAML, but quoting if needed is safe;
		// wait: `<path>#<OQ-ID>` has `#` without space and is cleaner unquoted.
		if !strings.Contains(s, " #") && !strings.HasPrefix(s, "#") && !strings.ContainsAny(s, ":[]{}&*!|>'\"%@` ") {
			return s
		}
		return fmt.Sprintf("%q", s)
	}
	return s
}
