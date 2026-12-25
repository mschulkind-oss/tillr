// Architecture and invariants: docs/reference/tillr-designer-sessions.md
package drain

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/designsettle"
	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// deskDocument routes comment items and single-document design-seat runs
// (row.DesignDoc or a single .md entry in row.Allowed) to desk-<doc>,
// regardless of whether [comments] is configured.
func deskDocument(row itemRow, _ *settings.Comments) string {
	if item.IsCommentItem(row.ItemID) {
		return row.DesignDoc
	}
	if row.Seat != "design" {
		return ""
	}
	if doc, ok := cleanDeskMarkdownPath(row.DesignDoc); ok {
		return doc
	}
	docs := map[string]bool{}
	for _, allowed := range row.Allowed {
		if strings.HasSuffix(allowed, "/") {
			continue
		}
		if doc, ok := cleanDeskMarkdownPath(allowed); ok {
			docs[doc] = true
		}
	}
	if len(docs) == 1 {
		for doc := range docs {
			return doc
		}
	}
	return ""
}

// commentsMaxRunning caps comment desks at comments.max_running, and never above
// ordinary_lanes: desks share the ordinary pool, so a larger setting cannot start more.
func commentsMaxRunning(c *settings.Comments, ordinaryLanes int) int64 {
	limit := int64(max(ordinaryLanes, 0))
	if c != nil && c.MaxRunning > 0 && c.MaxRunning < limit {
		return c.MaxRunning
	}
	return limit
}

func countDocumentDesks(held, assigned map[string]bool) int64 {
	busy := map[string]bool{}
	for lane, held := range held {
		if held && documentDesk(lane) {
			busy[lane] = true
		}
	}
	for lane := range assigned {
		if documentDesk(lane) {
			busy[lane] = true
		}
	}
	return int64(len(busy))
}

func (l *Loop) commentBatch(ctx context.Context, id string) (*item.CommentBatch, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var batch *item.CommentBatch
	err = s.ReadTx(ctx, func(r *store.Reader) error { var e error; batch, e = item.ReadCommentBatch(r, id); return e })
	return batch, err
}

func commentThreadTask(batch *item.CommentBatch, moved, transcript, durable, inventory string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Answer the review comments on %s.\n\n", batch.Document)
	for _, c := range batch.Comments {
		passage := c.CapturedBlock
		if passage == "" {
			passage = c.SelectedText
		}
		fmt.Fprintf(&b, "Comment id: %s\nTurn count: %d\nHeading: %s\nPassage:\n%s\nQuestion id: %s\nThread:\nReviewer: %s\n", c.ID, len(c.Reactions), c.Heading, passage, c.QuestionID, c.Comment)
		for _, r := range c.Reactions {
			fmt.Fprintf(&b, "%s\n", r)
		}
		b.WriteString("\n")
	}
	b.WriteString("Revise the document so a first reader never has the question.\nA comment that rules on an open question is recorded by the answering protocol.\nA comment that only asks gets a reply and settles nothing.\nNever copy the thread into the document.\n\n")
	b.WriteString("Settlement accepts only two outcomes on a non-built, non-retired design:\n")
	b.WriteString("- Outcome 1 (questions remain open): keep >= 1 unanswered question directive (on the design or its #OQ-* depends-on), set `status: in-review` and `stage: DESIGN`, name the open question ID(s) in your reply summary, and state that nothing is built.\n")
	fmt.Fprintf(&b, "  If a 🔒 question needs an out-of-scope investigation or tool defect fix, write %s with JSON fields: `kind` (`\"investigation\"` or `\"defect\"`), `question_id`, `title`, `prompt`, and optional `allowed_paths`.\n", filepath.Join(durable, "needs_help.json"))
	b.WriteString("- Outcome 2 (zero open questions remain): resolve/compact all questions, set `status: accepted` and `stage: DECIDED`, and state in your reply summary that zero open questions remain, the design moved to planning, and the code is not built yet.\n")
	b.WriteString("  If a companion `<topic>-plan.md` exists: update it in the same commit when requirements or decisions changed (or set it back to `stage: SKETCH` when a full replan is needed); on pure prose clarifications or link rewrites, leave it `DECIDED` with no restamping needed (leave the `plan` seat as the last defense on plan quality).\n\n")
	b.WriteString(inventory)
	fmt.Fprintf(&b, "What moved: %s\n", moved)
	if transcript != "" {
		fmt.Fprintf(&b, "Previous session transcript (optional reading): %s\n", transcript)
	}
	fmt.Fprintf(&b, "Write one commit for a revision, and exactly one JSON line per comment to %s. Each line carries id, round (the turn count above), and summary. If the document already answers the comment, write the replies without a commit and end RESULT: done.\n", filepath.Join(durable, commentRepliesFile))
	b.WriteString("A reply-only comment run may finish without a commit.\n")
	b.WriteString("This turn edits only the document, its companion plan and linking roadmaps; it never edits code or builds a feature. Every summary states both what changed in the saved document and the build status of any implied implementation work, in one of four cases:\n")
	b.WriteString("1. Answer only (no edit): answer from verified tree evidence and state that the document was not modified.\n")
	b.WriteString("2. Document-only or already live: name the updated section or ledger row and state that no code build is owed.\n")
	b.WriteString("3. Recorded and queued to build: name the compacted ledger row or section (and the `stage: DECIDED` transition when the last question closed), name the companion plan or unblocked item, and state explicitly that the code is not built yet.\n")
	b.WriteString("4. Recorded, still held on other open questions: name what was saved, state not built yet, and list the open questions still holding the design or its dependent steps.\n")
	return b.String()
}

// commentInventory is the brief's short factual inventory of the document: its remaining
// open questions, the stored items held on it, and whether its companion plan exists. A
// questions index that cannot be read is said so rather than listed as empty.
func (s *LaneStager) commentInventory(ctx context.Context, doc string) string {
	var b strings.Builder
	b.WriteString("Inventory of the document now:\n")
	switch {
	case s.Questions == nil:
		b.WriteString("- Open questions: not read in this run; read the document's question directives.\n")
	default:
		if answer, err := s.Questions(ctx).Document(doc); err != nil {
			b.WriteString("- Open questions: the questions index could not be read; that is not a statement that none are open.\n")
		} else if open := openquestions.Open(answer.Questions); len(open) == 0 {
			b.WriteString("- Open questions: none.\n")
		} else {
			b.WriteString("- Open questions:\n")
			for _, q := range open {
				fmt.Fprintf(&b, "  - %s — %s\n", q.ID, strings.TrimSpace(q.Title))
			}
		}
	}
	held := []string{}
	if st, err := store.OpenRead(ctx, s.Store); err == nil {
		_ = st.ReadTx(ctx, func(r *store.Reader) error {
			waits, e := item.ReadQuestionWaits(r)
			for id, w := range waits {
				for _, ref := range w.Refs {
					if ref.DocPath == doc {
						held = append(held, id)
						break
					}
				}
			}
			return e
		})
		st.Close()
	}
	sort.Strings(held)
	if len(held) == 0 {
		b.WriteString("- Items held on this document: none.\n")
	} else {
		fmt.Fprintf(&b, "- Items held on this document: %s.\n", strings.Join(held, ", "))
	}
	plan := strings.TrimSuffix(doc, ".md") + "-plan.md"
	if _, err := os.Stat(filepath.Join(s.Root, plan)); err == nil {
		fmt.Fprintf(&b, "- Companion plan: %s exists and is in your allowed paths.\n", plan)
	} else {
		fmt.Fprintf(&b, "- Companion plan: %s does not exist.\n", plan)
	}
	b.WriteString("\n")
	return b.String()
}

func (s *LaneStager) commentTask(ctx context.Context, spec StageSpec, durable string) (string, error) {
	st, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return "", err
	}
	defer st.Close()
	var batch *item.CommentBatch
	var d *lastDesigner
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		batch, e = item.ReadCommentBatch(r, spec.ItemID)
		if e != nil || batch == nil {
			return e
		}
		d, e = readDesigner(r, batch.Document)
		return e
	})
	if err != nil || batch == nil {
		return "", err
	}
	moved, transcript := "new session; read the document", ""
	if d != nil {
		transcript = d.Transcript
		if spec.SessionID == d.SessionID && d.BlobID == "" {
			moved = "no recorded document blob; read the document"
		} else if spec.SessionID == d.SessionID {
			old, e := s.git(ctx, s.Root, "cat-file", "blob", d.BlobID)
			if e != nil {
				return "", e
			}
			current, e := s.git(ctx, s.Root, "show", spec.BaseSHA+":"+batch.Document)
			if e != nil {
				return "", e
			}
			if old == current {
				moved = "unchanged"
			} else {
				diff, e := s.git(ctx, s.Root, "diff", d.BlobID, spec.BaseSHA+":"+batch.Document)
				if e != nil {
					return "", e
				}
				if strings.Count(diff, "\n") < 400 {
					moved = "\n" + diff
				} else {
					moved = "the document was rewritten; read it again"
				}
			}
			if d.Compacted {
				moved += "\nYour earlier conversation was summarized."
			}
		}
	}
	return commentThreadTask(batch, moved, transcript, durable, s.commentInventory(ctx, batch.Document)), nil
}

func (l *Loop) stageComment(ctx context.Context, d *Decision, spec *StageSpec) error {
	if !item.IsCommentItem(d.ItemID) && d.DeskDocument == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := run.EnsureLaneFree(tx, d.LaneID); err != nil {
			return err
		}
		session, err := sessionIDFor(d.DesignerSessionID)
		if err != nil {
			return err
		}
		spec.SessionID = session
		d.DesignerSessionID = session
		if !item.IsCommentItem(d.ItemID) {
			return nil
		}
		if _, err = tx.Exec("INSERT INTO comment_runs(run_id,item_id,session_id,reason) VALUES(?,?,?,?) ON CONFLICT(run_id) DO NOTHING", d.RunRequest.RunID, d.ItemID, session, d.DesignerReason); err != nil {
			return err
		}
		return desk.RecordCommentArrivals(tx, d.ItemID, d.Designer, d.DesignerReason)
	}); err != nil {
		return err
	}
	return l.forwardCommentsToRunningPieces(ctx, d.ItemID)
}

// resumeDeskRequest makes a desk run that resumes a recorded designer session a resume
// launch. A resumed-* designer reason pins the recorded session id, but sets neither Resume
// nor SessionTurn, so the run face launches a new session and passes --session-id for a
// session that already exists; the harness refuses that as "already in use", and the item
// takes a resume-failed hold. A resumed session receives its resume prompt in place of the
// staged brief (docs/reference/tillr-designer-sessions.md, "The staged brief and the one
// fallback"), so the prompt is this run's staged brief and the comments survive. SessionTurn
// is left unset: seat selection, lane reset and node-base choice read it.
func resumeDeskRequest(req *run.Request, d Decision, laneDir string) error {
	if req == nil || !strings.HasPrefix(d.DesignerReason, "resumed-") || d.DesignerSessionID == "" {
		return nil
	}
	if !item.IsCommentItem(d.ItemID) && d.DeskDocument == "" {
		return nil
	}
	if req.FreshSession || req.Resume || req.SessionTurn {
		return nil
	}
	brief, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		return fmt.Errorf("reading the desk run's staged brief: %w", err)
	}
	req.Resume = true
	req.ResumePrompt = string(brief)
	return nil
}

// recordDesigner reads only settled messages, never partial usage snapshots. Absent
// provider measurements stay NULL; neither the wall clock nor settings invent them.
func (l *Loop) recordDesigner(ctx context.Context, decision Decision, rec run.Record) error {
	doc := decision.DeskDocument
	if item.IsCommentItem(rec.ItemID) {
		batch, err := l.commentBatch(ctx, rec.ItemID)
		if err != nil {
			return err
		}
		if batch == nil {
			return Internalf("comment item %s has no batch", rec.ItemID)
		}
		doc = batch.Document
	}
	if doc == "" {
		return nil
	}
	session, err := ReadSessionID(l.laneDirPath(rec.LaneID))
	if err != nil {
		return err
	}
	d := lastDesigner{Document: doc, SessionID: session, Backend: rec.Backend, Model: rec.Route, Desk: rec.LaneID, RunID: rec.RunID, Compacted: decision.DesignerReason == "resumed-compacted"}
	if d.Model == "" && decision.RunRequest != nil {
		d.Model = decision.RunRequest.Route()
	}
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind != "log" {
			continue
		}
		d.Transcript = ref.Ref
		f, e := os.Open(ref.Ref)
		if e != nil {
			return e
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 64<<10), 16<<20)
		for scan.Scan() {
			var event struct {
				Type       string `json:"type"`
				ID         string `json:"id"`
				Transcript string `json:"transcript"`
				Message    struct {
					Role      string `json:"role"`
					Timestamp int64  `json:"timestamp"`
					Model     string `json:"model"`
					Usage     struct {
						Input    int  `json:"input"`
						Output   int  `json:"output"`
						Read     int  `json:"cacheRead"`
						Write    int  `json:"cacheWrite"`
						Write1h  *int `json:"cacheWrite1h"`
						Lifetime *int `json:"cacheLifetimeSeconds"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(scan.Bytes(), &event) != nil {
				continue
			}
			if event.Type == "session" {
				if event.ID != "" {
					d.SessionID = event.ID
				}
				if event.Transcript != "" {
					d.Transcript = event.Transcript
				}
			}
			if event.Type == "auto_compaction_end" {
				d.Compacted = true
			}
			if event.Type != "turn_end" || event.Message.Role != "assistant" {
				continue
			}
			m := event.Message
			if m.Timestamp > 0 {
				d.LastRequest = time.UnixMilli(m.Timestamp).UTC().Format(time.RFC3339Nano)
			}
			// Compare policy routes to policy routes at dispatch: streams may name only
			// the physical model id, not the provider-qualified route that selected it.
			if d.Model == "" && m.Model != "" {
				d.Model = m.Model
			}
			tokens := m.Usage.Input + m.Usage.Read + m.Usage.Write + m.Usage.Output
			d.ContextTokens = &tokens
			d.CacheLifetimeSeconds = m.Usage.Lifetime
			// Anthropic's reported one-hour cache-creation split identifies the retention
			// of the most recent cache write; a cache-read alone does not report its lifetime.
			if d.CacheLifetimeSeconds == nil && m.Usage.Write > 0 && m.Usage.Write1h != nil {
				lifetime := 300
				if *m.Usage.Write1h > 0 {
					lifetime = 3600
				}
				d.CacheLifetimeSeconds = &lifetime
			}
		}
		e = scan.Err()
		f.Close()
		if e != nil {
			return e
		}
	}
	// A failed writing run can end before it creates its document. It still
	// becomes the last designer; an absent blob remains unknown.
	if !l.laneWorktreeMissing(rec.LaneID) {
		blob, err := l.git(ctx, l.laneTarget(rec.LaneID), "ls-tree", "--format=%(objectname)", "HEAD", "--", ":(literal)"+doc)
		if err != nil {
			return err
		}
		d.BlobID = strings.TrimSpace(blob)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		previous, err := readDesignerFor(tx.Reader(), doc, d.Backend, d.Model)
		if err != nil {
			return err
		}
		if previous == nil {
			// A row saved before keyed rows existed is the document's only entry.
			legacy, err := readDesigner(tx.Reader(), doc)
			if err != nil {
				return err
			}
			if legacy != nil && legacy.Backend == d.Backend && legacy.Model == d.Model {
				previous = legacy
			}
		}
		if previous != nil && previous.SessionID == d.SessionID {
			d.Compacted = d.Compacted || previous.Compacted
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		for _, key := range []string{doc, designerKey(doc, d.Backend, d.Model)} {
			if _, err = tx.Exec("INSERT INTO last_designers(document,record) VALUES(?,?) ON CONFLICT(document) DO UPDATE SET record=excluded.record", key, string(raw)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (l *Loop) readCommentReplies(ctx context.Context, c Candidate) (*item.CommentBatch, []commentReply, error) {
	batch, err := l.commentBatch(ctx, c.ItemID)
	if err != nil || batch == nil {
		return batch, nil, err
	}
	file := filepath.Join(run.DurableDir(l.laneDirPath(c.LaneID), c.RunID), commentRepliesFile)
	raw, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		runFile := filepath.Join(RunDir(l.cfg.Root, c.RunID), commentRepliesFile)
		if rRaw, rErr := os.ReadFile(runFile); rErr == nil {
			raw, err = rRaw, nil
		}
	}
	if err != nil {
		return batch, nil, fmt.Errorf("criterion 1: reading reply file: %w", err)
	}
	expected := map[string]item.ReviewComment{}
	for _, v := range batch.Comments {
		expected[v.ID] = v
	}
	replies := []commentReply{}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 64<<10), 8<<20)
	for scan.Scan() {
		if strings.TrimSpace(scan.Text()) == "" {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(scan.Bytes(), &fields); err != nil {
			return batch, nil, fmt.Errorf("criterion 1: malformed reply: %w", err)
		}
		if round, ok := fields["round"]; !ok || bytes.Equal(bytes.TrimSpace(round), []byte("null")) {
			return batch, nil, fmt.Errorf("criterion 1: reply omits its turn count")
		}
		var r commentReply
		if err := json.Unmarshal(scan.Bytes(), &r); err != nil {
			return batch, nil, fmt.Errorf("criterion 1: malformed reply: %w", err)
		}
		comment, ok := expected[r.ID]
		if !ok || r.Round != len(comment.Reactions) || strings.TrimSpace(r.Summary) == "" {
			return batch, nil, fmt.Errorf("criterion 1: missing, duplicate, foreign or wrong-turn reply %q", r.ID)
		}
		delete(expected, r.ID)
		r.Path = batch.Document
		r.RootTextVersion = comment.RootTextVersion
		hash := sha256.Sum256([]byte(c.ItemID + "\x00" + r.ID))
		r.Nonce = "tillr-" + hex.EncodeToString(hash[:])
		replies = append(replies, r)
	}
	if err := scan.Err(); err != nil {
		return batch, nil, err
	}
	if len(expected) > 0 {
		return batch, nil, fmt.Errorf("criterion 1: reply file misses %d comments", len(expected))
	}
	return batch, replies, nil
}

// commentDelivery is one reply receipt row. Source, Landed, Touched (a JSON array of paths)
// and Summaries (a JSON array of per-comment replies) are the canonical receipt the CLI and
// the Observatory read; the origin sink is written from Body only for source "vantage".
type commentDelivery struct {
	RunID, ItemID, Document, BlobID, Body string
	Source, Landed, Touched, Summaries    string
}

// commentSource is the arrival source of a batch; a batch recorded before sources existed
// came from Vantage.
func commentSource(b *item.CommentBatch) string {
	if b.Source == "" {
		return "vantage"
	}
	return b.Source
}

func (l *Loop) deliverCommentReplies(ctx context.Context, c Candidate) error {
	if !item.IsCommentItem(c.ItemID) {
		return nil
	}
	batch, replies, err := l.readCommentReplies(ctx, c)
	if err != nil || batch == nil {
		return err
	}
	delivery := commentDelivery{RunID: c.RunID, ItemID: c.ItemID, Document: batch.Document, Source: commentSource(batch)}
	var revision, outcome string
	answered := false
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		// A replay uses immutable stored bytes, not a reply file changed after settlement.
		err := r.QueryRow("SELECT blob_id,body,source,landed_commit,touched,summaries FROM comment_deliveries WHERE run_id=?", c.RunID).Scan(&delivery.BlobID, &delivery.Body, &delivery.Source, &delivery.Landed, &delivery.Touched, &delivery.Summaries)
		if err == nil {
			if delivery.Source == "" {
				delivery.Source = commentSource(batch)
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err = r.QueryRow("SELECT outcome FROM comment_runs WHERE run_id=?", c.RunID).Scan(&outcome); err != nil {
			return err
		}
		if outcome == "answered" {
			revision, answered = c.HeadSHA, true
			return nil
		}
		var exists bool
		if err = r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')").Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return Externalf("reply delivery needs a recorded landing for %s", c.RunID)
		}
		err = r.QueryRow("SELECT trunk_after FROM landings WHERE item_id=? AND run_id=? AND result='landed' ORDER BY event_seq DESC LIMIT 1", c.ItemID, c.RunID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return Externalf("reply delivery needs a recorded landing for %s", c.RunID)
		}
		if err == nil {
			// Read the document from the commit that carries the landing now.
			revision, err = heavy.RewriteResolve(r, revision)
		}
		return err
	})
	s.Close()
	if err != nil {
		return err
	}
	if delivery.BlobID == "" {
		delivery.BlobID, err = l.revParse(ctx, l.cfg.Root, revision+":"+batch.Document)
		if err != nil {
			return err
		}
		var body bytes.Buffer
		encoder := json.NewEncoder(&body)
		for _, r := range replies {
			if err = encoder.Encode(r); err != nil {
				return err
			}
		}
		delivery.Body = body.String()
		paths := []string{}
		if !answered {
			delivery.Landed = revision
			out, err := l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", revision)
			if err != nil {
				return err
			}
			for _, p := range strings.Split(out, "\n") {
				if p = strings.TrimSpace(p); p != "" {
					paths = append(paths, p)
				}
			}
		}
		summaries := make([]itemmeta.CommentReceiptSummary, 0, len(replies))
		for _, r := range replies {
			summaries = append(summaries, itemmeta.CommentReceiptSummary{ID: r.ID, Round: r.Round, Summary: r.Summary})
		}
		touched, _ := json.Marshal(paths)
		sums, _ := json.Marshal(summaries)
		delivery.Touched, delivery.Summaries = string(touched), string(sums)
		s, err = store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec("INSERT INTO comment_deliveries(run_id,item_id,document,blob_id,body,source,landed_commit,touched,summaries) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id) DO NOTHING", delivery.RunID, delivery.ItemID, delivery.Document, delivery.BlobID, delivery.Body, delivery.Source, delivery.Landed, delivery.Touched, delivery.Summaries)
			return err
		})
		s.Close()
		if err != nil {
			return err
		}
	}
	return l.writeCommentDelivery(ctx, delivery)
}

func (l *Loop) writeCommentDelivery(ctx context.Context, d commentDelivery) error {
	if d.Source == "" {
		// A row from before the receipt columns came only from Vantage.
		d.Source = "vantage"
	}
	landed, err := l.git(ctx, l.cfg.Root, "cat-file", "blob", d.BlobID)
	if err != nil {
		return err
	}
	served, err := os.ReadFile(filepath.Join(l.cfg.Root, d.Document))
	if os.IsNotExist(err) || err == nil && !bytes.Equal(served, []byte(landed)) {
		l.reportf("loop: reply delivery waits on edited served document %s\n", d.Document)
		return nil
	}
	if err != nil {
		return err
	}
	// The inbox is Vantage's sink: a CLI batch is answered through the store receipt alone.
	if d.Source == "vantage" {
		if err = (vantage.ReviewAdapter{}).DeliverReplies(l.cfg.Root, d.ItemID, d.Body); err != nil {
			return err
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("UPDATE comment_deliveries SET written=1, delivered_at=? WHERE run_id=?", l.cfg.Now().UTC().Format(time.RFC3339), d.RunID); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE comment_runs SET delivered=1 WHERE run_id=?", d.RunID)
		return err
	})
}

func (l *Loop) flushCommentDeliveries(ctx context.Context) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var pending []commentDelivery
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_deliveries')").Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := r.Query("SELECT run_id,item_id,document,blob_id,body,source,landed_commit,touched,summaries FROM comment_deliveries WHERE written=0 ORDER BY run_id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d commentDelivery
			if err := rows.Scan(&d.RunID, &d.ItemID, &d.Document, &d.BlobID, &d.Body, &d.Source, &d.Landed, &d.Touched, &d.Summaries); err != nil {
				return err
			}
			pending = append(pending, d)
		}
		return rows.Err()
	})
	s.Close()
	if err != nil {
		return err
	}
	for _, d := range pending {
		if err = l.writeCommentDelivery(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) rejectCommentReplies(ctx context.Context, c Candidate, result *LoopResult) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var text string
		if err := tx.Reader().QueryRow("SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'", c.ItemID).Scan(&text); err != nil {
			return err
		}
		body, err := json.Marshal(map[string]any{"item_id": c.ItemID, "criterion_id": "c1", "criterion_hash": item.CriterionHash(text), "verdict": item.VerdictNotDone, "claim_class": "verification-only", "reason": c.RefusalDetail, "evidence": []string{filepath.Join(run.DurableDir(l.laneDirPath(c.LaneID), c.RunID), commentRepliesFile)}, "evaluated_head": c.HeadSHA, "actor_kind": item.ActorMechanical, "actor": "drain/comment-replies"})
		if err != nil {
			return err
		}
		_, err = item.RecordVerdict(ctx, tx, record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.VerdictRecordKind, ID: c.RunID + "-replies", Producer: record.Producer{System: record.System, Utility: Utility, Version: Version}, CreatedAt: l.cfg.Now(), Payload: body})
		return err
	})
	if err != nil {
		return err
	}
	return l.refuse(ctx, c, result, RefusalGate)
}

func (l *Loop) answerCommentWithoutCommit(ctx context.Context, c Candidate, result *LoopResult) error {
	status, err := l.git(ctx, c.Worktree, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		c.RefusalDetail = "answer without commit left uncommitted changes"
		return l.refuse(ctx, c, result, RefusalFence)
	}
	batch, replies, err := l.readCommentReplies(ctx, c)
	if err != nil {
		c.RefusalDetail = err.Error()
		return l.rejectCommentReplies(ctx, c, result)
	}
	out, detail, err := l.validateCommentSettlementCandidate(ctx, c, batch, replies)
	if err != nil {
		return err
	}
	if detail != "" {
		c.RefusalDetail = detail
		return l.refuse(ctx, c, result, RefusalFence)
	}
	if err := l.cfg.Steps.Verdict(ctx, c, VerdictPassed); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE comment_runs SET outcome='answered', mover=?, mover_target=? WHERE run_id=?", out.Mover, out.MoverTarget, c.RunID)
		return err
	})
	if err != nil {
		return err
	}
	if err := l.deliverCommentReplies(ctx, c); err != nil {
		return err
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, c.ItemID, "answered review comments without a revision", "drain", l.cfg.Now())
		return err
	}); err != nil {
		return err
	}
	l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, c.ItemID, "closed", "")
	if batch != nil {
		switch out.Outcome {
		case 1:
			if out.NeedsHelp != nil {
				if err := l.fileCommentNeedsHelp(ctx, c, batch.Document, out); err != nil {
					return err
				}
			}
		case 2:
			if err := l.settleCommentOutcome2(ctx, batch.Document, out); err != nil {
				return err
			}
			if err := l.fileCommentFollowups(ctx, c.ItemID, batch.Document, out); err != nil {
				return err
			}
		}
	}
	l.signalPassWake()
	return nil
}

func (l *Loop) validateCommentSettlementCandidate(ctx context.Context, c Candidate, batch *item.CommentBatch, replies []commentReply) (commentOutcome, string, error) {
	if batch == nil {
		var err error
		batch, replies, err = l.readCommentReplies(ctx, c)
		if err != nil || batch == nil {
			return commentOutcome{}, "", err
		}
	}
	summaries := make([]commentReplySummary, 0, len(replies))
	for _, r := range replies {
		summaries = append(summaries, commentReplySummary{ID: r.ID, Summary: r.Summary})
	}
	durable := run.DurableDir(l.laneDirPath(c.LaneID), c.RunID)
	rootDir := c.Worktree
	if rootDir == "" {
		rootDir = l.cfg.Root
	}
	return l.validateCommentSettlement(ctx, rootDir, batch.Document, c.HeadSHA, summaries, durable)
}

func (l *Loop) settleCommentLanding(ctx context.Context, c Candidate, trunkAfter string) error {
	if !item.IsCommentItem(c.ItemID) {
		return nil
	}
	batch, replies, err := l.readCommentReplies(ctx, c)
	if err != nil || batch == nil {
		return err
	}
	summaries := make([]commentReplySummary, 0, len(replies))
	for _, r := range replies {
		summaries = append(summaries, commentReplySummary{ID: r.ID, Summary: r.Summary})
	}
	durable := run.DurableDir(l.laneDirPath(c.LaneID), c.RunID)
	out, detail, err := l.validateCommentSettlement(ctx, l.cfg.Root, batch.Document, trunkAfter, summaries, durable)
	if err != nil {
		return err
	}
	if detail != "" {
		l.reportf("loop: comment settlement note for %s after landing: %s\n", c.ItemID, detail)
	}
	if out.Outcome == 0 {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("UPDATE comment_runs SET mover=?, mover_target=? WHERE run_id=?", out.Mover, out.MoverTarget, c.RunID)
		return err
	})
	_ = s.Close()
	if err != nil {
		return err
	}
	switch out.Outcome {
	case 1:
		if out.NeedsHelp != nil {
			return l.fileCommentNeedsHelp(ctx, c, batch.Document, out)
		}
	case 2:
		if err := l.settleCommentOutcome2(ctx, batch.Document, out); err != nil {
			return err
		}
		return l.fileCommentFollowups(ctx, c.ItemID, batch.Document, out)
	}
	return nil
}

func (l *Loop) fileCommentNeedsHelp(ctx context.Context, c Candidate, docPath string, out commentOutcome) error {
	if out.NeedsHelp == nil {
		return nil
	}
	spec := out.NeedsHelp
	designID := designItemIDForDoc(docPath)

	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()

	// Ensure item-design-<slug> exists before adding the blocked_by edge.
	var designExists bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id = ?)`, designID).Scan(&designExists)
	}); err != nil {
		return err
	}
	if !designExists {
		// Preload the document, companion plan and design index before the write transaction opens.
		in, skip, err := item.PreloadDesignLanding(ctx, l.cfg.Root, docPath, c.ItemID, l.cfg.QuestionsCmd)
		if err != nil {
			return err
		}
		if !skip {
			in.At = l.cfg.Now().UTC()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.SyncDesignLanding(ctx, tx, in)
				return err
			}); err != nil {
				return err
			}
		}
	}

	helpID := needsHelpItemID(docPath, spec.QuestionID, spec.Kind)
	seat := "build"
	if spec.Kind == "investigation" && len(spec.AllowedPaths) == 0 {
		seat = "scout"
	}
	paths := spec.AllowedPaths
	if paths == nil {
		paths = []string{}
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var existingID, existingState string
		err := tx.QueryRow(`
			SELECT h.help_item_id, COALESCE(i.state, '')
			FROM comment_needs_help h
			LEFT JOIN items i ON i.item_id = h.help_item_id
			WHERE h.document = ? AND UPPER(h.question_id) = UPPER(?) AND LOWER(h.kind) = LOWER(?)
			ORDER BY h.help_item_id LIMIT 1`,
			docPath, spec.QuestionID, spec.Kind,
		).Scan(&existingID, &existingState)
		switch {
		case err == nil && existingID != "" && existingState != "" && existingState != StateLanded && existingState != "closed" && existingState != StateResolvedElsewhere:
			helpID = existingID
		case err == nil && existingID != "" && (existingState == StateLanded || existingState == "closed" || existingState == StateResolvedElsewhere):
			// Reusing deterministic ID if previously finished is fine; if we need a fresh run, update it below or create new.
			helpID = existingID
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}

		var itemState string
		itemErr := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, helpID).Scan(&itemState)
		if errors.Is(itemErr, sql.ErrNoRows) {
			payload, mErr := json.Marshal(map[string]any{
				"item_id":       helpID,
				"title":         spec.Title,
				"state":         StateInQueue,
				"blocked_by":    []string{},
				"rank":          TrunkFixerRank,
				"allowed_paths": paths,
				"seat":          seat,
				"criteria": []map[string]string{{
					"criterion_id": "c1",
					"text":         spec.Prompt,
					"state":        "not-done",
				}},
			})
			if mErr != nil {
				return mErr
			}
			env := record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          item.RecordKind,
				ID:            "item-" + helpID,
				Producer:      record.Producer{System: record.System, Utility: Utility, Version: Version},
				CreatedAt:     l.cfg.Now().UTC(),
				Payload:       payload,
			}
			if _, fErr := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated); fErr != nil {
				return fErr
			}
		} else if itemErr != nil {
			return itemErr
		}

		if _, err := tx.Exec(`
			INSERT INTO comment_needs_help(help_item_id, design_item_id, document, question_id, kind, title, prompt, finding, status, created_run_id)
			VALUES(?, ?, ?, ?, ?, ?, ?, '', 'open', ?)
			ON CONFLICT(help_item_id) DO UPDATE SET
				design_item_id=excluded.design_item_id,
				document=excluded.document,
				question_id=excluded.question_id,
				kind=excluded.kind,
				title=excluded.title,
				prompt=excluded.prompt,
				status=CASE WHEN comment_needs_help.status='done' THEN 'done' ELSE 'open' END`,
			helpID, designID, docPath, spec.QuestionID, spec.Kind, spec.Title, spec.Prompt, c.RunID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO item_edges(item_id, blocked_by, kind) VALUES (?, ?, ?)`, designID, helpID, item.EdgeKindBlockedBy); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE comment_runs SET needs_help_item=? WHERE run_id=?`, helpID, c.RunID)
		return err
	}); err != nil {
		return err
	}
	l.signalPassWake()
	return nil
}

func (l *Loop) settleCommentOutcome2(ctx context.Context, docPath string, out commentOutcome) error {
	if !strings.EqualFold(out.PlanStage, "SKETCH") {
		return nil
	}
	prefix := "item-" + companionSlug(docPath) + "-"
	designID := designItemIDForDoc(docPath)
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	var closedIDs []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT item_id, state FROM items WHERE design_doc = ? AND item_id LIKE ? AND item_id != ?`, docPath, prefix+"%", designID)
		if err != nil {
			return err
		}
		var toClose []string
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				rows.Close()
				return err
			}
			// Only close unstarted pieces (in-queue or blocked); landed/finished or in-progress pieces stay untouched.
			if state == StateInQueue || state == StateBlocked {
				toClose = append(toClose, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, id := range toClose {
			if _, err := item.Close(ctx, tx, id, "superseded by comment re-plan", Utility, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		closedIDs = toClose
		return nil
	})
	if err == nil {
		for _, id := range closedIDs {
			l.runLifecycleHooks(context.WithoutCancel(ctx), LifecycleHookClose, id, "closed", "")
		}
	}
	return err
}

func (l *Loop) readRunReport(rec run.Record) string {
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" && ref.Ref != "" {
			if raw, err := os.ReadFile(ref.Ref); err == nil {
				if s := strings.TrimSpace(string(raw)); s != "" {
					return s
				}
			}
		}
	}
	if rec.RunID != "" && rec.LaneID != "" && l.cfg.Root != "" {
		reportPath := filepath.Join(run.DurableDir(l.laneDirPath(rec.LaneID), rec.RunID), "report.md")
		if raw, err := os.ReadFile(reportPath); err == nil {
			if s := strings.TrimSpace(string(raw)); s != "" {
				return s
			}
		}
	}
	return ""
}

func (l *Loop) persistScoutSlice(itemID, runID, baseSHA, report string) {
	if !l.cfg.ContextDAG || l.cfg.Root == "" || strings.TrimSpace(itemID) == "" || strings.TrimSpace(report) == "" {
		return
	}
	slice := contextdag.ExtractScoutSlice(itemID, runID, baseSHA, report)
	_, _ = contextdag.SaveScoutSlice(contextdag.NewStore(l.cfg.Root), slice)
}

func (l *Loop) completeNeedsHelpItem(ctx context.Context, helpItemID string, rec run.Record) (string, error) {
	if l.cfg.Store == "" || helpItemID == "" {
		return "", nil
	}
	finding := l.readRunReport(rec)
	if finding == "" {
		finding = "completed prerequisite item " + helpItemID
	}

	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var designID string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_needs_help')`).Scan(&exists); err != nil || !exists {
			return err
		}
		err = tx.QueryRow(`SELECT design_item_id FROM comment_needs_help WHERE help_item_id = ? AND status = 'open'`, helpItemID).Scan(&designID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE comment_needs_help SET status='done', finding=? WHERE help_item_id=?`, finding, helpItemID); err != nil {
			return err
		}
		var designState string
		if err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, designID).Scan(&designState); err == nil && designState == StateBlocked {
			wait, _, wErr := item.ReadWaitingOn(tx.Reader(), designID)
			if wErr != nil {
				return wErr
			}
			if wait != nil && wait.Source == item.DesignAuditWaitSource {
				if _, err := item.SetStateWithReceipt(ctx, tx, designID, StateInQueue, l.cfg.Now().UTC(), item.MoveReceipt{
					By:     Utility,
					Reason: "needs_help prerequisite completed",
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if designID != "" {
		l.signalPassWake()
	}
	return designID, nil
}

func (l *Loop) consumeNeedsHelpItems(ctx context.Context, designItemID string) error {
	if l.cfg.Store == "" || designItemID == "" {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_needs_help')`).Scan(&exists); err != nil || !exists {
			return err
		}
		_, err := tx.Exec(`UPDATE comment_needs_help SET status='consumed' WHERE design_item_id=? AND status='done'`, designItemID)
		return err
	})
}

func (l *Loop) settleReadOnlyScout(ctx context.Context, c Candidate, rec run.Record) error {
	if l.cfg.Steps != nil {
		if err := l.cfg.Steps.Verdict(ctx, c, VerdictPassed); err != nil {
			return err
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := refuseTerminalItem(tx.Reader(), c.ItemID, StateResolvedElsewhere); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, c.ItemID, StateResolvedElsewhere, l.cfg.Now().UTC(), item.MoveReceipt{
			By:          Utility,
			Reason:      "investigation complete",
			ResolvesVia: "commit:" + c.HeadSHA,
		})
		return err
	})
	_ = s.Close()
	if err != nil {
		return err
	}
	designID, err := l.completeNeedsHelpItem(ctx, c.ItemID, rec)
	if err != nil {
		return err
	}
	if report := l.readRunReport(rec); report != "" {
		anchorSHA := c.BaseSHA
		if anchorSHA == "" {
			anchorSHA = c.HeadSHA
		}
		l.persistScoutSlice(c.ItemID, c.RunID, anchorSHA, report)
		if designID != "" {
			l.persistScoutSlice(designID, c.RunID, anchorSHA, report)
		}
	}
	l.signalPassWake()
	return nil
}

func (s *LaneStager) needsHelpFindings(ctx context.Context, designItemID string) (string, error) {
	if s.Store == "" || designItemID == "" {
		return "", nil
	}
	st, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return "", err
	}
	defer st.Close()
	var sections []string
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='comment_needs_help')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`
			SELECT help_item_id, kind, question_id, title, finding
			FROM comment_needs_help
			WHERE design_item_id = ? AND status = 'done'
			ORDER BY help_item_id`, designItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var helpID, kind, qid, title, finding string
			if err := rows.Scan(&helpID, &kind, &qid, &title, &finding); err != nil {
				return err
			}
			sections = append(sections, fmt.Sprintf("### %s (%s for %s: %s)\n\n%s", helpID, kind, qid, title, finding))
		}
		return rows.Err()
	})
	if err != nil || len(sections) == 0 {
		return "", err
	}
	return "## Completed prerequisite findings (needs_help)\n\n" + strings.Join(sections, "\n\n"), nil
}

var errCommentInFlightHeld = errors.New("landing held while an owner review comment on the design is unsettled")

// commentDocState reads, for one design document, whether a comment batch is still open and
// the comment texts of its batches (latest batch last).
func (l *Loop) commentDocState(ctx context.Context, doc string) (active, any bool, comments []string, err error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, false, nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, e := r.Query(`SELECT item_id, state FROM items WHERE design_doc = ? ORDER BY item_id`, doc)
		if e != nil {
			return e
		}
		type row struct{ id, state string }
		var found []row
		for rows.Next() {
			var x row
			if e = rows.Scan(&x.id, &x.state); e != nil {
				rows.Close()
				return e
			}
			if item.IsCommentItem(x.id) {
				found = append(found, x)
			}
		}
		rows.Close()
		for _, x := range found {
			any = true
			if x.state != StateLanded && x.state != "closed" && x.state != StateResolvedElsewhere {
				active = true
			}
			batch, e := item.ReadCommentBatch(r, x.id)
			if e != nil {
				return e
			}
			if batch != nil {
				for _, c := range batch.Comments {
					comments = append(comments, c.Comment)
				}
			}
		}
		return nil
	})
	return active, any, comments, err
}

func (l *Loop) itemDesignDoc(ctx context.Context, id string) (string, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer s.Close()
	var doc sql.NullString
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT design_doc FROM items WHERE item_id = ?`, id).Scan(&doc)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return doc.String, err
}

// gateAgainstDesignComment applies the OQ-DT1 ruling to a piece candidate at the gate: it
// waits (no refusal, no wasted work) while a comment batch on its design is open, lands when
// the settled comments left the plan current, and is sent back with the comments when they
// demoted the plan. A landed commit is never touched.
func (l *Loop) gateAgainstDesignComment(ctx context.Context, c Candidate, result *LoopResult) (bool, error) {
	if item.IsCommentItem(c.ItemID) || l.cfg.Store == "" {
		return false, nil
	}
	doc, err := l.itemDesignDoc(ctx, c.ItemID)
	if err != nil || doc == "" || !designsettle.IsPieceID(doc, c.ItemID) {
		return false, err
	}
	active, anyBatch, comments, err := l.commentDocState(ctx, doc)
	if err != nil || !anyBatch {
		return false, err
	}
	stage := ""
	if !active {
		stage = designsettle.PlanStageAtRef(ctx, l.cfg.Root, doc, l.trunkRef(), l.git)
	}
	switch designsettle.LandingVerdict(active, stage) {
	case designsettle.LandingHold:
		l.reportf("loop: %s held from landing while owner comments on %s are unsettled\n", c.ItemID, doc)
		return true, errCommentInFlightHeld
	case designsettle.LandingRework:
		c.RefusalDetail = designsettle.ReworkDetail(doc, stage, comments)
		return true, l.refuse(ctx, c, result, RefusalFence)
	}
	return false, nil
}

// forwardCommentsToRunningPieces writes all open batches' comments for the batch's design
// into the scratch directory of every running piece of that design, so the worker can fold
// them in place.
func (l *Loop) forwardCommentsToRunningPieces(ctx context.Context, batchID string) error {
	batch, err := l.commentBatch(ctx, batchID)
	if err != nil || batch == nil {
		return err
	}
	return l.forwardCommentsForDoc(ctx, batch.Document)
}

// forwardOpenCommentsToRunningPieces forwards comments from every unsettled comment batch
// to any currently running companion pieces of its design.
func (l *Loop) forwardOpenCommentsToRunningPieces(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var docs []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, e := r.Query(`SELECT DISTINCT i.design_doc FROM runs r JOIN items i ON i.item_id = r.item_id
			WHERE i.design_doc != '' AND r.state = 'running'`)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var doc string
			if e = rows.Scan(&doc); e != nil {
				return e
			}
			docs = append(docs, doc)
		}
		return rows.Err()
	})
	_ = s.Close()
	if err != nil || len(docs) == 0 {
		return err
	}
	for _, doc := range docs {
		if err := l.forwardCommentsForDoc(ctx, doc); err != nil {
			return err
		}
	}
	return nil
}

func (l *Loop) forwardCommentsForDoc(ctx context.Context, doc string) error {
	if l.cfg.Store == "" || doc == "" {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	type target struct{ lane, run string }
	var targets []target
	var texts []string
	if err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, e := r.Query(`SELECT r.lane_id, r.run_id, i.item_id FROM runs r JOIN items i ON i.item_id = r.item_id
			WHERE i.design_doc = ? AND r.state = 'running'`, doc)
		if e != nil {
			return e
		}
		for rows.Next() {
			var t target
			var id string
			if e = rows.Scan(&t.lane, &t.run, &id); e != nil {
				rows.Close()
				return e
			}
			if designsettle.IsPieceID(doc, id) {
				targets = append(targets, t)
			}
		}
		if e = rows.Err(); e != nil {
			rows.Close()
			return e
		}
		rows.Close()
		if len(targets) == 0 {
			return nil
		}
		cRows, e := r.Query(`SELECT item_id, state FROM items WHERE design_doc = ? ORDER BY item_id`, doc)
		if e != nil {
			return e
		}
		var openIDs []string
		for cRows.Next() {
			var id, state string
			if e = cRows.Scan(&id, &state); e != nil {
				cRows.Close()
				return e
			}
			if item.IsCommentItem(id) && state != StateLanded && state != "closed" && state != StateResolvedElsewhere {
				openIDs = append(openIDs, id)
			}
		}
		if e = cRows.Err(); e != nil {
			cRows.Close()
			return e
		}
		cRows.Close()
		for _, id := range openIDs {
			batch, e := item.ReadCommentBatch(r, id)
			if e != nil {
				return e
			}
			if batch != nil {
				for _, c := range batch.Comments {
					texts = append(texts, c.Comment)
				}
			}
		}
		return nil
	}); err != nil || len(targets) == 0 || len(texts) == 0 {
		return err
	}
	note := []byte(designsettle.ForwardNote(doc, texts))
	for _, t := range targets {
		dir := run.DurableDir(l.laneDirPath(t.lane), t.run)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		path := filepath.Join(dir, designsettle.OwnerCommentsFile)
		if prev, rErr := os.ReadFile(path); rErr == nil && string(prev) == string(note) {
			continue
		}
		if err := os.WriteFile(path, note, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// fileCommentFollowups files one follow-up item per landed piece of the design when a
// settled comment changed a requirement. Landed commits stay on main.
func (l *Loop) fileCommentFollowups(ctx context.Context, batchID, docPath string, out commentOutcome) error {
	if out.Outcome != 2 || !designsettle.RequirementChanged(out.PlanStage) {
		return nil
	}
	batch, err := l.commentBatch(ctx, batchID)
	if err != nil {
		return err
	}
	var texts []string
	if batch != nil {
		for _, c := range batch.Comments {
			texts = append(texts, c.Comment)
		}
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT item_id FROM items WHERE design_doc = ? AND state = ?`, docPath, StateLanded)
		if err != nil {
			return err
		}
		var landed []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if designsettle.IsPieceID(docPath, id) {
				landed = append(landed, id)
			}
		}
		rows.Close()
		for _, piece := range landed {
			id := designsettle.FollowupItemID(docPath, piece, batchID)
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, id).Scan(&n); err != nil || n > 0 {
				if err != nil {
					return err
				}
				continue
			}
			payload, err := json.Marshal(map[string]any{
				"item_id":    id,
				"title":      "Follow up " + piece + " after owner comments on " + docPath,
				"state":      StateInQueue,
				"seat":       "build",
				"design_doc": docPath,
				"criteria": []map[string]string{{
					"criterion_id": "c1",
					"text":         "Bring the already-landed work of " + piece + " in line with the owner's review comments on " + docPath + " and its re-planned tasks, as a new change on top of the current trunk: " + strings.Join(texts, " | "),
					"state":        "not-done",
				}},
			})
			if err != nil {
				return err
			}
			env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.RecordKind, ID: id,
				Producer:  record.Producer{System: record.System, Utility: Utility, Version: Version},
				CreatedAt: l.cfg.Now().UTC(), Payload: payload}
			if _, err := item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		l.signalPassWake()
	}
	return err
}
