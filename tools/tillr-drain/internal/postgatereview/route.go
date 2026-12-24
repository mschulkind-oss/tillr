package postgatereview

import (
	"path"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/reviewcheck"
)

// Routing actions.
const (
	// ActionAdvance: every triggered reader passed; the candidate advances to landing.
	ActionAdvance = "advance"
	// ActionReturn: first or changed objections go back to the writer, one joined turn
	// per repair actor, the designer's first (D-RJ4).
	ActionReturn = "return"
	// ActionOwnerStop: an objection key repeats a prior one; no dismissal runs and the
	// item waits for the owner with the objection and the writer's response (OQ-DR2).
	ActionOwnerStop = "owner-stop"
	// ActionUnreadable: a reader's second attempt was malformed or dirty; the loop holds
	// the item on ReasonJudgeUnreadable.
	ActionUnreadable = "unreadable"
)

// Route is the routing decision for one reader run.
type Route struct {
	Action string
	// Keys are the objection keys of this run, in reader order, for the loop to record.
	Keys []string
	// Repeats are the keys that equal a prior recorded key.
	Repeats []string
	// Batches and Turns are the returned turns, in order; Turns[i] renders Batches[i].
	Batches []reviewcheck.Batch
	Turns   []string
	// DesignerFirst means the first batch is the designer's. When the item's writer is a
	// worker the designer's repair is staged first; DesignerKeys then replaces Keys as
	// the recorded keys, so the worker's still-unrepaired objections are first
	// objections, not repeats, when the next head is read.
	DesignerFirst bool
	DesignerKeys  []string
	// Objection and WriterResponse are preserved together on an owner stop.
	Objection      string
	WriterResponse string
	// Unreadable names the readers behind an unreadable hold.
	Unreadable []string
	// Advisory carries prose/style-only compliance objections downgraded to non-blocking
	// advisory notes because a build/implementation item touched an already-landed
	// design document.
	Advisory []string
}

// DecideOptions supplies candidate-level context to DecideWithOptions so prose-only
// compliance objections on already-landed design documents in build/implementation items
// can be treated as advisory without forcing repeated design re-runs.
type DecideOptions struct {
	// IsBuildPhase is true when the item is in a build/implementation phase rather than
	// authoring a design item (i.e. not a design item and not an early design cut).
	IsBuildPhase bool
	// LandedDocs is the set of changed document paths that already existed on trunk
	// before this candidate.
	LandedDocs map[string]bool
}

// Decide routes a reader run. prior holds the objection keys already recorded for the
// item's chain; writerResponse is the writer's answer to the previous objection.
func Decide(res RunResult, prior []string, writerResponse string) Route {
	return DecideWithOptions(res, prior, writerResponse, DecideOptions{})
}

// DecideWithOptions routes a reader run with candidate-level context. Prose-only
// compliance objections on a design document already landed on trunk degrade to advisory
// in a build/implementation phase. Otherwise a compliance objection repeating the same
<<<<<<< ours
// prior (policy, heading, file, place) is an identical repeat and stops for the owner
// (OQ-DR2). A finding that moved is repaired normally. Nothing counts rounds or attempts
// (OQ-PT6).
=======
// prior (policy, heading, file, finding location) is an identical repeat and stops for the
// owner (OQ-DR2). A different place or offending line is a different finding, even under
// the same rule. Nothing
// counts rounds or attempts (OQ-PT6).
>>>>>>> theirs
func DecideWithOptions(res RunResult, prior []string, writerResponse string, opts DecideOptions) Route {
	if len(res.Unreadable) > 0 {
		return Route{Action: ActionUnreadable, Unreadable: append([]string(nil), res.Unreadable...)}
	}
	var objs []reviewcheck.Objection
	var keys, designerKeys, advisory []string
	for _, v := range res.Verdicts {
		if v.Pass {
			continue
		}
		var kept []reviewcheck.Objection
		for _, o := range v.Objections {
			if isAdvisoryProseObjection(o, opts) {
				advisory = append(advisory, formatAdvisory(o))
				continue
			}
			kept = append(kept, o)
		}
		if len(kept) == 0 {
			continue
		}
		key := v.Key
		if len(kept) < len(v.Objections) && v.Seat == reviewcheck.ReaderCompliance {
			if recomputed := reviewcheck.ComplianceKeyFromObjections(kept); recomputed != "" {
				key = recomputed
			}
		}
		keys = append(keys, key)
		if !sameWriter(kept) {
			designerKeys = append(designerKeys, key)
		}
		objs = append(objs, kept...)
	}
	if len(keys) == 0 {
		return Route{Action: ActionAdvance, Advisory: advisory}
	}
	batches := reviewcheck.CombineReturn(objs, sameWriter(objs))
	designerFirst := actor(batches[0].Actor) != reviewcheck.ActorWorker
	turns := make([]string, len(batches))
	for i, b := range batches {
		turns[i] = reviewcheck.FormatBatch(b)
	}
	r := Route{
		Action:        ActionReturn,
		Keys:          keys,
		Batches:       batches,
		Turns:         turns,
		DesignerFirst: designerFirst,
		DesignerKeys:  designerKeys,
		Advisory:      advisory,
	}
	rep := reviewcheck.IdenticalRepeats(prior, keys)
	coveredCompliance := map[[4]string]bool{}
	for _, key := range rep {
		for _, tuple := range reviewcheck.ComplianceKeyTuples(key) {
			coveredCompliance[tuple] = true
		}
	}
	for _, repeat := range reviewcheck.ComplianceRepeats(prior, objs) {
		body := strings.TrimPrefix(repeat, "compliance-repeat:")
		parts := strings.Split(body, "\x1f")
		if len(parts) == 4 && coveredCompliance[[4]string{parts[0], parts[1], parts[2], parts[3]}] {
			continue
		}
		rep = append(rep, repeat)
	}
	if len(rep) > 0 {
		r.Action = ActionOwnerStop
		r.Repeats = rep
		r.Objection = strings.Join(turns, "\n")
		r.WriterResponse = writerResponse
	}
	return r
}

func isAdvisoryProseObjection(o reviewcheck.Objection, opts DecideOptions) bool {
	isProse := o.ProseOnly || (o.Reader == reviewcheck.ReaderCompliance && reviewcheck.IsProseOnlyCompliance(o.Policy, o.Heading))
	return isProse && opts.IsBuildPhase && o.File != "" && opts.LandedDocs[path.Clean(o.File)]
}

func formatAdvisory(o reviewcheck.Objection) string {
	if o.File != "" {
		return o.File + ": " + strings.TrimSpace(o.Text)
	}
	return strings.TrimSpace(o.Text)
}

// sameWriter reports whether every objection is repaired by the worker, so one warm
// session repairs them all in one joined turn. A designer objection splits the return:
// the designer's repair is staged before the worker's return.
func sameWriter(objs []reviewcheck.Objection) bool {
	for _, o := range objs {
		if actor(o.Actor) != reviewcheck.ActorWorker {
			return false
		}
	}
	return true
}
