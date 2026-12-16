package settleddecisions

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Authority values of a settled decision.
const (
	AuthorityOwner    = "owner"
	AuthorityDesigner = "designer"
)

// StoreSource is the Source of a decision read from the store's decisions table.
const StoreSource = "store:decisions"

const summaryRunes = 240

// Decision is one settled decision. Its fields mirror item.CitedDecision, minus
// NamedInRequest, which depends on the request and not on the decision.
type Decision struct {
	ID        string
	Authority string
	Source    string
	Summary   string
}

// StoreRow is an active row of the store's decisions table.
type StoreRow struct {
	ID        string
	Text      string
	DecidedBy string
}

// Doc is one tracked Markdown blob under docs/.
type Doc struct {
	Path string
	Body []byte
}

// Index maps a decision ID to its settled decisions, one entry per origin: the store, or
// one tracked document. An ID with more than one entry is declared in several origins, so
// a bare mention of it names no single decision.
type Index map[string][]Decision

// Build merges the active store rows and the docs blobs into one index. Paths under
// yolo-packs/ are delivered snapshots and are skipped. A store row and a document entry
// for the same ID are one decision: owner authority wins if either marks it so and the
// docs source is kept. Entries from different documents stay apart.
func Build(rows []StoreRow, docs []Doc) Index {
	idx := Index{}
	for _, d := range docs {
		if strings.HasPrefix(d.Path, "yolo-packs/") || strings.Contains(d.Path, "/yolo-packs/") {
			continue
		}
		for _, dec := range ledgerRows(d.Path, string(d.Body)) {
			idx.addDoc(dec)
		}
		for _, dec := range answeredQuestions(d.Path, string(d.Body)) {
			idx.addDoc(dec)
		}
	}
	for _, r := range rows {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			continue
		}
		a := AuthorityDesigner
		if r.DecidedBy == AuthorityOwner {
			a = AuthorityOwner
		}
		idx.addStore(Decision{ID: id, Authority: a, Source: StoreSource, Summary: summarize(r.Text)})
	}
	return idx
}

// origin is the store or the document path a decision's Source came from.
func origin(source string) string {
	path, _, _ := strings.Cut(source, "#")
	return path
}

// addDoc merges d into the entry of the same document, if any, and otherwise appends it.
func (idx Index) addDoc(d Decision) {
	entries := idx[d.ID]
	for i := range entries {
		if origin(entries[i].Source) == origin(d.Source) {
			mergeAuthority(&entries[i], d)
			return
		}
	}
	idx[d.ID] = append(entries, d)
}

// addStore merges a store row into the one entry it duplicates. With no entry, or with
// entries in several documents, the row stands on its own.
func (idx Index) addStore(d Decision) {
	entries := idx[d.ID]
	if len(entries) == 1 {
		mergeAuthority(&entries[0], d)
		return
	}
	idx[d.ID] = append(entries, d)
}

// mergeAuthority makes old owner-authored when d is, keeping old's source.
func mergeAuthority(old *Decision, d Decision) {
	if d.Authority == AuthorityOwner {
		old.Authority = AuthorityOwner
	}
}

func summarize(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > summaryRunes {
		s = string(r[:summaryRunes])
	}
	return s
}

var (
	idRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*[0-9A-Za-z]$`)
	tokenRe    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.-]*[0-9A-Za-z]`)
	headingRe  = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	directive  = regexp.MustCompile(`<!--\s*vantage:\s*question\b[^>]*?\bid=([A-Za-z][A-Za-z0-9_.-]*[0-9A-Za-z])`)
	supersedes = regexp.MustCompile(`(?i)^(?:~~.*|\W*(?:superseded|withdrawn|revoked)\b.*)$`)
)

func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "|") {
		return nil
	}
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	var cells []string
	var cur strings.Builder
	esc := false
	for _, r := range line {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\':
			esc = true
			cur.WriteRune(r)
		case r == '|':
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func stripMarkup(s string) string {
	return strings.TrimSpace(strings.NewReplacer("`", "", "*", "", "_", "").Replace(s))
}

func isSeparator(cells []string) bool {
	for _, c := range cells {
		if strings.Trim(c, ": -") != "" {
			return false
		}
	}
	return len(cells) > 0
}

// ledgerRows reads the ID-first tables under every Decision Ledger heading.
func ledgerRows(path, body string) []Decision {
	var out []Decision
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	level := 0 // heading level of the ledger section being read, 0 when outside
	var header []string
	inFence := false
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := headingRe.FindStringSubmatch(line); m != nil {
			n := len(m[1])
			switch {
			case strings.Contains(strings.ToLower(m[2]), "decision ledger"):
				level, header = n, nil
			case level > 0 && n <= level:
				level, header = 0, nil
			}
			continue
		}
		if level == 0 {
			continue
		}
		cells := splitRow(line)
		if cells == nil {
			header = nil
			continue
		}
		if isSeparator(cells) {
			continue
		}
		if header == nil {
			if strings.EqualFold(stripMarkup(cells[0]), "ID") {
				header = cells
			}
			continue
		}
		id := stripMarkup(cells[0])
		if !idRe.MatchString(id) || len(cells) < 2 || strings.Contains(cells[0], "~~") {
			continue
		}
		withdrawn := false
		for _, c := range cells {
			if supersedes.MatchString(stripMarkup(c)) {
				withdrawn = true
			}
		}
		if withdrawn {
			continue
		}
		auth := AuthorityDesigner
		if strings.HasPrefix(id, "R-") || ownerMarked(cells[1]) {
			auth = AuthorityOwner
		}
		for i, h := range header {
			if i < len(cells) && strings.EqualFold(stripMarkup(h), "Date") && ownerMarked(cells[i]) {
				auth = AuthorityOwner
			}
		}
		out = append(out, Decision{ID: id, Authority: auth, Source: path + "#decision-ledger", Summary: summarize(cells[1])})
	}
	return out
}

func ownerMarked(s string) bool {
	return strings.Contains(s, ", owner") || strings.Contains(s, "**Owner ruling.**") || strings.Contains(s, "**Owner direction.**")
}

// answeredQuestions reads each question directive whose owner answer is filled.
func answeredQuestions(path, body string) []Decision {
	var out []Decision
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, line := range lines {
		m := directive.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id := m[1]
		answer := ""
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if headingRe.MatchString(lines[j]) || directive.MatchString(lines[j]) {
				break
			}
			if strings.HasPrefix(t, "**Answer") {
				_, rest, _ := strings.Cut(t, ":")
				rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), "**"))
				var parts []string
				if rest != "" {
					parts = append(parts, rest)
				}
				for k := j + 1; k < len(lines); k++ {
					c := strings.TrimSpace(lines[k])
					if !strings.HasPrefix(c, ">") {
						if c == "" || strings.HasPrefix(c, "<!--") {
							continue
						}
						break
					}
					parts = append(parts, strings.TrimSpace(strings.TrimPrefix(c, ">")))
				}
				answer = strings.Join(parts, " ")
				break
			}
		}
		if answer == "" || strings.Contains(answer, "empty — fill in when decided") || strings.Contains(answer, "empty - fill in when decided") {
			continue
		}
		out = append(out, Decision{ID: id, Authority: AuthorityOwner, Source: path + "#" + id, Summary: summarize(answer)})
	}
	return out
}

// Candidates answers the identifier tokens in text, deduplicated, in first-seen order.
func Candidates(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tokenRe.FindAllString(text, -1) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// declaredRef splits a DECISIONS: entry into its optional `<path>` and its ID.
func declaredRef(entry string) (path, id string) {
	if p, after, ok := strings.Cut(entry, "#"); ok {
		path, entry = strings.Trim(strings.TrimSpace(p), "`"), after
	}
	return path, strings.Trim(strings.TrimSpace(entry), "`.,;()[]")
}

// Match is the result of checking candidate text against the index.
type Match struct {
	Decisions  []Decision // matched, sorted by ID
	Named      map[string]bool
	Unverified []string // declared but absent from the index, sorted
}

// lookup returns the decision a token names. A path-qualified token names the entry from
// that document. A bare token names a decision only when exactly one origin declares it.
func (idx Index) lookup(path, id string) (Decision, bool) {
	entries := idx[id]
	if path != "" {
		for _, d := range entries {
			if origin(d.Source) == path {
				return d, true
			}
		}
		return Decision{}, false
	}
	if len(entries) != 1 {
		return Decision{}, false
	}
	return entries[0], true
}

// Verify keeps the tokens of text and of the declared entries that name a decision in the
// index, and reports declared entries that do not. A declared ID that several documents
// declare is reported as unverified until it is path-qualified. requestWords may be empty,
// which names nothing.
func (idx Index) Verify(declared []string, text, requestWords string) Match {
	m := Match{Named: map[string]bool{}}
	seen := map[string]bool{}
	us := map[string]bool{}
	add := func(id string, d Decision) {
		if seen[id] {
			return
		}
		seen[id] = true
		m.Decisions = append(m.Decisions, d)
		if NamesToken(requestWords, id) {
			m.Named[id] = true
		}
	}
	for _, entry := range declared {
		path, id := declaredRef(entry)
		if id == "" {
			continue
		}
		if d, ok := idx.lookup(path, id); ok {
			add(id, d)
		} else if !us[id] {
			us[id] = true
			m.Unverified = append(m.Unverified, id)
		}
	}
	for _, tok := range Candidates(text) {
		if d, ok := idx.lookup("", tok); ok {
			add(tok, d)
		}
	}
	sort.Slice(m.Decisions, func(i, j int) bool { return m.Decisions[i].ID < m.Decisions[j].ID })
	sort.Strings(m.Unverified)
	return m
}

// Cited is one settled decision matched against a conflict report, with whether
// the request's own words named it.
type Cited struct {
	Authority      string
	NamedInRequest bool
}

// RouteFirstConflict implements the first-conflict routing matrix of D-SDC1 and D-SDC2.
// When bypass is true, the conflict skips design and holds on WaitingOn="owner" with
// the returned mover ("owner" or "operator").
func RouteFirstConflict(cited []Cited, isRequest bool, filedBy string, foregroundAttached bool) (bypass bool, mover string) {
	if len(cited) == 0 {
		return false, ""
	}
	hasOwner := false
	allNamed := true
	for _, c := range cited {
		if c.Authority == AuthorityOwner {
			hasOwner = true
		}
		if !c.NamedInRequest {
			allNamed = false
		}
	}
	if !isRequest {
		if hasOwner {
			return true, AuthorityOwner
		}
		return false, ""
	}
	if allNamed && (!hasOwner || filedBy == AuthorityOwner) {
		return false, ""
	}
	if filedBy == AuthorityOwner {
		return true, AuthorityOwner
	}
	if foregroundAttached {
		return true, "operator"
	}
	return true, AuthorityOwner
}

// NamesToken reports whether words contains id bounded by non-identifier characters.
func NamesToken(words, id string) bool {
	if id == "" {
		return false
	}
	isID := func(r byte) bool {
		return r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
	}
	for from := 0; ; {
		i := strings.Index(words[from:], id)
		if i < 0 {
			return false
		}
		s, e := from+i, from+i+len(id)
		if (s == 0 || !isID(words[s-1])) && (e == len(words) || !isID(words[e])) {
			return true
		}
		from = s + 1
	}
}

// CitedInfo describes one broken settled decision for conflict formatting.
type CitedInfo struct {
	ID             string
	Authority      string
	Source         string
	Summary        string
	NamedInRequest bool
}

// ConflictFormatInput supplies the request, cited decisions, worker evidence, and
// exit commands needed to format a settled-decision conflict hold.
type ConflictFormatInput struct {
	ItemID       string
	FiledBy      string
	RequestWords string
	BodyRef      string
	RunID        string
	Actor        string
	Evidence     string
	RetryCmd     string
	HasLanded    bool
	Decisions    []CitedInfo
}

// FormatConflict renders the four structured blocks (request, settled decisions broken,
// worker evidence, and close/retry/supersede actions) for tillr drain why.
func FormatConflict(in ConflictFormatInput) (why string, mover string) {
	actor := strings.TrimSpace(in.Actor)
	if actor == "" {
		actor = AuthorityOwner
	}
	ids := make([]string, 0, len(in.Decisions))
	ownerIDs := make([]string, 0, len(in.Decisions))
	ownerSources := make([]string, 0, len(in.Decisions))
	seenSource := map[string]bool{}
	for _, d := range in.Decisions {
		ids = append(ids, d.ID)
		if d.Authority == AuthorityOwner {
			ownerIDs = append(ownerIDs, d.ID)
			if d.Source != "" && !seenSource[d.Source] {
				seenSource[d.Source] = true
				ownerSources = append(ownerSources, d.Source)
			}
		}
	}
	idList := strings.Join(ids, ", ")

	var b strings.Builder
	filedBy := strings.TrimSpace(in.FiledBy)
	if filedBy == "" {
		filedBy = "unrecorded"
	}
	if req := strings.TrimSpace(in.RequestWords); req != "" {
		fmt.Fprintf(&b, "Request (%s): %s", filedBy, req)
	} else if ref := strings.TrimSpace(in.BodyRef); ref != "" {
		fmt.Fprintf(&b, "Document (%s): %s", filedBy, ref)
	} else {
		fmt.Fprintf(&b, "Request (%s): (no request_words or body_ref recorded)", filedBy)
	}

	b.WriteString("\nSettled decisions broken:")
	for _, d := range in.Decisions {
		named := ""
		if d.NamedInRequest {
			named = " (named in request)"
		}
		fmt.Fprintf(&b, "\n  - %s [%s, %s]: %s%s", d.ID, d.Authority, d.Source, d.Summary, named)
	}

	ev := strings.TrimSpace(in.Evidence)
	if ev == "" {
		ev = "(no evidence recorded)"
	}
	if in.RunID != "" {
		fmt.Fprintf(&b, "\nWorker conflict (%s): %s", in.RunID, ev)
	} else {
		fmt.Fprintf(&b, "\nWorker conflict: %s", ev)
	}

	closeCmd := fmt.Sprintf("tillr item close --item %s --by %s --reason %q", in.ItemID, actor, "conflicts with "+idList)
	retryCmd := strings.TrimSpace(in.RetryCmd)
	if retryCmd == "" && in.RunID != "" {
		retryCmd = fmt.Sprintf("tillr drain retry --item %s --run %s --by %s --why %q", in.ItemID, in.RunID, actor, "deliver within "+idList)
	}
	var supersede string
	if len(ownerIDs) > 0 {
		src := strings.Join(ownerSources, ", ")
		if src == "" {
			src = "the source document"
		}
		supersede = fmt.Sprintf("only the owner may supersede %s (record dated owner words in %s or tillr item decision supersede)", strings.Join(ownerIDs, ", "), src)
	} else {
		supersede = fmt.Sprintf("revising %s requires refiling or dispatching a design revision that explicitly names %s", idList, idList)
	}

	b.WriteString("\nActions:")
	var actions []string
	if !in.HasLanded {
		fmt.Fprintf(&b, "\n  - Withdraw mistaken filing: %s", closeCmd)
		actions = append(actions, closeCmd)
	}
	if retryCmd != "" {
		fmt.Fprintf(&b, "\n  - Keep %s and clarify: %s", idList, retryCmd)
		actions = append(actions, retryCmd)
	}
	fmt.Fprintf(&b, "\n  - Supersede %s: %s", idList, supersede)
	actions = append(actions, supersede)

	return b.String(), strings.Join(actions, "; ")
}
