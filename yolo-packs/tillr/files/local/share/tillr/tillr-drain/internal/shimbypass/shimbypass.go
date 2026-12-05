package shimbypass

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// LogName is the file the lane shims append to in each run's directory.
const LogName = "shim-refusals.jsonl"

// FiledBy is the filer of a bypass review item.
const FiledBy = "tillr-drain"

// Bypass is one `shim.bypass` line of a run's shim log.
type Bypass struct {
	RunID  string   `json:"run_id"`
	ItemID string   `json:"item_id,omitempty"`
	Tool   string   `json:"tool"`
	Rule   string   `json:"rule"`
	Argv   []string `json:"argv,omitempty"`
	Target string   `json:"target,omitempty"`
	Reason string   `json:"reason,omitempty"`
	TS     float64  `json:"ts,omitempty"`
	Kind   string   `json:"kind"`
}

// Read returns every shim.bypass entry in the shim log of each run, in run order.
// A missing file or an unreadable line yields nothing; plain refusals are ignored.
func Read(runDir func(runID string) string, runIDs []string) []Bypass {
	var out []Bypass
	seen := map[string]bool{}
	for _, id := range runIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		f, err := os.Open(filepath.Join(runDir(id), LogName))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var b Bypass
			if json.Unmarshal([]byte(strings.TrimSpace(sc.Text())), &b) != nil || b.Kind != "shim.bypass" {
				continue
			}
			if b.RunID == "" {
				b.RunID = id
			}
			out = append(out, b)
		}
		f.Close()
	}
	return out
}

// Distinct returns the distinct (tool, rule) pairs, sorted.
func Distinct(bs []Bypass) []item.RecordedShimBypass {
	seen := map[item.RecordedShimBypass]bool{}
	var out []item.RecordedShimBypass
	for _, b := range bs {
		k := item.RecordedShimBypass{Tool: b.Tool, Rule: b.Rule}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

// Section renders the `## Recorded shim bypasses` brief section: the list, or (none).
// With bypasses it also tells the judge how to acknowledge each one.
func Section(bs []Bypass) string {
	var b strings.Builder
	b.WriteString("\n## Recorded shim bypasses\n\n")
	if len(bs) == 0 {
		b.WriteString("(none)\n")
		return b.String()
	}
	for _, x := range bs {
		fmt.Fprintf(&b, "- run_id=%s tool=%s rule=%s argv=%q target=%q reason=%q\n", x.RunID, x.Tool, x.Rule, strings.Join(x.Argv, " "), x.Target, x.Reason)
	}
	b.WriteString("\nA bypass is an exception that should be rare. Weigh each one case by case against its\n" +
		"written reason: reject an unnecessary or unsafe override, or one that hides a bug.\n" +
		"Before outcome \"pass\", add a top-level `shim_bypass_review` array with one entry per distinct\n" +
		"(tool, rule) above: {\"tool\": \"<tool>\", \"rule\": \"<rule>\", \"disposition\": \"justified\" or\n" +
		"\"unjustified\", \"note\": \"<why>\"}. A pass is refused unless every bypass is `justified` with a\n" +
		"non-empty note; an `unjustified` bypass needs outcome \"fail\".\n")
	return b.String()
}

// DedupKey is the filing key of the review item for one (tool, rule).
func DedupKey(tool, rule string) string { return "shim-bypass:" + tool + "/" + rule }

// Review is what FileReviews did for one (tool, rule).
type Review struct {
	Tool, Rule   string
	ItemID       string
	Deduplicated bool
}

// FileReviews files one deduplicated review item per distinct justified (tool, rule). When
// an open review item already answers the key, it records the occurrences on it instead.
// Unjustified bypasses file nothing. Errors do not stop later pairs; the first is returned.
func FileReviews(ctx context.Context, s *store.Store, sourceItemID string, bs []Bypass, reviews []item.ShimBypassReview, now time.Time) ([]Review, error) {
	justified := map[item.RecordedShimBypass]bool{}
	for _, rv := range reviews {
		if rv.Disposition == item.ShimBypassJustified {
			justified[item.RecordedShimBypass{Tool: rv.Tool, Rule: rv.Rule}] = true
		}
	}
	var out []Review
	var firstErr error
	for _, k := range Distinct(bs) {
		if !justified[k] {
			continue
		}
		var mine []Bypass
		for _, b := range bs {
			if b.Tool == k.Tool && b.Rule == k.Rule {
				mine = append(mine, b)
			}
		}
		rev := Review{Tool: k.Tool, Rule: k.Rule}
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := item.FileRequest(ctx, tx, item.RequestFiling{
				Words:       []byte(words(k, sourceItemID, mine)),
				Title:       fmt.Sprintf("Review recurring shim bypass %s/%s", k.Tool, k.Rule),
				Seat:        item.SeatBuild,
				Workflow:    item.SingleWorkerWorkflow,
				FiledBy:     FiledBy,
				DedupKey:    DedupKey(k.Tool, k.Rule),
				Ordinary:    true,
				Destination: item.Destination{To: "last"},
				At:          now,
				By:          FiledBy,
				Via:         "tillr-drain",
			})
			if err != nil {
				return err
			}
			var p struct {
				ItemID       string `json:"item_id"`
				Deduplicated bool   `json:"deduplicated"`
			}
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				return err
			}
			rev.ItemID, rev.Deduplicated = p.ItemID, p.Deduplicated
			if p.Deduplicated {
				for _, b := range mine {
					if err := item.CorroborateShimBypass(tx, p.ItemID, sourceItemID, b.RunID, b.Reason, now); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("filing review for shim bypass %s/%s: %w", k.Tool, k.Rule, err)
			}
			continue
		}
		out = append(out, rev)
	}
	return out, firstErr
}

func words(k item.RecordedShimBypass, sourceItemID string, bs []Bypass) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Workers bypassed the `%s` shim rule `%s`, and the landing judge accepted it as justified. A bypass is an exception that should be rare.\n\n", k.Tool, k.Rule)
	b.WriteString("Investigate why the bypass was needed, then remove the need: fix the shim rule, grant the legitimate case, or fix the root cause the bypass worked around. Do not just record the exception.\n\nEvidence (item, run, reason):\n")
	for _, x := range bs {
		fmt.Fprintf(&b, "- %s, %s: %s\n", sourceItemID, x.RunID, x.Reason)
	}
	return b.String()
}
