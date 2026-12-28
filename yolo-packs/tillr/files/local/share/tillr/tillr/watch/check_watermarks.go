package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// checkWatermarksPrefix starts the reads.projections entry that exposes the
// per-check proof ledger at one Git ref: "check_watermarks:<ref>".
const checkWatermarksPrefix = "check_watermarks:"

// checkWatermarksFile is the ledger under <git-common-dir>/tillr-gate/. The
// watch package sits below the drain, so it reads the file itself and never
// imports the module that writes it.
const checkWatermarksFile = "check-watermarks.json"

// checkMark is one check's row of the ledger, with the two derived facts rules read.
type checkMark struct {
	id         string
	status     string
	fixerItem  string
	redSinceAt time.Time
	// matching are the first-parent commits in green..ref (or red-since..ref)
	// whose changed paths overlap the check's effective reads.
	matching []string
}

func (m checkMark) redMinutes(now time.Time) int64 {
	if m.status != "red" || m.redSinceAt.IsZero() {
		return 0
	}
	return int64(max(0, now.Sub(m.redSinceAt)).Minutes())
}

func (m checkMark) overlapping() int64 { return int64(len(m.matching)) }

// checkWatermarksFact is the ledger read at one ref. recorded is false when
// the file does not exist, which is an empty ledger and not a fault.
type checkWatermarksFact struct {
	recorded bool
	checks   []checkMark // sorted by id; includes the canonical trunk verdict as id "trunk"
}

func (f checkWatermarksFact) mark(id string) (checkMark, bool) {
	for _, m := range f.checks {
		if m.id == id {
			return m, true
		}
	}
	return checkMark{}, false
}

type checkWatermarksCacheEntry struct {
	path  string
	oid   string
	stamp fileStamp
	fact  checkWatermarksFact
	err   error
	valid bool
}

func checkWatermarkRequirements(rules []Rule) []string {
	var refs []string
	for _, r := range rules {
		if !r.Enabled || r.evaluatorReason() != "" {
			continue
		}
		for _, ref := range r.checkWatermarkRefs() {
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

func readsCheckWatermarks(projections []string) bool {
	return slices.ContainsFunc(projections, func(p string) bool { return strings.HasPrefix(p, checkWatermarksPrefix) })
}

func (c *gitCache) readCheckWatermarks(ctx context.Context, root, commonDir, refOID string, checkIO func(string) error, onExec func([]string)) (checkWatermarksFact, error) {
	if checkIO != nil {
		if err := checkIO("watch Git projection"); err != nil {
			return checkWatermarksFact{}, err
		}
	}
	path := filepath.Join(commonDir, "tillr-gate", checkWatermarksFile)
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		return checkWatermarksFact{checks: []checkMark{{id: "trunk", status: "unproved"}}}, nil
	}
	if err != nil {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", err}
	}
	stamp := fileStamp{exists: true, modTime: st.ModTime(), size: st.Size()}
	if c != nil {
		if e := c.watermarks; e.valid && e.path == path && e.oid == refOID && e.stamp == stamp {
			return e.fact, e.err
		}
	}
	fact, err := c.parseCheckWatermarks(ctx, root, path, refOID, checkIO, onExec)
	if c != nil && ctx.Err() == nil {
		c.watermarks = checkWatermarksCacheEntry{path: path, oid: refOID, stamp: stamp, fact: fact, err: err, valid: true}
	}
	return fact, err
}

func (c *gitCache) parseCheckWatermarks(ctx context.Context, root, path, refOID string, checkIO func(string) error, onExec func([]string)) (checkWatermarksFact, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", err}
	}
	var payload heavy.CheckWatermarks
	if err := json.Unmarshal(raw, &payload); err != nil {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", err}
	}
	if payload.Version != heavy.CheckWatermarksVersion || payload.Checks == nil {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", fmt.Errorf("invalid version or checks map")}
	}
	fact := checkWatermarksFact{recorded: true}
	t := payload.Trunk
	emptyTrunk := t.TipSHA == "" && t.GreenSHA == "" && !t.Green && t.RedSinceAt.IsZero() && len(t.FailingChecks) == 0
	if !emptyTrunk && (t.TipSHA == "" || t.GreenSHA == "" && t.Green || t.Green && !t.RedSinceAt.IsZero() || t.Green && len(t.FailingChecks) != 0) {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", fmt.Errorf("invalid trunk record")}
	}
	if !t.RedSinceAt.IsZero() && t.RedSinceAt.Location() != time.UTC || !slices.IsSorted(t.FailingChecks) {
		return checkWatermarksFact{}, unreadableProjection{"check_watermarks", fmt.Errorf("invalid trunk record ordering or timestamp")}
	}
	trunkStatus := "unproved"
	redSinceAt := time.Time{}
	if t.TipSHA != "" && t.TipSHA == refOID {
		if t.Green {
			trunkStatus = "green"
		} else {
			trunkStatus = "red"
			redSinceAt = t.RedSinceAt
		}
	}
	fact.checks = append(fact.checks, checkMark{id: "trunk", status: trunkStatus, redSinceAt: redSinceAt})
	ids := make([]string, 0, len(payload.Checks))
	for key := range payload.Checks {
		ids = append(ids, key)
	}
	slices.Sort(ids)
	for _, key := range ids {
		e := payload.Checks[key]
		id := e.CheckID
		if id == "" {
			id = key
		}
		m := checkMark{id: id, status: e.Status, fixerItem: e.FixerItem, redSinceAt: e.RedSinceAt}
		from := e.GreenCommit
		if from == "" {
			from = e.RedSinceCommit
		}
		if from != "" {
			m.matching, err = c.overlappingCommits(ctx, root, from, refOID, e.Status == "red", e.EffectiveReads, checkIO, onExec)
			if err != nil {
				return checkWatermarksFact{}, unreadableProjection{"check_watermarks", err}
			}
		}
		fact.checks = append(fact.checks, m)
	}
	slices.SortFunc(fact.checks, func(a, b checkMark) int { return strings.Compare(a.id, b.id) })
	return fact, nil
}

// overlappingCommits lists the first-parent commits in from..refOID that touch
// the check's reads. A from that is unknown or not an ancestor counts nothing.
func (c *gitCache) overlappingCommits(ctx context.Context, root, from, refOID string, red bool, reads []string, checkIO func(string) error, onExec func([]string)) ([]string, error) {
	fromOID, err := c.resolveCommit(ctx, root, from, checkIO, onExec)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil // not a commit in this repository
	}
	ok, err := c.isAncestor(ctx, root, fromOID, refOID, checkIO, onExec)
	if err != nil || !ok || fromOID == refOID {
		return nil, err
	}
	out, err := gitOutputWith(ctx, root, checkIO, onExec, "log", "--first-parent", "-m", "--name-only", "--format=%x00%H", fromOID+".."+refOID, "--")
	if err != nil {
		return nil, err
	}
	whole := len(reads) == 0 || slices.ContainsFunc(reads, func(r string) bool { return cleanReadPath(r) == "" })
	var matching []string
	for chunk := range bytes.SplitSeq(out, []byte{0}) {
		lines := strings.Split(strings.TrimSpace(string(chunk)), "\n")
		if len(lines) == 0 || lines[0] == "" {
			continue
		}
		oid, paths := lines[0], lines[1:]
		if whole && red || pathsOverlap(paths, reads, whole) {
			matching = append(matching, oid)
		}
	}
	return matching, nil
}

// cleanReadPath returns a read prefix without "./" or slashes; "" means the whole tree.
func cleanReadPath(r string) string {
	r = strings.Trim(strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r)), "./"), "/")
	if r == "." {
		return ""
	}
	return r
}

// pathsOverlap is plain path-prefix matching: no language parsers.
func pathsOverlap(paths, reads []string, whole bool) bool {
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if whole {
			return true
		}
		for _, r := range reads {
			r = cleanReadPath(r)
			if p == r || strings.HasPrefix(p, r+"/") {
				return true
			}
		}
	}
	return false
}

// applyLandedFilter keeps only commits recorded as landed in the store.
func (f checkWatermarksFact) applyLandedFilter(landed map[string]bool) checkWatermarksFact {
	out := checkWatermarksFact{recorded: f.recorded, checks: make([]checkMark, len(f.checks))}
	for i, m := range f.checks {
		var kept []string
		for _, oid := range m.matching {
			if landed[oid] {
				kept = append(kept, oid)
			}
		}
		m.matching = kept
		out.checks[i] = m
	}
	return out
}

func (f checkWatermarksFact) allMatching() []string {
	var oids []string
	for _, m := range f.checks {
		oids = append(oids, m.matching...)
	}
	return oids
}

// formatLaggingChecks renders {{lagging_checks}}: every check that is not
// green, or is green with scope-overlapping landings since its watermark.
func formatLaggingChecks(f checkWatermarksFact, now time.Time) string {
	var parts []string
	for _, m := range f.checks {
		if m.id == "trunk" || m.status == "green" && m.overlapping() == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (status %s, red %sm, %s overlapping landings)", m.id, m.status,
			strconv.FormatInt(m.redMinutes(now), 10), strconv.FormatInt(m.overlapping(), 10)))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// checkValues are the {{check.*}} placeholder values and check.* operands of one check.
func (m checkMark) values(now time.Time) map[string]string {
	fixer := m.fixerItem
	if fixer == "" {
		fixer = "none"
	}
	return map[string]string{
		"check.id":                   m.id,
		"check.status":               m.status,
		"check.red_minutes":          strconv.FormatInt(m.redMinutes(now), 10),
		"check.overlapping_landings": strconv.FormatInt(m.overlapping(), 10),
		"check.fixer_item":           fixer,
	}
}

func (m checkMark) lookup(now time.Time) func(projectionOperand) any {
	return func(op projectionOperand) any {
		switch op.name {
		case "check.id":
			return m.id
		case "check.status":
			return m.status
		case "check.red_minutes":
			return m.redMinutes(now)
		case "check.overlapping_landings":
			return m.overlapping()
		case "check.fixer_item":
			return m.fixerItem
		}
		return nil
	}
}

var validCheckOperands = []string{"check.id", "check.status", "check.red_minutes", "check.overlapping_landings", "check.fixer_item"}
var validTrunkOperands = []string{"trunk.status", "trunk.green", "trunk.red", "trunk.unproved"}

func trunkValues(f checkWatermarksFact) map[string]any {
	m, ok := f.mark("trunk")
	if !ok {
		m.status = "unproved"
	}
	return map[string]any{
		"trunk.status":   m.status,
		"trunk.green":    m.status == "green",
		"trunk.red":      m.status == "red",
		"trunk.unproved": m.status == "unproved",
	}
}

// filterCheckMarksToLandings keeps only commits the store recorded as landed,
// so overlapping_landings counts landings and not direct pushes. A store
// without a landings table leaves the Git-only counts in place.
func filterCheckMarksToLandings(ctx context.Context, s *store.Store, g gitSnapshot) error {
	if s == nil || len(g.checkMarks) == 0 {
		return nil
	}
	return s.ReadTx(ctx, g.filterToLandings)
}

func (g gitSnapshot) filterToLandings(rd *store.Reader) error {
	for ref, fact := range g.checkMarks {
		if fact.err != nil {
			continue
		}
		oids := fact.value.allMatching()
		if len(oids) == 0 {
			continue
		}
		landed := map[string]bool{}
		for chunk := range slices.Chunk(oids, 500) {
			rows, err := rd.Query(`SELECT trunk_after FROM landings WHERE result = 'landed' AND trunk_after IN (?`+strings.Repeat(",?", len(chunk)-1)+`)`, anySlice(chunk)...)
			if err != nil {
				if strings.Contains(err.Error(), "no such table") {
					return nil
				}
				return unreadableProjection{"check_watermarks", err}
			}
			for rows.Next() {
				var oid string
				if err := rows.Scan(&oid); err != nil {
					rows.Close()
					return unreadableProjection{"check_watermarks", err}
				}
				landed[oid] = true
			}
			if err := rows.Close(); err != nil {
				return unreadableProjection{"check_watermarks", err}
			}
		}
		g.checkMarks[ref] = projectionFact[checkWatermarksFact]{value: fact.value.applyLandedFilter(landed)}
	}
	return nil
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
