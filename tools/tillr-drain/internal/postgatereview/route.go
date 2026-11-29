package postgatereview

import (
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
}

// Decide routes a reader run. prior holds the objection keys already recorded for the
// item's chain; writerResponse is the writer's answer to the previous objection.
func Decide(res RunResult, prior []string, writerResponse string) Route {
	if len(res.Unreadable) > 0 {
		return Route{Action: ActionUnreadable, Unreadable: append([]string(nil), res.Unreadable...)}
	}
	var objs []reviewcheck.Objection
	var keys, designerKeys []string
	for _, v := range res.Verdicts {
		if v.Pass {
			continue
		}
		keys = append(keys, v.Key)
		if !sameWriter(v.Objections) {
			designerKeys = append(designerKeys, v.Key)
		}
		objs = append(objs, v.Objections...)
	}
	if len(keys) == 0 {
		return Route{Action: ActionAdvance}
	}
	batches := reviewcheck.CombineReturn(objs, sameWriter(objs))
	designerFirst := actor(batches[0].Actor) != reviewcheck.ActorWorker
	turns := make([]string, len(batches))
	for i, b := range batches {
		turns[i] = reviewcheck.FormatBatch(b)
	}
	r := Route{Action: ActionReturn, Keys: keys, Batches: batches, Turns: turns, DesignerFirst: designerFirst, DesignerKeys: designerKeys}
	if rep := reviewcheck.IdenticalRepeats(prior, keys); len(rep) > 0 {
		r.Action = ActionOwnerStop
		r.Repeats = rep
		r.Objection = strings.Join(turns, "\n")
		r.WriterResponse = writerResponse
	}
	return r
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
