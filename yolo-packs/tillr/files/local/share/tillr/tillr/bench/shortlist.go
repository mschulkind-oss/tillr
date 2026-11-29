package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// Rule numbers are the six per-run admission rules of the design's Section 4. The
// seventh rule there (the shortlist as a whole varies) is a choice among admitted runs.
const (
	RuleFinishedOnce = 1
	RuleLanded       = 2
	RuleInputs       = 3
	RuleStandalone   = 4
	RuleInTree       = 5
	RuleSpend        = 6
)

// continuationMarkers are the spellings of a brief that carries facts from an earlier
// attempt: the headings the drain's retry and design-answer briefs add, and the
// phrases its restart brief uses.
var continuationMarkers = []string{
	"## Retry reasons", "## Design answers", "## Answered owner questions",
}
var continuationPhrases = []string{"prior attempt", "previous attempt", "earlier attempt", "conflicted twice"}

// Spend is what a run.finish event recorded.
type Spend struct {
	Tokens  *int64   `json:"tokens,omitempty"`
	CostUSD *float64 `json:"cost_usd,omitempty"`
	Status  string   `json:"status,omitempty"`
}

// Run is one admitted run.
type Run struct {
	RunID   string `json:"run_id"`
	ItemID  string `json:"item_id,omitempty"`
	LaneID  string `json:"lane_id"`
	Kind    string `json:"kind"` // "coding" or "design"
	Size    int    `json:"size"` // entries in fence.txt
	Adapter string `json:"adapter"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	Spend   Spend  `json:"spend"`
}

// Rejection is a finished run that failed an admission rule.
type Rejection struct {
	RunID  string `json:"run_id"`
	Rule   int    `json:"rule"`
	Reason string `json:"reason"`
}

// Report is the shortlist.
type Report struct {
	Admitted []Run       `json:"admitted"`
	Rejected []Rejection `json:"rejected"`
}

type landing struct {
	ID, Result, BaseSHA, HeadSHA, TrunkBefore, TrunkAfter, GatedTree string
}

// candidate is a finished run with everything freeze needs, loaded once.
type candidate struct {
	Run      Run
	rejected *Rejection
	finish   finishPayload
	landing  landing
	verdict  verdictPayload
	baseSHA  string
	conflict bool
}

// Shortlist evaluates every finished run in <root>/.tillr/state.db.
func Shortlist(ctx context.Context, root string) (Report, error) {
	cands, err := evaluate(ctx, root)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Admitted: []Run{}, Rejected: []Rejection{}}
	for _, c := range cands {
		if c.rejected != nil {
			rep.Rejected = append(rep.Rejected, *c.rejected)
		} else {
			rep.Admitted = append(rep.Admitted, c.Run)
		}
	}
	return rep, nil
}

func evaluate(ctx context.Context, root string) ([]candidate, error) {
	p := paths{root}
	s, err := store.OpenRead(ctx, p.store())
	if err != nil {
		return nil, err
	}
	defer s.Close()

	finishes := map[string][]finishPayload{}
	landings := map[string][]landing{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, "run.finish")
		if err != nil {
			return err
		}
		for _, e := range evs {
			var f finishPayload
			if err := json.Unmarshal(e.Payload, &f); err != nil {
				return fmt.Errorf("run.finish event %d: %w", e.Seq, err)
			}
			id := f.RunID
			if id == "" && e.ObjectID != nil {
				id = *e.ObjectID
			}
			if id == "" {
				continue
			}
			f.RunID = id
			finishes[id] = append(finishes[id], f)
		}
		rows, err := r.Query(`SELECT landing_id, run_id, result, base_sha, head_sha, trunk_before, trunk_after, gated_tree FROM landings ORDER BY event_seq`)
		if err != nil {
			return fmt.Errorf("reading landings: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var run string
			var l landing
			if err := rows.Scan(&l.ID, &run, &l.Result, &l.BaseSHA, &l.HeadSHA, &l.TrunkBefore, &l.TrunkAfter, &l.GatedTree); err != nil {
				return err
			}
			landings[run] = append(landings[run], l)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(finishes))
	for id := range finishes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []candidate
	for _, id := range ids {
		out = append(out, judge(ctx, p, id, finishes[id], landings[id]))
	}
	return out, nil
}

func judge(ctx context.Context, p paths, id string, fins []finishPayload, lands []landing) candidate {
	c := candidate{finish: fins[0]}
	reject := func(rule int, format string, args ...any) candidate {
		c.rejected = &Rejection{RunID: id, Rule: rule, Reason: fmt.Sprintf(format, args...)}
		return c
	}

	// Rule 1: one run.finish, normal exit.
	if len(fins) != 1 {
		return reject(RuleFinishedOnce, "run id appears in %d run.finish events, want exactly 1", len(fins))
	}
	f := fins[0]
	if f.ExitCode == nil || *f.ExitCode != 0 {
		return reject(RuleFinishedOnce, "run.finish exit code is %s, want 0", exitText(f.ExitCode))
	}

	// Rule 2: passing verdict and a landed row.
	loop := p.loop(id)
	raw, err := os.ReadFile(filepath.Join(loop, "gate.verdict.json"))
	if err != nil {
		return reject(RuleLanded, "gate.verdict.json is missing: %v", err)
	}
	v, err := parseVerdict(raw)
	if err != nil {
		return reject(RuleLanded, "gate.verdict.json is unreadable: %v", err)
	}
	if v.Result != "pass" && v.Result != "pass-inherited" {
		return reject(RuleLanded, "gate.verdict.json result is %q, want pass", v.Result)
	}
	c.verdict = v
	found := false
	for _, l := range lands {
		if l.Result == "landed" {
			c.landing, found = l, true
		}
	}
	if !found {
		return reject(RuleLanded, "no landings row with result = 'landed' (%d row(s) for the run)", len(lands))
	}

	// Rule 3: inputs present and the commit resolves.
	var brief []byte
	for _, name := range []string{"brief.md", "fence.txt", "base_sha"} {
		b, err := os.ReadFile(filepath.Join(loop, name))
		if err != nil {
			return reject(RuleInputs, "%s is missing from .tillr/loop/%s/", name, id)
		}
		if name == "brief.md" {
			brief = b
		}
		if name == "base_sha" {
			c.baseSHA = strings.TrimSpace(string(b))
		}
	}
	if !commitResolves(ctx, p.root, c.baseSHA) {
		return reject(RuleInputs, "base_sha %q does not resolve to a commit in Git", c.baseSHA)
	}

	// Rule 4: brief stands alone.
	text := string(brief)
	for _, m := range continuationMarkers {
		for _, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == m {
				return reject(RuleStandalone, "brief carries a prior-attempt section %q", m)
			}
		}
	}
	lower := strings.ToLower(text)
	for _, ph := range continuationPhrases {
		if strings.Contains(lower, ph) {
			return reject(RuleStandalone, "brief mentions a %s", ph)
		}
	}
	if strings.Contains(text, "conflict.json") {
		c.conflict = true
		if _, err := os.Stat(filepath.Join(loop, "conflict.json")); err != nil {
			return reject(RuleStandalone, "brief names conflict.json but .tillr/loop/%s/conflict.json was not kept", id)
		}
	}

	// Rule 5: fence stays inside the tree.
	fence, _ := os.ReadFile(filepath.Join(loop, "fence.txt"))
	entries := fenceEntries(string(fence))
	for _, e := range entries {
		if outsideTree(e) {
			return reject(RuleInTree, "fence.txt path %q is outside the repository tree", e)
		}
	}

	// Rule 6: spend recorded.
	spend := Spend{Status: f.SpendStatus}
	if f.Usage.recorded() {
		spend.Tokens, spend.CostUSD = f.Usage.Tokens, f.Usage.CostUSD
	} else if u := recordUsage(loop); u.recorded() {
		spend.Tokens, spend.CostUSD = u.Tokens, u.CostUSD
	} else {
		return reject(RuleSpend, "no usage on run.finish or run.record.json")
	}

	var req requestFile
	if b, err := os.ReadFile(p.request(id)); err == nil {
		_ = json.Unmarshal(b, &req)
	}
	seat := f.Seat
	if seat == "" {
		seat = req.Seat
	}
	model := req.flag("--model")
	if model == "" {
		model = f.Route
	}
	adapter := req.adapter()
	if adapter == "" {
		adapter = f.Backend
	}
	c.Run = Run{
		RunID: id, ItemID: f.ItemID, LaneID: f.LaneID, Kind: kind(seat, entries), Size: len(entries),
		Adapter: adapter, Model: model, Effort: req.flag("--effort"), Spend: spend,
	}
	return c
}

func exitText(code *int) string {
	if code == nil {
		return "absent"
	}
	return fmt.Sprint(*code)
}

// recordUsage reads usage from run.record.json, a record envelope or a bare payload.
func recordUsage(loop string) *usage {
	raw, err := os.ReadFile(filepath.Join(loop, "run.record.json"))
	if err != nil {
		return nil
	}
	var probe struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &probe) == nil && len(probe.Payload) > 0 {
		raw = probe.Payload
	}
	var f finishPayload
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return f.Usage
}

func fenceEntries(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

func outsideTree(entry string) bool {
	if filepath.IsAbs(entry) || strings.HasPrefix(entry, "/") || strings.HasPrefix(entry, "~") {
		return true
	}
	clean := path.Clean(entry)
	return clean == ".." || strings.HasPrefix(clean, "../") || clean == ".git" || strings.HasPrefix(clean, ".git/")
}

// kind codes a run as design when its seat is design, or, with no seat recorded, when
// every allowed path is documentation; every other run is coding.
func kind(seat string, fence []string) string {
	switch seat {
	case "design":
		return "design"
	case "":
		if len(fence) > 0 {
			docs := true
			for _, e := range fence {
				if !strings.HasPrefix(e, "docs/") {
					docs = false
				}
			}
			if docs {
				return "design"
			}
		}
	}
	return "coding"
}
