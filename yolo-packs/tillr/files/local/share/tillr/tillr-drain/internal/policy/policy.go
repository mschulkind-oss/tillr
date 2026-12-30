// Reference: docs/reference/tillr-muse-backend.md
package policy

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/setupcheck"
)

// Backend is one named backend in the policy: the adapter program staging puts in the
// request's argv, the model data it hands that adapter, and the bound its runs are held to.
//
// The type is run's, because what it holds is the request-shaped half of a backend and run
// derives the request from it: drain's policy names the values, and run spells them into the
// record both this loop and the standalone `run request` face emit. A second struct here
// would be a second spelling of the values a request is built from.
type Backend = run.Backend

// Policy is the document `policy_ref` names: the backends a tick may dispatch to, the one
// it dispatches to by default, the seat assignments, and the per-item overrides
// that choose a backend for individual items (docs/reference/tillr-muse-backend.md, D-MM8).
//
// Per-item selection lives here and never on the item: a backend is an execution choice
// made at dispatch time, so it belongs where changing it is one policy edit rather than a
// mutation of the item's description of the work. The item record gains no backend field.
//
// A-POLICY: design §5.5 requires a dispatch decision to carry a *complete* run.request,
// and run exec refuses a request with no command, no backend or no positive timeout. None
// of those is derivable from the store — no item column and no lane column names one — and
// design §13.1 settles whose it is: drain emits the request, and what drain decides is
// "whatever policy_ref names". So the policy's shape is drain's own, and Check is the
// refusal that keeps a dispatch from carrying a request no runner would accept.
type Policy struct {
	// About is free prose describing the file; Summary is the one-line description a
	// profile listing shows (EffectiveSummary falls back to About when it is empty).
	About   string `json:"about,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Hold marks the profile defined and held: every check still validates it, but a
	// dispatching face refuses to select it until its owner removes the block.
	Hold *ProfileHold `json:"hold,omitempty"`
	// Example marks a specimen file (config/tillr/backend-policy.json): read-only faces
	// may load it, and a dispatching face refuses it.
	Example           bool               `json:"example,omitempty"`
	OwnerConsultation *OwnerConsultation `json:"owner_consultation,omitempty"`

	ReadOnlySeats []string                `json:"read_only_seats,omitempty"`
	SeatPurposes  map[string]string       `json:"seat_purposes,omitempty"`
	SeatContracts map[string]SeatContract `json:"-"`
	Ref           string                  `json:"-"` // Source path, when loaded from a file.
	Root          string                  `json:"-"` // Root repository for relative adapter paths.
	// Profile is the seat-profile name this policy was loaded as, or "" for a policy
	// named by path. The loop sets it; it is never read from the document.
	Profile string `json:"-"`
	// catalogBacked is set when read_only_seats and seat_purposes came from the
	// repository's seat catalog rather than the document (seat_catalog.go).
	catalogBacked bool
	// sourceContent preserves the exact bytes used to decode a policy snapshot.
	sourceContent string

	DefaultBackend string `json:"default_backend"`
	// Seats maps each seat the item model defines (seat.go) to the backend that fills it. It is where a role reaches a model: an item names the seat and never a model
	// id, so swapping which model designs, or moving the design seat to another backend, is
	// an edit here and touches no item.
	//
	// Seats holds the single backend or the head of a shared seat for previews.
	// Claims use the shares and pick to choose a shared seat's backend.
	Seats map[string]string `json:"seats,omitempty"`
	// SeatLists retains array entries from the document, including singleton arrays.
	// It is not a top-level policy key.
	SeatLists map[string][]string `json:"-"`
	// SeatShares and SeatPicks are decoded from seat entries, not top-level keys.
	SeatShares map[string][]float64 `json:"-"`
	SeatPicks  map[string]string    `json:"-"`
	SeatDraw   func() float64       `json:"-"`
	// Overrides routes one named item to another backend for its first dispatch. It is the
	// specific statement next to Seats' general one, so it outranks the seat: an item that
	// needs one particular harness for one dispatch says so by id without moving the role.
	Overrides map[string]string `json:"overrides,omitempty"`
	// Escalate is deprecated: automatic seat escalation is removed, and Check refuses any
	// non-empty escalate entry. Tested seat obstacles route directly to the design seat.
	Escalate map[string][]string `json:"escalate,omitempty"`
	Backends map[string]Backend  `json:"backends"`
	// BackendCaps, SeatCaps and WorkCaps are the baseline concurrency caps (design §4.2). A
	// key set here caps new claims on it; zero pauses them; an absent key is uncapped.
	// Checkout-local overrides in the store win over these for their key (runtimeconfig).
	BackendCaps map[string]int `json:"backend_caps,omitempty"`
	SeatCaps    map[string]int `json:"seat_caps,omitempty"`
	WorkCaps    map[string]int `json:"work_caps,omitempty"`
}

type OwnerConsultation struct {
	Version  int    `json:"version"`
	Appetite string `json:"appetite"`
}

type ConsultationDecision struct {
	Effective  OwnerConsultation `json:"effective"`
	PolicyRef  string            `json:"policy_ref"`
	PolicyHash string            `json:"policy_hash,omitempty"`
	Mandatory  bool              `json:"mandatory"`
	AskOwner   bool              `json:"ask_owner"`
}

// DecideConsultation takes authority from the calling contract, not from appetite.
func (p Policy) DecideConsultation(boundedDefaultAuthorized bool) ConsultationDecision {
	effective := OwnerConsultation{Version: 1, Appetite: "consult"}
	if p.OwnerConsultation != nil {
		effective = *p.OwnerConsultation
	}
	hash := ""
	if p.sourceContent != "" {
		hash = ContentHash([]byte(p.sourceContent))
	}
	return ConsultationDecision{Effective: effective, PolicyRef: p.Ref, PolicyHash: hash, Mandatory: !boundedDefaultAuthorized,
		AskOwner: !boundedDefaultAuthorized || effective.Appetite != "bounded-default"}
}

// ProfileHold is the `hold` block of a profile: why the profile is held and what it
// waits on.
type ProfileHold struct {
	Reason    string   `json:"reason"`
	DependsOn []string `json:"depends_on,omitempty"`
}

// EffectiveSummary is Summary, or About when the profile has no summary.
func (p Policy) EffectiveSummary() string {
	if p.Summary != "" {
		return p.Summary
	}
	return p.About
}

// RefuseDispatch answers the exit-2 refusal a dispatching face gives a held or example
// policy, or nil when the policy may dispatch. name is how the caller refers to it.
func (p Policy) RefuseDispatch(name string) error {
	if p.Hold != nil {
		msg := fmt.Sprintf("%s is held: %s", name, p.Hold.Reason)
		if len(p.Hold.DependsOn) > 0 {
			msg += " (depends_on: " + strings.Join(p.Hold.DependsOn, ", ") + ")"
		}
		return drainmodel.Usagef("%s", msg+"; remove \"hold\" from the file to select it")
	}
	if p.Example {
		return drainmodel.Usagef("%s is an example policy (\"example\": true): copy it, put in models your credentials reach, remove \"example\", and name your copy with --policy or --profile", name)
	}
	return nil
}

const InvalidPolicySeatName = workflow.InvalidPolicySeatName
const DefaultSeatDeclaration = workflow.DefaultSeatDeclaration

func (p Policy) SeatDeclaration() string {
	if p.Ref != "" {
		return "seats are declared in " + p.Ref
	}
	return DefaultSeatDeclaration
}

// UnmarshalJSON reads a policy document whose `seats` values may each be a backend name or
// an ordered list of backend names. Every other field decodes exactly as the struct tags
// say; only the seat map needs two shapes, and it is split into Seats (each seat's first
// backend) and SeatLists (the whole list, for an array).
func (p *Policy) UnmarshalJSON(raw []byte) error {
	// plain has Policy's fields and none of its methods, so decoding into it does not call
	// this function again. The outer Seats shadows the embedded one, so the `seats` key
	// lands in the two-shape decoder below.
	type plain Policy
	var doc struct {
		plain
		Seats map[string]json.RawMessage `json:"seats,omitempty"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	*p = Policy(doc.plain)
	p.Seats, p.SeatLists = nil, nil
	p.SeatShares, p.SeatPicks = map[string][]float64{}, map[string]string{}
	for seat, rawValue := range doc.Seats {
		var value seatValue
		if err := json.Unmarshal(rawValue, &value); err != nil {
			return fmt.Errorf("seat %q: %w", seat, err)
		}
		if value.shares != nil {
			p.SeatShares[seat] = value.shares
		}
		if value.pick != "" {
			p.SeatPicks[seat] = value.pick
		}
		if p.Seats == nil {
			p.Seats = map[string]string{}
		}
		if value.list {
			if p.SeatLists == nil {
				p.SeatLists = map[string][]string{}
			}
			p.SeatLists[seat] = value.names
		}
		// An empty list has no first backend. The seat is still recorded in SeatLists so
		// Check refuses it by name, instead of the seat vanishing and every item that asks
		// for it being refused later as "not mapped".
		if len(value.names) > 0 {
			p.Seats[seat] = value.names[0]
		}
	}
	return nil
}

// seatValue is one `seats` value as written: a JSON string (one backend, today's form) or
// a list (optionally wrapped in an object specifying the pick). Check requires shares
// when the list names more than one backend.
type seatValue struct {
	names  []string
	list   bool
	shares []float64
	pick   string
}

func (v *seatValue) UnmarshalJSON(raw []byte) error {
	var name string
	if err := json.Unmarshal(raw, &name); err == nil {
		v.names, v.list = []string{name}, false
		return nil
	}
	var config struct {
		Backends json.RawMessage `json:"backends"`
		Pick     string          `json:"pick"`
	}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &config); err != nil {
			return err
		}
		if config.Backends == nil {
			return fmt.Errorf("a seat object needs backends")
		}
		if err := v.UnmarshalJSON(config.Backends); err != nil {
			return err
		}
		v.pick = config.Pick
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("a seat names a backend, a list, or an object with backends and pick, got %s", raw)
	}
	v.list = true
	shared, unshared := false, false
	for _, entry := range entries {
		var name string
		var share float64
		if err := json.Unmarshal(entry, &name); err == nil {
			unshared = true
		} else {
			var object struct {
				Backend string          `json:"backend"`
				Share   json.RawMessage `json:"share"`
			}
			if err := json.Unmarshal(entry, &object); err != nil {
				return err
			}
			name = object.Backend
			if object.Share == nil {
				unshared = true
			} else {
				shared = true
				if string(object.Share) == "null" || json.Unmarshal(object.Share, &share) != nil || share <= 0 {
					return fmt.Errorf("backend %q share must be a positive number", name)
				}
			}
		}
		v.names = append(v.names, name)
		v.shares = append(v.shares, share)
	}
	if shared && unshared {
		return fmt.Errorf("a seat list must give every backend a share or none")
	}
	if !shared {
		v.shares = nil
	}
	return nil
}

// SeatList answers the ordered backends a seat names: the document's list when the seat
// was written as one, else the single backend Seats maps it to, else nil for a seat the
// policy does not map.
func (p Policy) SeatList(seat string) []string {
	if list, ok := p.SeatLists[seat]; ok {
		return list
	}
	if name, ok := p.Seats[seat]; ok {
		return []string{name}
	}
	if seat == "spike" && p.SeatContracts[seat].Version > 0 && p.DefaultBackend != "" {
		return []string{p.DefaultBackend}
	}
	return nil
}

// SeatNames answers every seat the policy maps, in either field, in a stable order.
func (p Policy) SeatNames() []string {
	seen := map[string]bool{}
	names := []string{}
	for seat := range p.Seats {
		if !seen[seat] {
			seen[seat] = true
			names = append(names, seat)
		}
	}
	for seat := range p.SeatLists {
		if !seen[seat] {
			seen[seat] = true
			names = append(names, seat)
		}
	}
	sort.Strings(names)
	return names
}

// Check refuses a policy that cannot produce a complete request for every backend it
// names, before the store is read: a dispatch built from such a policy would carry a
// run.request a runner refuses, which is a record asserting a request that cannot run.
//
// Every refusal names the field and the backend, so an operator fixing the document does
// not have to guess which entry is wrong. An override naming an unknown *item* cannot be
// refused here — this face has not read the item set — so Plan refuses that one, against
// the items it did read (design §2: the override map's rot is refused mechanically rather
// than left to fall through a silent default).
func (p Policy) Check() error {
	if c := p.OwnerConsultation; c != nil && (c.Version != 1 || (c.Appetite != "consult" && c.Appetite != "bounded-default")) {
		return drainmodel.Usagef("owner_consultation requires version 1 and appetite consult or bounded-default")
	}

	if p.Hold != nil && strings.TrimSpace(p.Hold.Reason) == "" {
		return drainmodel.Usagef("hold.reason must not be empty: say why the profile is held")
	}
	for _, seat := range p.ReadOnlySeats {
		if len(p.SeatList(seat)) == 0 {
			return drainmodel.Usagef("read_only_seats names seat %q, which the policy does not map", seat)
		}
	}
	for seat := range p.SeatPurposes {
		if len(p.SeatList(seat)) == 0 {
			return drainmodel.Usagef("seat_purposes names seat %q, which the policy does not map", seat)
		}
	}
	if len(p.Backends) == 0 {
		return drainmodel.Usagef("the policy names no backends: a dispatch's run.request needs an adapter program, a model and a timeout")
	}
	if p.DefaultBackend == "" {
		return drainmodel.Usagef("the policy names no default_backend: the one backend a tick dispatches to when no override names another")
	}
	if _, ok := p.Backends[p.DefaultBackend]; !ok {
		return drainmodel.Usagef("the policy's default_backend %q is not one of its backends: want one of %v", p.DefaultBackend, BackendNames(p.Backends))
	}
	for _, name := range BackendNames(p.Backends) {
		if err := checkBackend(name, p.Backends[name]); err != nil {
			return err
		}
	}
	if err := CheckQuotaGroups(&p); err != nil {
		return err
	}
	if err := p.CheckCaps(""); err != nil {
		return err
	}
	for itemID, name := range p.Overrides {
		if _, ok := p.Backends[name]; !ok {
			return drainmodel.Usagef("the policy overrides item %q to backend %q, which is not one of its backends: want one of %v",
				itemID, name, BackendNames(p.Backends))
		}
	}
	for _, seat := range p.SeatNames() {
		if !item.ValidSeatName(seat) {
			return drainmodel.Usagef(InvalidPolicySeatName, seat, p.SeatDeclaration())
		}
		list := p.SeatList(seat)
		if len(list) > 1 && len(p.SeatShares[seat]) == 0 {
			return drainmodel.Usagef("seat %q must name one backend or give every backend a share", seat)
		}
		if pick := p.SeatPicks[seat]; pick != "" && pick != "in-order" && pick != "round-robin" && pick != "random" {
			return drainmodel.Usagef("seat %q pick %q must be in-order, round-robin, or random", seat, pick)
		}
		if shares, ok := p.SeatShares[seat]; ok {
			if len(shares) != len(list) {
				return drainmodel.Usagef("seat %q must give every backend a share", seat)
			}
			for _, share := range shares {
				if share <= 0 || math.IsNaN(share) || math.IsInf(share, 0) {
					return drainmodel.Usagef("seat %q share must be a positive number", seat)
				}
			}
		}
		if len(list) == 0 {
			return drainmodel.Usagef("the policy maps seat %q to an empty list: a seat names at least the one backend it dispatches to", seat)
		}
		if head, ok := p.Seats[seat]; ok && head != list[0] {
			// Only code can build this; the decoder keeps the two fields in step. A seat
			// whose dispatch backend is not its list's head would be read two ways.
			return drainmodel.Usagef("the policy maps seat %q to backend %q but its list starts with %q: a policy is refused rather than read two ways",
				seat, head, list[0])
		}
		seen := map[string]bool{}
		for _, name := range list {
			if _, ok := p.Backends[name]; !ok {
				return drainmodel.Usagef("the policy maps seat %q to backend %q, which is not one of its backends: want one of %v",
					seat, name, BackendNames(p.Backends))
			}
			if seen[name] {
				return drainmodel.Usagef("the policy maps seat %q to backend %q twice", seat, name)
			}
			seen[name] = true
		}
	}
	if len(p.SeatList(item.SeatTriage)) > 0 {
		triageReadOnly := false
		for _, seat := range p.ReadOnlySeats {
			if seat == item.SeatTriage {
				triageReadOnly = true
				break
			}
		}
		if !triageReadOnly {
			return drainmodel.Usagef("policy declares seat %q, which must be listed in read_only_seats", item.SeatTriage)
		}
	}
	for _, seat := range p.ReadOnlySeats {
		if seat == item.SeatMechanic {
			return drainmodel.Usagef("policy lists seat %q in read_only_seats, which is not permitted for a write-capable seat", item.SeatMechanic)
		}
	}
	if err := p.CheckEscalate(); err != nil {
		return drainmodel.Usagef("%v", err)
	}
	return nil
}

// checkBackend refuses one backend entry that cannot produce a complete request, in this
// face's own error type: the fields a request needs are run's rule (run.Backend.Missing),
// and the exit is drain's, because a policy it cannot honour is drain's usage refusal.
func checkBackend(name string, b Backend) error {
	if missing := b.Missing(); missing != "" {
		return drainmodel.Usagef("the policy's backend %q %s", name, missing)
	}
	return nil
}

// CheckAdapters verifies that every backend's adapter exists and is executable.
func (p Policy) CheckAdapters(root string) error {
	_, err := p.CheckAdaptersWithOrigin(root)
	return err
}

// CheckAdaptersWithOrigin verifies that every backend's adapter exists and is
// executable, and reports whether any adapter resolved from tillr's installation.
func (p Policy) CheckAdaptersWithOrigin(root string) (bool, error) {
	usedInstall := false
	for _, name := range BackendNames(p.Backends) {
		_, fromInstall, err := setupcheck.CheckAdapterWithOrigin(root, p.Backends[name].Adapter)
		if fromInstall {
			usedInstall = true
		}
		if err != nil {
			return usedInstall, drainmodel.Usagef("the policy's backend %q: %v", name, err)
		}
		if err := CheckAdapterCompaction(root, p.Backends[name].Adapter); err != nil {
			return usedInstall, drainmodel.Usagef("the policy's backend %q: %v", name, err)
		}
	}
	return usedInstall, nil
}

// CheckAdapterCompaction refuses an adapter that declares compaction (by placing a
// compact entry beside the adapter) without an executable regular compact program.
func CheckAdapterCompaction(root, adapter string) error {
	if adapter == "" {
		return nil
	}
	resolved, err := ResolveAdapterPath(root, adapter)
	if err != nil {
		return drainmodel.Usagef("resolving adapter path %s: %v", adapter, err)
	}
	if resolved == adapter && !filepath.IsAbs(adapter) && !strings.ContainsRune(adapter, filepath.Separator) {
		if found, err := setupcheck.CheckAdapter(root, adapter); err == nil {
			resolved = found
		} else {
			return nil
		}
	}
	compactPath := filepath.Join(filepath.Dir(resolved), "compact")
	if _, lerr := os.Lstat(compactPath); lerr != nil {
		if !os.IsNotExist(lerr) {
			return drainmodel.Usagef("checking adapter compaction program at %s: %v", compactPath, lerr)
		}
		return nil
	}
	info, err := os.Stat(compactPath)
	if err != nil {
		return drainmodel.Usagef("adapter declares compaction at %s, which cannot be stated: %v", compactPath, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return drainmodel.Usagef("adapter declares compaction at %s, which is not an executable regular file", compactPath)
	}
	return nil
}

// FirstBackend answers the backend an item's first dispatch names: its per-item override
// when the policy carries one, else the backend its seat maps to, else the tick's default.
//
// The order is the specificity of the statement. An override is one item's own dispatch
// decision, so it outranks the seat, which is a statement about the kind of work, which in
// turn outranks the default backend for unseated work.
//
// The planner holds items whose explicit seat is not mapped, before it offers a
// dispatch. The default is for work that did not ask for a seat.
func (p Policy) FirstBackend(itemID, seat string) string {
	if name, ok := p.Overrides[itemID]; ok {
		return name
	}
	if seat != "" {
		if list := p.SeatList(seat); len(list) > 0 {
			return list[0]
		}
	}
	return p.DefaultBackend
}

// Request is the complete run.request one dispatch carries, built from the backend the
// item's attempt resolved to.
//
// The derivation is run.Backend.Request, the same function the `request` face calls: the
// route is drawn before the run starts and lands in the argv's `--model` element, which is
// the recorded provenance the design rules for a model id (design §2: because a
// drain.decision embeds the full run.request, a model id in argv is recorded run evidence),
// and nothing else in the request names it. This face decides which backend; run decides
// what a request on it says.
const relBackendsPrefix = "tools/tillr-run/backends/"

// ResolveAdapterPath resolves a repository-relative adapter path. When the
// adapter exists under root (the trunk checkout the loop runs from, such as
// tillr's own repository), it resolves against root so workers running in a
// lane worktree execute the trunk's adapter rather than their own lane's copy.
// When root does not carry the adapter and the path is under
// tools/tillr-run/backends/, it resolves against tillr's installation via
// run.ResolveBackendsDir (honoring TILLR_INSTALL_ROOT) so a consumer repository
// with no tools/tillr-run finds the installed adapter and its side files. Bare
// command names (no path separator) are left for PATH lookup, and absolute
// paths are returned unchanged.
func ResolveAdapterPath(root, adapter string) (string, error) {
	if root == "" || adapter == "" || filepath.IsAbs(adapter) || !strings.ContainsRune(adapter, filepath.Separator) {
		return adapter, nil
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving working directory for root %q: %w", root, err)
	}
	rootPath := filepath.Join(absRoot, adapter)
	if _, err := os.Stat(rootPath); err == nil {
		return rootPath, nil
	}
	clean := filepath.ToSlash(filepath.Clean(adapter))
	if rest, ok := strings.CutPrefix(clean, relBackendsPrefix); ok && rest != "" {
		if backendsDir, err := run.ResolveBackendsDir(); err == nil {
			return filepath.Join(backendsDir, filepath.FromSlash(rest)), nil
		}
	}
	return rootPath, nil
}

func (p Policy) Request(itemID, laneID, runID, backendName string) *run.Request {
	backend := p.Backends[backendName]
	if resolved, err := ResolveAdapterPath(p.Root, backend.Adapter); err == nil {
		backend.Adapter = resolved
	}
	request := backend.Request(itemID, laneID, runID, backendName)
	return &request
}

// BackendNames answers a backend map's names in a stable order, so a refusal naming the
// candidates reads the same twice.
func BackendNames(backends map[string]Backend) []string {
	names := make([]string, 0, len(backends))
	for name := range backends {
		names = append(names, name)
	}
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// LoadPolicy is shared by planning and read faces. No policy is an explicit input:
// Plan reports no-policy, rather than pretending to know the loop's configuration.
func LoadPolicy(ref string) (*Policy, error) { return LoadPolicyAt("", ref) }

// LoadPolicyAt is LoadPolicy against a repository root: when <root>/config/tillr/seats.json
// exists, the policy takes its seat catalog from it. An empty root loads inline only.
func LoadPolicyAt(root, ref string) (*Policy, error) {
	if ref == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(ref)
	if err != nil {
		return nil, drainmodel.Usagef("reading the policy %s: %v", ref, err)
	}
	return DecodePolicyAt(root, ref, raw)
}

func DecodePolicy(ref string, raw []byte) (*Policy, error) { return DecodePolicyAt("", ref, raw) }

// DecodePolicyAt decodes a policy document and, when root has a seat catalog, replaces the
// document's inline read_only_seats and seat_purposes with the catalog's (D-DSP1).
func DecodePolicyAt(root, ref string, raw []byte) (*Policy, error) {
	var p Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, drainmodel.Usagef("reading the policy %s: %v", ref, err)
	}
	p.Ref = ref
	catalog, err := LoadSeatCatalog(root)
	if err != nil {
		return nil, err
	}
	if catalog != nil {
		p.applySeatCatalog(catalog)
	}
	if err := p.Check(); err != nil {
		return nil, err
	}
	if err := p.CheckCaps(root); err != nil {
		return nil, err
	}
	for name, backend := range p.Backends {
		adapter, err := run.ResolvePolicyAdapter(backend.Adapter)
		if err != nil {
			return nil, drainmodel.Usagef("the policy's backend %q: %v", name, err)
		}
		backend.Adapter = adapter
		p.Backends[name] = backend
	}
	p.sourceContent = string(raw)
	return &p, nil
}
