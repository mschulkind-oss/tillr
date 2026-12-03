// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package vantage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/docquestions"
)

// This package is the item command's, board's and planner's shared source of
// design-document question state. It reads Vantage's own index rather than parsing
// the documents here, because all three must answer "what is still open" the same way:
// a second parser in
// this repository is a second answer, and documents that number their questions already
// produced one disagreement (six queued items the dash-bullet parser reported as carrying
// none).

// Question is one question Vantage's index reports for a design document, as the index
// states it.
//
// The planner reads the identifier and the state; the board reads the title and carries
// `preference`, `leaning` and `blockedOn` through to its own payload. All of them are the
// index's fields, decoded once here so the two faces cannot read the same question two
// ways. The item command likewise reads the identifier, title and state here.
type Question = docquestions.Question
type Blockers = docquestions.Blockers

type BlockerKind = docquestions.BlockerKind

const (
	BlockerKindTarget   = docquestions.BlockerKindTarget
	BlockerKindExternal = docquestions.BlockerKindExternal
	BlockerKindUnknown  = docquestions.BlockerKindUnknown
)

type Blocker = docquestions.Blocker

const QuestionAnswered = docquestions.QuestionAnswered

func FirstUnanswered(questions []Question) (Question, bool) {
	return docquestions.FirstUnanswered(questions)
}

type DocumentQuestions = docquestions.DocumentQuestions
type Dependency = docquestions.Dependency
type FragmentKind = docquestions.FragmentKind
type FragmentResolution = docquestions.FragmentResolution

const (
	FragmentWholeDocument   = docquestions.FragmentWholeDocument
	FragmentActiveQuestion  = docquestions.FragmentActiveQuestion
	FragmentSettled         = docquestions.FragmentSettled
	FragmentMissingDocument = docquestions.FragmentMissingDocument
	FragmentMissingFragment = docquestions.FragmentMissingFragment
)

const (
	StageRoleOpen  = docquestions.StageRoleOpen
	StageRoleReady = docquestions.StageRoleReady
	StageRoleBuilt = docquestions.StageRoleBuilt
	StageRoleDone  = docquestions.StageRoleDone
)

type QuestionSource = docquestions.QuestionSource
type AuditEval = docquestions.AuditEval

const (
	DesignAuditStatusWaitingOnOwner = docquestions.DesignAuditStatusWaitingOnOwner
	DesignAuditStatusPlanReady      = docquestions.DesignAuditStatusPlanReady
)

func CanonicalDesignAuditKeys(docPath string, questions []Question) []string {
	return docquestions.CanonicalDesignAuditKeys(docPath, questions)
}

func CanonicalDesignAuditSHA256(content []byte) string {
	return docquestions.CanonicalDesignAuditSHA256(content)
}

func EvaluateDesignAudit(docPath string, content []byte, liveUnanswered []Question) AuditEval {
	return docquestions.EvaluateDesignAudit(docPath, content, liveUnanswered)
}

func StampDesignAudit(docPath string, content []byte, liveUnanswered []Question, status string) ([]byte, error) {
	return docquestions.StampDesignAudit(docPath, content, liveUnanswered, status)
}

func ClearDesignAudit(content []byte) ([]byte, error) {
	return docquestions.ClearDesignAudit(content)
}

// VantageQuestions is the production QuestionSource: the tree decides whether a document is
// there, and Vantage's index decides what it asks.
//
// The index is read on first use rather than at construction, because a tick whose items
// name no design document must not pay for a subprocess that walks the tree — and a
// subprocess per tick is a cost the suite that drives a hundred ticks would otherwise pay a
// hundred times.
type VantageQuestions struct {
	// Root is the repository the items' relative design_doc references resolve against.
	Root string
	// Command is the program that answers the index, as one argv. Empty is
	// DefaultIndexCommand.
	Command []string
	// Context is the tick's context, so a cancelled tick stops the tool. Nil is a background
	// context.
	Context context.Context

	read  bool
	index VantageIndex
}

// DocumentPresence answers only whether the tree holds the document. It never
// starts the questions index, so a presence check does not depend on that tool.
func (v *VantageQuestions) DocumentPresence(path string) (DocumentQuestions, error) {
	if path == "" || v == nil {
		return DocumentQuestions{}, nil
	}
	resolved := path
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(v.Root, resolved)
	}
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// The reference names no file in the tree, so no index can answer for it. This is
			// the tree's answer and it does not need the tool: it stays `design-doc-missing`
			// even when the tool is absent.
			return DocumentQuestions{}, nil
		}
		return DocumentQuestions{}, err
	}
	return DocumentQuestions{Present: true}, nil
}

// Document answers one design document's presence and indexed questions.
func (v *VantageQuestions) Document(path string) (DocumentQuestions, error) {
	present, err := v.DocumentPresence(path)
	if err != nil || !present.Present {
		return present, err
	}
	// The index names documents relative to the root it walked, so an absolute reference is
	// keyed the way the index spells it.
	key := path
	if filepath.IsAbs(key) {
		root, err := filepath.Abs(v.Root)
		if err != nil {
			return DocumentQuestions{}, fmt.Errorf("resolving question index root: %w", err)
		}
		key, err = filepath.Rel(root, key)
		if err != nil {
			return DocumentQuestions{}, fmt.Errorf("resolving question index document: %w", err)
		}
	}
	questions, err := v.questions(key)
	if err != nil {
		return DocumentQuestions{}, err
	}
	ledgerIDs, _ := v.index.LedgerIDs(key)
	anchorIDs, _ := v.index.AnchorIDs(key)
	return DocumentQuestions{
		Present:   true,
		Questions: questions,
		LedgerIDs: ledgerIDs,
		AnchorIDs: anchorIDs,
	}, nil
}

// Done shares the lazy index with question reads; retirement does not start a
// second index subprocess for every pass at the same repository revision.
func (v *VantageQuestions) Done(path string) (bool, error) {
	if _, err := v.questions(path); err != nil {
		return false, err
	}
	return v.index.Done(path)
}

// StageRole shares the lazy index with question reads and returns the four-valued stage role
// ("open", "ready", "built", "done", or "" when unstaged/unmapped) for path.
func (v *VantageQuestions) StageRole(path string) (string, error) {
	if _, err := v.questions(path); err != nil {
		return "", err
	}
	return v.index.StageRole(path)
}

// Status shares the lazy index with question reads and returns the document's frontmatter status.
func (v *VantageQuestions) Status(path string) (string, error) {
	if _, err := v.questions(path); err != nil {
		return "", err
	}
	return v.index.Status(path)
}

// PlanningActions shares the lazy index with question reads and returns the document's
// top-level planning-actions frontmatter value.
func (v *VantageQuestions) PlanningActions(path string) (string, error) {
	if _, err := v.questions(path); err != nil {
		return "", err
	}
	return v.index.PlanningActions(path)
}

// DependsOn shares the lazy index with question reads and returns the document's dependsOn entries.
func (v *VantageQuestions) DependsOn(path string) ([]Dependency, error) {
	if _, err := v.questions(path); err != nil {
		return nil, err
	}
	return v.index.DependsOn(path)
}

// DesignUnansweredQuestions shares the lazy index with question reads and returns every
// unanswered question on path itself plus any unanswered question referenced by a #OQ-*
// fragment in path's dependsOn list.
func (v *VantageQuestions) DesignUnansweredQuestions(path string) ([]Question, error) {
	if _, err := v.questions(path); err != nil {
		return nil, err
	}
	return v.index.DesignUnansweredQuestions(path)
}

// LoadedIndex returns the index if it has already been read (including via Preloaded),
// and whether it was read. It never starts the index command.
func (v *VantageQuestions) LoadedIndex() (VantageIndex, bool) {
	if v == nil || !v.read {
		return VantageIndex{}, false
	}
	return v.index, true
}

// questions answers one document's questions from the index, reading the index first if this
// is the first document asked about.
func (v *VantageQuestions) questions(path string) ([]Question, error) {
	if !v.read {
		ctx := v.Context
		if ctx == nil {
			ctx = context.Background()
		}
		v.index = ReadVantageIndex(ctx, v.Root, v.Command)
		v.read = true
	}
	return v.index.Questions(path)
}

type VantageIndex = docquestions.Index

// DefaultIndexCommand is the program that answers Vantage's index, spelled as this
// repository's intended installation invokes it: through uvx, without requiring a
// standalone checker on PATH. Callers may explicitly override the command. A missing
// or failed command produces questions-unknown, never an empty question list.
var DefaultIndexCommand = []string{"uvx", "vantage-check", "index", "--format", "json"}

// IndexTimeout bounds the index command. It is a wall on the tool and not a budget on the
// tick: a tool that has not answered by then is the `questions-unknown` case, and the item is
// held rather than dispatched on a guess. It is generous because the index walks every
// planning document in the tree, which on a repository this size takes seconds.
const IndexTimeout = 2 * time.Minute

// IndexWaitDelay is how long the command's pipes may stay open after the timeout killed it.
const IndexWaitDelay = 5 * time.Second

// ReadVantageIndex runs the index command over root and answers the questions it reports.
//
// The failure is carried in the value rather than returned beside it because every caller
// has to make the same decision about an unreadable index, and a value that cannot be
// mistaken for "no questions" is what makes that decision impossible to get wrong.
func ReadVantageIndex(ctx context.Context, root string, command []string) VantageIndex {
	out, err := RunIndexCommand(ctx, root, command)
	if err != nil {
		return docquestions.ErrorIndex(err)
	}
	return ParseIndex(out, IndexCommandName(command))
}

// IndexCommandName is how a refusal names the index command: the argv as one line, the
// default when none was given.
func IndexCommandName(command []string) string {
	if len(command) == 0 {
		command = DefaultIndexCommand
	}
	return strings.Join(command, " ")
}

var allowDefaultIndexInTest bool

// RunIndexCommand runs the index command over root and answers its raw JSON. It is the
// half of ReadVantageIndex a caller that keeps the document — the observatory's index cache,
// which hands one walk to several readers — needs on its own.
func RunIndexCommand(ctx context.Context, root string, command []string) ([]byte, error) {
	named := IndexCommandName(command)
	if testing.Testing() && !allowDefaultIndexInTest && (len(command) == 0 || command[0] == "uvx") {
		return nil, fmt.Errorf("running %s: refused under go test; pass a test index command or Preloaded", named)
	}
	if len(command) == 0 {
		command = DefaultIndexCommand
	}
	ctx, cancel := context.WithTimeout(ctx, IndexTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Dir = root
	// A launcher such as uvx leaves its child holding the stdout pipe after the launcher is
	// killed at the timeout; without a delay Output waits on that pipe indefinitely.
	cmd.WaitDelay = IndexWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" && ctx.Err() != nil {
			detail = ctx.Err().Error()
		}
		return nil, fmt.Errorf("running %s: %w: %s", named, err, detail)
	}
	return out, nil
}

// ParseIndex reads an index document a caller already holds. A document that is not an
// index answers the same refusal ReadVantageIndex would, named after where it came from.
func ParseIndex(raw []byte, from string) VantageIndex {
	return docquestions.ParseIndexJSON(raw, from)
}

// IndexError is an index that could not be read, carrying why: every question asked of it
// refuses with that error, which the planner and the board answer as `questions-unknown`.
func IndexError(err error) VantageIndex {
	return docquestions.ErrorIndex(err)
}

// Preloaded is a VantageQuestions whose index was already read, so asking it a question
// starts no subprocess. The answers are the index's, exactly as if this source had run the
// command itself: a refused index still refuses every document.
func Preloaded(root string, index VantageIndex) *VantageQuestions {
	return &VantageQuestions{Root: root, read: true, index: index}
}

func parseVantageIndex(raw []byte) (VantageIndex, error) {
	idx := docquestions.ParseIndexJSON(raw, "index")
	if err := idx.Err(); err != nil {
		return VantageIndex{}, err
	}
	return idx, nil
}

// WithoutQuestions answers the questions whose ids are not in ids, in the same order. A
// question the loop published for one item is that item's hold alone, so a reader drops
// the ids published for other items before asking FirstUnanswered.
func WithoutQuestions(questions []Question, ids []string) []Question {
	return docquestions.WithoutQuestions(questions, ids)
}
