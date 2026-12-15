package boundary

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const DeliveryDecisionKind = "drain.delivery-decision"
const DeliveryPartialKind = "drain.delivery-partial"
const DeliveryOutput = "delivery"
const deliverySeat = "classify"

func init() {
	for _, kind := range []string{DeliveryDecisionKind, DeliveryPartialKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// ConflictAnswerWorkflow is the workflow a conflict-design dispatch answers in.
const ConflictAnswerWorkflow = "conflict-answer@v1"

const DeliveryShape = `{"kind": "repo", "write_paths": ["<file>"]}, {"kind": "fork", "fork": "<name>"}, or {"kind": "both", "fork": "<name>", "write_paths": ["<file>"]}`

const DeliveryPrompt = `Classify delivery from the item's words and repository. Decide the delivery target and write_paths only; do not run tests or diagnose, and never grep or search .tillr/. Optionally include a "topics" array of context tags inferred from the request. Write the required delivery JSON output as a JSON object (not a bare string): ` + DeliveryShape + `. For fork or both, name exactly one fork from the valid fork list in the "fork" field (omit "fork" for "repo"). For repo and both, "write_paths" lists every exact repository-relative file the repository work will create or modify: files only, no directories, no globs, no paths outside the repository. A both decision delivers the fork first. Never infer the target from fence entries. For fork or both, do not use do-it-now and do not propose repository pieces before fork delivery.`

// DeliveryPromptFor returns the classify task prompt tailored to the repository's
// declared forks. When known is empty, no forks exist and no fork catalog file is named.
func DeliveryPromptFor(known map[string]bool) string {
	if len(known) == 0 {
		return `Classify delivery from the item's words and repository. Decide the delivery target and write_paths only; do not run tests or diagnose, and never grep or search .tillr/. Optionally include a "topics" array of context tags inferred from the request. Write the required delivery JSON output as a JSON object (not a bare string): {"kind": "repo", "write_paths": ["<file>"]}. This repository declares no forks, so "kind" must be "repo" (omit "fork"). "write_paths" lists every exact repository-relative file the repository work will create or modify: files only, no directories, no globs, no paths outside the repository. Never infer the target from fence entries.`
	}
	return `Classify delivery from the item's words and repository. Decide the delivery target and write_paths only; do not run tests or diagnose, and never grep or search .tillr/. Optionally include a "topics" array of context tags inferred from the request. Write the required delivery JSON output as a JSON object (not a bare string): ` + DeliveryShape + `. Valid forks: ` + strings.Join(ForkNames(known), ", ") + `. For fork or both, name exactly one fork from that list in the "fork" field (omit "fork" for "repo"). For repo and both, "write_paths" lists every exact repository-relative file the repository work will create or modify: files only, no directories, no globs, no paths outside the repository. A both decision delivers the fork first. Never infer the target from fence entries. For fork or both, do not use do-it-now and do not propose repository pieces before fork delivery.`
}

type DeliveryParseError struct{ Err error }

func (e DeliveryParseError) Error() string { return e.Err.Error() }
func (e DeliveryParseError) Unwrap() error { return e.Err }

// NoDecisionError is a classify seat's explicit bail-out: the precomputed context left
// cross-package ambiguity, so the seat declined to guess. The drain refuses the output at the
// plan-output step so the item re-plans with expanded context rather than a guessed delivery.
type NoDecisionError struct{ Reason string }

func (e *NoDecisionError) Error() string {
	msg := "classify returned no-decision: delivery left unsettled by the precomputed context"
	if r := strings.TrimSpace(e.Reason); r != "" {
		msg += " (" + r + ")"
	}
	return msg + "; expand targeted context or fall back to the plan seat"
}

// IsNoDecision reports whether a classify outcome is the explicit "no-decision" bail-out.
func IsNoDecision(outcome string) bool {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case "no-decision", "needs-more-context":
		return true
	}
	return false
}

type DeliveryArtifact struct {
	Name     string
	Type     string
	Location string
}

func ClassificationNode(stage workflow.WorkflowStage) bool {
	// Planned-build planners and previously recorded single-worker graphs
	// can still carry the delivery output on the plan seat.
	return (stage.Seat == deliverySeat || stage.Seat == "plan") && stage.Access == "read_only" && stage.Outputs[DeliveryOutput] == "json"
}

// ClassifyDelivery reads the delivery output and requires write_paths for repo and both.
func ClassifyDelivery(root string, artifacts []DeliveryArtifact, quickWay bool) (*DeliveryDecision, error) {
	return ClassifyDeliveryAnswer(root, artifacts, quickWay, false)
}

// ClassifyDeliveryAnswer is ClassifyDelivery for a classification that may answer
// without editing the repository's docs (a blockless conflict-design answer): with
// noWritesOK an empty write_paths is accepted, and the answer is then fenced off docs/.
func ClassifyDeliveryAnswer(root string, artifacts []DeliveryArtifact, quickWay, noWritesOK bool) (*DeliveryDecision, error) {
	for _, a := range artifacts {
		if a.Name != DeliveryOutput {
			continue
		}
		raw, err := os.ReadFile(a.Location)
		if err != nil {
			return nil, err
		}
		var probe struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(raw, &probe) == nil && IsNoDecision(probe.Outcome) {
			return nil, DeliveryParseError{&NoDecisionError{Reason: probe.Reason}}
		}
		var d DeliveryDecision
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&d); err != nil {
			return nil, DeliveryParseError{err}
		}
		if len(d.Topics) > 0 {
			normalized, err := item.NormalizeTopics(d.Topics)
			if err != nil {
				return nil, DeliveryParseError{err}
			}
			d.Topics = normalized
		}
		if d.ForkLanded != "" || d.ForkRun != "" {
			return nil, fmt.Errorf("classification cannot claim publication")
		}
		known, err := DeliveryCatalog(root)
		if err != nil {
			return nil, err
		}
		if _, err := d.Pieces(known); err != nil {
			return nil, DeliveryParseError{err}
		}
		if d.Kind == "repo" || d.Kind == "both" {
			if len(d.WritePaths) == 0 && !noWritesOK {
				return nil, DeliveryParseError{fmt.Errorf("%s delivery needs write_paths: list the exact repository files to create or modify", d.Kind)}
			}
			normalized, err := NormalizeWritePaths(root, d.WritePaths)
			if err != nil {
				return nil, DeliveryParseError{err}
			}
			d.WritePaths = normalized
		} else {
			d.WritePaths = nil
		}
		if d.ActiveFork() != "" {
			if quickWay {
				return nil, fmt.Errorf("fork delivery must run on its staged checkout")
			}
			for _, artifact := range artifacts {
				if artifact.Type == "graph.proposal" {
					return nil, fmt.Errorf("cannot expand repository work before fork delivery")
				}
			}
		}
		return &d, nil
	}
	return nil, fmt.Errorf("classification has no delivery output")
}

func PlanDelivery(
	w *workflow.Workflow,
	selected, itemID, seat string,
	delivery DeliveryDecision,
	known map[string]bool,
	isGeneratedRepair func(string) bool,
	singleWorkerWorkflow string,
	evaluatorSlot func(*workflow.Workflow) string,
	unanchored, seatExplicit, skipClassify bool,
) *workflow.Workflow {
	// Without a fork catalog only an unanchored request classifies, and only as "repo":
	// the classifier's write_paths are the item's claim, since no static path names one.
	if (known == nil && !unanchored) || (isGeneratedRepair != nil && isGeneratedRepair(itemID)) {
		return w
	}
	if selected == singleWorkerWorkflow && delivery.Kind == "" && (w == nil || (len(w.Stages) > 0 && !ClassificationNode(w.Stages[0]))) {
		if skipClassify {
			return w
		}
		if w == nil {
			return &workflow.Workflow{Name: "single-worker", Version: 1, Stages: []workflow.WorkflowStage{
				{ID: "classify", Kind: "agent", Access: "read_only", Seat: deliverySeat, Prompt: DeliveryPromptFor(known), Outputs: map[string]string{DeliveryOutput: "json"}},
				{ID: "work", Kind: "agent", Access: "write", Seat: seat},
			}, Edges: []workflow.WorkflowEdge{{From: "classify", To: "work"}}}
		}
		copy := *w
		targetID := w.Stages[0].ID
		copy.Stages = append([]workflow.WorkflowStage{{ID: "classify", Kind: "agent", Access: "read_only", Seat: deliverySeat, Prompt: DeliveryPromptFor(known), Outputs: map[string]string{DeliveryOutput: "json"}}}, w.Stages...)
		copy.Edges = append([]workflow.WorkflowEdge{{From: "classify", To: targetID}}, w.Edges...)
		return &copy
	}
	if w != nil && selected == ConflictAnswerWorkflow && delivery.Kind == "" && unanchored &&
		len(w.Stages) > 0 && w.Stages[0].ID == "answer" && !ClassificationNode(w.Stages[0]) {
		// A blockless conflict-design dispatch names no static Markdown file: classify
		// first, so its answer is claimed (or, with no write_paths, fenced off docs/).
		copy := *w
		copy.Stages = append([]workflow.WorkflowStage{{ID: "classify", Kind: "agent", Access: "read_only", Seat: deliverySeat, Prompt: DeliveryPromptFor(known) + ` An answer that edits no repository file lists an empty "write_paths".`, Outputs: map[string]string{DeliveryOutput: "json"}}}, w.Stages...)
		copy.Edges = append([]workflow.WorkflowEdge{{From: "classify", To: "answer"}}, w.Edges...)
		return &copy
	}
	if w != nil && len(w.Stages) > 0 && delivery.Kind != "" && ClassificationNode(w.Stages[0]) {
		if selected == "planned-build@v1" && delivery.Kind == "repo" {
			// A repository retry still has a planner (including plan-wrong
			// returns); it need not classify the already recorded target.
			copy := *w
			copy.Stages = append([]workflow.WorkflowStage(nil), w.Stages...)
			stage := &copy.Stages[0]
			stage.Prompt = strings.TrimPrefix(stage.Prompt, DeliveryPromptFor(known)+"\n\n")
			stage.Prompt = strings.TrimPrefix(stage.Prompt, DeliveryPrompt+"\n\n")
			outputs := map[string]string{}
			for name, typ := range stage.Outputs {
				if name != DeliveryOutput {
					outputs[name] = typ
				}
			}
			stage.Outputs = outputs
			return &copy
		}
		// A new attempt starts in the recorded piece. The classifier is kept
		// in the original graph and accounts for its original attempt only.
		w = withoutDeliveryStage(w, w.Stages[0].ID)
		if unanchored && !seatExplicit && designOnlyDelivery(delivery) {
			w = withWorkSeat(w, "design")
		}
		return WorkflowForDelivery(w, delivery, evaluatorSlot)
	}
	if w != nil && len(w.Stages) > 0 && delivery.Kind == "" && selected == "planned-build@v1" && !ClassificationNode(w.Stages[0]) {
		copy := *w
		copy.Stages = append([]workflow.WorkflowStage(nil), w.Stages...)
		stage := &copy.Stages[0]
		outputs := map[string]string{DeliveryOutput: "json"}
		for k, v := range stage.Outputs {
			outputs[k] = v
		}
		stage.Outputs = outputs
		stage.Prompt = DeliveryPromptFor(known) + "\n\n" + stage.Prompt
		return &copy
	}
	return WorkflowForDelivery(w, delivery, evaluatorSlot)
}

// PrincipleZeroMeta holds the item metadata needed by the classify-time Principle-Zero
// gator to detect misfiled feature or multi-package/new-surface requests.
type PrincipleZeroMeta struct {
	Title            string
	Category         string
	IntakeSource     string
	RoadmapMilestone string
	TrunkRepair      bool
	FiledBy          string
	Roadmaps         []string
}

// ApplyPrincipleZeroClassifyGate promotes the "work" stage of w to seat "design" when
// an unanchored item without an explicit seat classifies as design-only or triggers the
// deterministic Principle-Zero gator (2026-12-06).
func ApplyPrincipleZeroClassifyGate(
	w *workflow.Workflow,
	itemID, seat, selected string,
	delivery DeliveryDecision,
	isGeneratedRepair func(string) bool,
	unanchored, seatExplicit bool,
	pz PrincipleZeroMeta,
) *workflow.Workflow {
	if w == nil || !unanchored || seatExplicit || delivery.Kind == "" {
		return w
	}
	if designOnlyDelivery(delivery) {
		return withWorkSeat(w, "design")
	}
	if delivery.Kind != "repo" && delivery.Kind != "both" {
		return w
	}
	if isGeneratedRepair != nil && isGeneratedRepair(itemID) {
		return w
	}
	promote, _ := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
		ItemID:           itemID,
		Title:            pz.Title,
		Category:         pz.Category,
		Seat:             seat,
		Workflow:         selected,
		IntakeSource:     pz.IntakeSource,
		RoadmapMilestone: pz.RoadmapMilestone,
		TrunkRepair:      pz.TrunkRepair,
		FiledBy:          pz.FiledBy,
		WritePaths:       delivery.WritePaths,
	})
	if !promote {
		return w
	}
	return withPrincipleZeroDesignScope(w, delivery, pz.Roadmaps)
}

// ApplyPrincipleZeroOnClassify reads item metadata from storePath when advancing out of a
// classification node (e.g., attempt 1 classify -> work in Loop.advanceNode) and applies
// ApplyPrincipleZeroClassifyGate to w.
func ApplyPrincipleZeroOnClassify(
	ctx context.Context,
	storePath string,
	root string,
	roadmaps []string,
	w *workflow.Workflow,
	itemID string,
	delivery DeliveryDecision,
	isGeneratedRepair func(string) bool,
) (*workflow.Workflow, error) {
	if w == nil || delivery.Kind == "" || strings.TrimSpace(storePath) == "" {
		return w, nil
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var seat, selected, designDoc string
	var pz PrincipleZeroMeta
	var seatExplicit bool
	if err := r.ReadTx(ctx, func(reader *store.Reader) error {
		cols := map[string]bool{}
		rows, qErr := reader.Query(`SELECT name FROM pragma_table_info('items')`)
		if qErr != nil {
			return qErr
		}
		for rows.Next() {
			var name string
			if sErr := rows.Scan(&name); sErr != nil {
				rows.Close()
				return sErr
			}
			cols[name] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		colOr := func(name, fallback string) string {
			if cols[name] {
				return "COALESCE(" + name + ", " + fallback + ")"
			}
			return fallback
		}
		query := "SELECT " +
			colOr("title", "''") + ", " +
			colOr("category", "''") + ", " +
			colOr("intake_source", "''") + ", " +
			colOr("roadmap_milestone", "''") + ", " +
			colOr("trunk_repair", "0") + ", " +
			colOr("design_doc", "''") + ", " +
			colOr("seat", "''") + ", " +
			colOr("workflow", "''") +
			" FROM items WHERE item_id = ?"
		if scanErr := reader.QueryRow(query, itemID).Scan(
			&pz.Title, &pz.Category, &pz.IntakeSource, &pz.RoadmapMilestone,
			&pz.TrunkRepair, &designDoc, &seat, &selected,
		); scanErr != nil {
			if errors.Is(scanErr, sql.ErrNoRows) {
				return nil
			}
			return scanErr
		}
		seatExplicit, _ = requestmeta.SeatExplicit(reader, itemID)
		pz.FiledBy, _ = requestmeta.Filer(reader, itemID)
		return nil
	}); err != nil {
		return nil, err
	}
	unanchored := strings.TrimSpace(designDoc) == ""
	pz.Roadmaps = append([]string(nil), roadmaps...)
	if len(pz.Roadmaps) == 0 {
		pz.Roadmaps = PrincipleZeroRoadmaps(root)
	}
	return ApplyPrincipleZeroClassifyGate(w, itemID, seat, selected, delivery, isGeneratedRepair, unanchored, seatExplicit, pz), nil
}

// PlanDeliveryWithPrincipleZero wraps PlanDelivery with the classify-time Principle-Zero
// gator (2026-12-06): when an unmilestoned request without an explicit seat completes
// classification and deterministically matches a feature or multi-package/new-surface
// scope, it is promoted onto the roadmap-backed design path (seat = "design").
func PlanDeliveryWithPrincipleZero(
	w *workflow.Workflow,
	selected, itemID, seat string,
	delivery DeliveryDecision,
	known map[string]bool,
	isGeneratedRepair func(string) bool,
	singleWorkerWorkflow string,
	evaluatorSlot func(*workflow.Workflow) string,
	unanchored, seatExplicit, skipClassify bool,
	pz PrincipleZeroMeta,
) *workflow.Workflow {
	out := PlanDelivery(w, selected, itemID, seat, delivery, known, isGeneratedRepair, singleWorkerWorkflow, evaluatorSlot, unanchored, seatExplicit, skipClassify)
	if out == nil && selected == singleWorkerWorkflow && unanchored && !seatExplicit && (delivery.Kind == "repo" || delivery.Kind == "both") && (isGeneratedRepair == nil || !isGeneratedRepair(itemID)) {
		if promote, _ := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
			ItemID:           itemID,
			Title:            pz.Title,
			Category:         pz.Category,
			Seat:             seat,
			Workflow:         selected,
			IntakeSource:     pz.IntakeSource,
			RoadmapMilestone: pz.RoadmapMilestone,
			TrunkRepair:      pz.TrunkRepair,
			FiledBy:          pz.FiledBy,
			WritePaths:       delivery.WritePaths,
		}); promote {
			wf := &workflow.Workflow{
				Name:    "single-worker",
				Version: 1,
				Stages: []workflow.WorkflowStage{
					{ID: "work", Kind: "agent", Access: "write", Seat: "design", WriteScope: workflow.WorkflowScope{Paths: PrincipleZeroWritePaths(delivery.WritePaths, pz.Roadmaps)}},
				},
			}
			return wf
		}
	}
	return ApplyPrincipleZeroClassifyGate(out, itemID, seat, selected, delivery, isGeneratedRepair, unanchored, seatExplicit, pz)
}

// designOnlyDelivery answers whether a classified delivery is a repository delivery
// whose every write path lies inside docs/design/.
func designOnlyDelivery(d DeliveryDecision) bool {
	if d.Kind != "repo" || len(d.WritePaths) == 0 {
		return false
	}
	for _, p := range d.WritePaths {
		if !strings.HasPrefix(p, "docs/design/") {
			return false
		}
	}
	return true
}

// withWorkSeat copies w with the "work" stage's seat set to seat.
func withPrincipleZeroDesignScope(w *workflow.Workflow, delivery DeliveryDecision, roadmaps []string) *workflow.Workflow {
	if w == nil {
		return nil
	}
	copy := withWorkSeat(w, "design")
	if copy == nil {
		return nil
	}
	scope := PrincipleZeroWritePaths(delivery.WritePaths, roadmaps)
	copy.Stages = append([]workflow.WorkflowStage(nil), copy.Stages...)
	for i := range copy.Stages {
		if copy.Stages[i].ID == "work" {
			copy.Stages[i].WriteScope.Paths = scope
		}
	}
	return copy
}

func withWorkSeat(w *workflow.Workflow, seat string) *workflow.Workflow {
	copy := *w
	copy.Stages = append([]workflow.WorkflowStage(nil), w.Stages...)
	for i := range copy.Stages {
		if copy.Stages[i].ID == "work" {
			copy.Stages[i].Seat = seat
		}
	}
	return &copy
}

// The fork gate judges the first piece; the final repository evaluator judges
// completion of the item. Running the latter before the second piece exists
// would ask it to pass criteria whose work has not been dispatched yet.
func WorkflowForDelivery(w *workflow.Workflow, d DeliveryDecision, evaluatorSlot func(*workflow.Workflow) string) *workflow.Workflow {
	if evaluatorSlot == nil {
		return w
	}
	if slot := evaluatorSlot(w); slot != "" && d.Kind == "both" && d.ActiveFork() != "" {
		return withoutDeliveryStage(w, slot)
	}
	return w
}

func withoutDeliveryStage(w *workflow.Workflow, id string) *workflow.Workflow {
	copy := *w
	copy.Stages, copy.Edges = nil, nil
	for _, stage := range w.Stages {
		if stage.ID != id {
			copy.Stages = append(copy.Stages, stage)
		}
	}
	for _, e := range w.Edges {
		if e.From != id && e.To != id {
			copy.Edges = append(copy.Edges, e)
		}
	}
	if w.Exit != nil {
		exit := *w.Exit
		exit.RequiresNodes = nil
		for _, n := range w.Exit.RequiresNodes {
			if n != id {
				exit.RequiresNodes = append(exit.RequiresNodes, n)
			}
		}
		if exit.EvaluatorSlot == id {
			exit.EvaluatorSlot = ""
		}
		copy.Exit = &exit
	}
	return &copy
}

// Forks are available only where the repository declares a fork catalog. The
// catalog determines valid names, never an item's checkout paths.
func DeliveryCatalog(root string) (map[string]bool, error) {
	if root == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(root, "bin", "pi-forks.list"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		name := filepath.Base(fields[0])
		if len(fields) < 2 || name == "." || name == ".." || strings.ContainsAny(name, `\:`) {
			return nil, fmt.Errorf("invalid fork catalog entry: %s", line)
		}
		known[name] = true
	}
	return known, nil
}

func RecordedDelivery(ctx context.Context, storePath, id string) (DeliveryDecision, error) {
	var d DeliveryDecision
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return d, err
	}
	defer db.Close()
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		d, err = ReadDelivery(r, id)
		return err
	})
	return d, err
}

func ReadDelivery(r *store.Reader, id string) (DeliveryDecision, error) {
	var d DeliveryDecision
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE object_type='item' AND object_id=?
		AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, id, DeliveryDecisionKind, DeliveryPartialKind).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	err = json.Unmarshal(raw, &d)
	return d, err
}

func ReadDeliveries(r *store.Reader) (map[string]DeliveryDecision, error) {
	events, err := r.EventsOfKind(0, DeliveryDecisionKind, DeliveryPartialKind)
	if err != nil {
		return nil, err
	}
	out := map[string]DeliveryDecision{}
	for _, e := range events {
		switch e.Kind {
		case DeliveryDecisionKind, DeliveryPartialKind:
			// A partial receipt includes the full decision. Events arrive in
			// sequence order, so the latest record of either kind wins.
			if e.ObjectID == nil {
				return nil, fmt.Errorf("delivery record has no item")
			}
			var d DeliveryDecision
			if err := json.Unmarshal(e.Payload, &d); err != nil {
				return nil, fmt.Errorf("reading delivery for %s: %w", *e.ObjectID, err)
			}
			out[*e.ObjectID] = d
		}
	}
	return out, nil
}

func ReadDeliveriesForItems(r *store.Reader, itemIDs []string) (map[string]DeliveryDecision, error) {
	out := map[string]DeliveryDecision{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	events, err := r.EventsForObjects(0, itemIDs, DeliveryDecisionKind, DeliveryPartialKind)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		switch e.Kind {
		case DeliveryDecisionKind, DeliveryPartialKind:
			if e.ObjectID == nil {
				return nil, fmt.Errorf("delivery record has no item")
			}
			var d DeliveryDecision
			if err := json.Unmarshal(e.Payload, &d); err != nil {
				return nil, fmt.Errorf("reading delivery for %s: %w", *e.ObjectID, err)
			}
			out[*e.ObjectID] = d
		}
	}
	return out, nil
}

// DeliveryDecision describes the planner's delivery target independently of path hints.
type DeliveryDecision struct {
	Kind string `json:"kind"`
	Fork string `json:"fork,omitempty"`
	// ForkLanded is the durable receipt of the first piece, not planner input.
	ForkLanded string `json:"fork_landed,omitempty"`
	ForkRun    string `json:"fork_run,omitempty"`
	// WritePaths are the exact repository files a repo or both delivery creates or
	// modifies, claimed before a lane is allocated until a commit replaces the claim.
	WritePaths []string `json:"write_paths,omitempty"`
	// Topics are optional context tags inferred by the classify seat and recorded on the item.
	Topics []string `json:"topics,omitempty"`
}

type repositoryBeforeFork struct{ fork string }

func (e *repositoryBeforeFork) Error() string {
	return fmt.Sprintf("land fork %s first, then offer the repository candidate", e.fork)
}

// A repository offer before the fork receipt is worker feedback. Any other
// target mismatch is an examination fault, not instructions to change targets.
func RefuseOutOfOrderDelivery(
	ctx context.Context,
	storePath, itemID, runID, baseRef string,
	refuse func(ctx context.Context, detail string) error,
) (bool, error) {
	err := CheckDeliveryOrder(ctx, storePath, itemID, runID, baseRef)
	var early *repositoryBeforeFork
	if !errors.As(err, &early) {
		return false, err
	}
	return true, refuse(ctx, early.Error())
}

func CheckDeliveryOrder(ctx context.Context, storePath, itemID, runID, baseRef string) error {
	d, err := RecordedDelivery(ctx, storePath, itemID)
	if err != nil {
		return err
	}
	if d.Kind != "both" {
		return nil
	}
	patchRef := "refs/heads/patch/" + d.Fork
	if d.ForkLanded == "" && baseRef == "" {
		return &repositoryBeforeFork{fork: d.Fork}
	}
	if d.ForkLanded == "" && baseRef == patchRef ||
		d.ForkLanded != "" && (baseRef == "" || baseRef == patchRef && runID == d.ForkRun) {
		return nil
	}
	return drainmodel.Internalf("mixed delivery candidate %s targets %q out of order", runID, baseRef)
}

func SettlePartialDelivery(
	ctx context.Context,
	env drainmodel.Env,
	itemID, runID, baseRef, sha string,
	appendEffect func(tx *store.Tx, kind, objectType, id string, value any, at time.Time) error,
) (bool, error) {
	if !strings.HasPrefix(baseRef, "refs/heads/patch/") {
		return false, nil
	}
	db, err := store.Open(ctx, env.StorePath, true)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var partial bool
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		d, err := ReadDelivery(tx.Reader(), itemID)
		if err != nil {
			return err
		}
		if d.Kind != "both" || baseRef != "refs/heads/patch/"+d.Fork {
			return nil
		}
		partial = true
		if sha == "" {
			return fmt.Errorf("partial fork delivery has no landing commit")
		}
		if d.ForkLanded != "" {
			if d.ForkLanded == sha && d.ForkRun == runID {
				return nil
			}
			return fmt.Errorf("partial fork delivery receipt changed for %s", itemID)
		}
		d.ForkLanded, d.ForkRun = sha, runID
		if appendEffect != nil {
			return appendEffect(tx, DeliveryPartialKind, "item", itemID, d, now().UTC())
		}
		body, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: DeliveryPartialKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: now().UTC()})
		return err
	})
	return partial, err
}

func (d DeliveryDecision) ActiveFork() string {
	if d.Kind == "fork" || (d.Kind == "both" && d.ForkLanded == "") {
		return d.Fork
	}
	return ""
}

func CheckoutForDelivery(root, lane string, d DeliveryDecision) remotesync.ForkTarget {
	fork := d.ActiveFork()
	if fork == "" {
		return remotesync.ForkTarget{}
	}
	path := ".forks/lanes/" + lane + "/" + fork
	return remotesync.ForkTarget{Checkout: filepath.Join(root, filepath.FromSlash(path)), Ref: "refs/heads/patch/" + fork, Path: path, Fork: fork}
}

// ForkFence applies containment only after the target has been decided. A
// repository fence does not select a fork, nor does it restrict the fork piece.
func ForkFence(fork remotesync.ForkTarget, paths []string) []string {
	var scoped []string
	for _, p := range paths {
		if _, name, suffix, ok := item.ForkCheckoutPath(p); ok && name == fork.Fork {
			scoped = append(scoped, fork.Path+suffix)
		}
	}
	return scoped
}

func ItemDeliveryFence(fork remotesync.ForkTarget, paths []string) []string {
	if narrowed := ForkFence(fork, paths); len(narrowed) > 0 {
		return narrowed
	}
	return []string{fork.Path + "/"}
}

// Pieces returns delivery targets in landing order. An empty target denotes the repository.
func (d DeliveryDecision) Pieces(known map[string]bool) ([]string, error) {
	switch d.Kind {
	case "repo":
		if d.Fork != "" {
			return nil, fmt.Errorf("repository delivery cannot name a fork")
		}
		return []string{""}, nil
	case "fork", "both":
		if d.Fork == "" || !known[d.Fork] {
			return nil, fmt.Errorf("unknown delivery fork %q", d.Fork)
		}
		if d.Kind == "both" {
			return []string{d.Fork, ""}, nil
		}
		return []string{d.Fork}, nil
	default:
		return nil, fmt.Errorf("invalid delivery kind %q", d.Kind)
	}
}
