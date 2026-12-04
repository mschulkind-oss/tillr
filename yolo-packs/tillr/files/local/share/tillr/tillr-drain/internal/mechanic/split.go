package mechanic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// SplitPartLimit is the hard cap on parts one mechanic split may file.
const SplitPartLimit = 12

// SplitCallSignal names the measured signal a mechanic split call records: the
// number of distinct causes the mechanic proposes to divide the item by.
const SplitCallSignal = "mechanic-causes"

var generatedPrefixes = []string{"fixer-main-", "defect-", "flaky-", "revert-main-", "disable-main-", "gate-budget-", "sync-remote-", "rebase-fork-", "item-help-"}

// IsGeneratedItem reports whether itemID names a loop-generated repair item, which the
// mechanic may split directly. Worded user items go through a split call instead (P3).
func IsGeneratedItem(itemID string) bool {
	for _, p := range generatedPrefixes {
		if strings.HasPrefix(itemID, p) {
			return true
		}
	}
	return false
}

// SplitOptions carries one mechanic split or split-call invocation.
type SplitOptions struct {
	Root          string
	StorePath     string
	ItemID        string
	MechanicRunID string
	// Commit is the donor commit a split call pins (default HEAD in Root).
	Commit string
	At     time.Time
}

// FileFunc files a split statement read from input and returns the label-to-item map.
type FileFunc func(ctx context.Context, input io.Reader) (map[string]string, error)

func (o SplitOptions) refuse(ctx context.Context, usage int, reason string, proposal map[string]string) error {
	_ = RecordAction(ctx, o.StorePath, ActionPayload{
		MechanicRunID: o.MechanicRunID,
		ItemID:        o.ItemID,
		Ability:       AbilitySplitItem,
		Outcome:       OutcomeRefused,
		UsageInRun:    -1,
		LimitInRun:    SplitPartLimit,
		Reason:        reason,
		Proposal:      proposal,
	})
	return drainmodel.Usagef("%s", reason)
}

// SplitDirect files a mechanic split of a generated repair item by calling file, after
// refusing worded user items and statements with more than SplitPartLimit parts.
func SplitDirect(ctx context.Context, opts SplitOptions, input io.Reader, file FileFunc) (map[string]string, error) {
	if opts.MechanicRunID == "" {
		opts.MechanicRunID = os.Getenv("TILLR_RUN_ID")
	}
	if strings.TrimSpace(opts.ItemID) == "" {
		return nil, opts.refuse(ctx, 0, "split --by mechanic requires --item <item-id>", nil)
	}
	if strings.TrimSpace(opts.MechanicRunID) == "" {
		return nil, opts.refuse(ctx, 0, "split --by mechanic requires --mechanic-run-id <run-id> (or TILLR_RUN_ID)", nil)
	}
	if !IsGeneratedItem(opts.ItemID) {
		return nil, opts.refuse(ctx, 0, fmt.Sprintf("%s is not a generated repair item; use split-call --by mechanic so the design seat divides it (P3)", opts.ItemID), nil)
	}
	raw, err := io.ReadAll(input)
	if err != nil {
		return nil, drainmodel.Externalf("reading split statement: %v", err)
	}
	var shape struct {
		Parts []json.RawMessage `json:"parts"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return nil, opts.refuse(ctx, 0, "split statement is not valid JSON: "+err.Error(), nil)
	}
	if n := len(shape.Parts); n > SplitPartLimit {
		return nil, opts.refuse(ctx, n, fmt.Sprintf("split statement has %d parts; the limit is %d per run", n, SplitPartLimit), nil)
	}
	ids, err := file(ctx, bytes.NewReader(raw))
	if err != nil {
		if e, ok := item.RejectionOf(err); ok {
			_ = opts.refuse(ctx, len(shape.Parts), e.Msg, nil)
		}
		return nil, err
	}
	linked := make([]string, 0, len(ids))
	for _, id := range ids {
		linked = append(linked, id)
	}
	sort.Strings(linked)
	if err := RecordAction(ctx, opts.StorePath, ActionPayload{
		MechanicRunID: opts.MechanicRunID,
		ItemID:        opts.ItemID,
		Ability:       AbilitySplitItem,
		Outcome:       OutcomeOK,
		UsageInRun:    -1,
		LimitInRun:    SplitPartLimit,
		Summary:       fmt.Sprintf("split into %d parts", len(ids)),
		LinkedIDs:     linked,
	}); err != nil {
		return ids, err
	}
	return ids, nil
}

// SplitCallRequest is the proposal a mechanic hands to the design seat: each cause of
// failure mapped to the label of the part that should own it.
type SplitCallRequest struct {
	Causes map[string]string `json:"causes"`
}

// SplitCall pins the mechanic's donor commit and records a pending split call on a
// worded user item, so the item waits on split-call-design and the design seat divides
// it. The mechanic never files the parts of a user item itself.
func SplitCall(ctx context.Context, opts SplitOptions, input io.Reader) (item.SplitCall, error) {
	if opts.MechanicRunID == "" {
		opts.MechanicRunID = os.Getenv("TILLR_RUN_ID")
	}
	if strings.TrimSpace(opts.ItemID) == "" {
		return item.SplitCall{}, opts.refuse(ctx, 0, "split-call --by mechanic requires --item <item-id>", nil)
	}
	if strings.TrimSpace(opts.MechanicRunID) == "" {
		return item.SplitCall{}, opts.refuse(ctx, 0, "split-call --by mechanic requires --mechanic-run-id <run-id> (or TILLR_RUN_ID)", nil)
	}
	if IsGeneratedItem(opts.ItemID) {
		return item.SplitCall{}, opts.refuse(ctx, 0, fmt.Sprintf("%s is a generated repair item; use split --by mechanic", opts.ItemID), nil)
	}
	var req SplitCallRequest
	if err := json.NewDecoder(input).Decode(&req); err != nil {
		return item.SplitCall{}, opts.refuse(ctx, 0, "split-call proposal is not valid JSON: "+err.Error(), nil)
	}
	parts := map[string]bool{}
	for cause, part := range req.Causes {
		if strings.TrimSpace(cause) == "" || strings.TrimSpace(part) == "" {
			return item.SplitCall{}, opts.refuse(ctx, 0, "split-call proposal maps every cause to a part label; found an empty one", req.Causes)
		}
		parts[part] = true
	}
	if len(parts) < 2 {
		return item.SplitCall{}, opts.refuse(ctx, len(parts), "split-call proposal needs at least two parts", req.Causes)
	}
	if len(parts) > SplitPartLimit {
		return item.SplitCall{}, opts.refuse(ctx, len(parts), fmt.Sprintf("split-call proposal has %d parts; the limit is %d", len(parts), SplitPartLimit), req.Causes)
	}
	root := opts.Root
	if root == "" {
		root = "."
	}
	sha, err := gitOut(ctx, root, "rev-parse", "--verify", firstNonEmpty(opts.Commit, "HEAD")+"^{commit}")
	if err != nil {
		return item.SplitCall{}, opts.refuse(ctx, 0, "donor commit does not resolve: "+err.Error(), req.Causes)
	}
	git := func(ctx context.Context, repo string, args ...string) (string, error) {
		return gitOut(ctx, repo, args...)
	}
	if err := drainmodel.WriteRunPin(ctx, git, root, opts.MechanicRunID, sha, false); err != nil {
		return item.SplitCall{}, opts.refuse(ctx, 0, "pinning the donor commit: "+err.Error(), req.Causes)
	}
	at := opts.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	storePath := opts.StorePath
	if storePath == "" {
		storePath = filepath.Join(root, ".tillr", "state.db")
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return item.SplitCall{}, drainmodel.Incompatiblef("opening split-call store: %v", err)
	}
	defer s.Close()
	var call item.SplitCall
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		call, err = item.RecordSplitCall(ctx, tx, item.SplitCall{
			Caller:    item.SplitCallerMechanic,
			Timestamp: at,
			ItemID:    opts.ItemID,
			RunID:     opts.MechanicRunID,
			DonorRef:  drainmodel.PinRef(opts.MechanicRunID),
			DonorSHA:  sha,
			Signals:   []item.SplitSignal{{Signal: SplitCallSignal, Files: int64(len(req.Causes))}},
		})
		return err
	})
	if err != nil {
		if e, ok := item.RejectionOf(err); ok {
			_ = opts.refuse(ctx, 0, e.Msg, req.Causes)
		}
		return item.SplitCall{}, err
	}
	err = RecordAction(ctx, opts.StorePath, ActionPayload{
		MechanicRunID: opts.MechanicRunID,
		ItemID:        opts.ItemID,
		Ability:       AbilitySplitItem,
		Outcome:       OutcomeOK,
		UsageInRun:    -1,
		LimitInRun:    SplitPartLimit,
		Summary:       fmt.Sprintf("split-call to split-call-design; donor %s; %d parts proposed", sha, len(parts)),
		TreeSHA:       sha,
		Proposal:      req.Causes,
	})
	return call, err
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
