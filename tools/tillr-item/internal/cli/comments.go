package cli

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/storepath"
	"github.com/mschulkind-oss/tillr/vantage"
)

func commentsFace(args []string) int {
	if len(args) == 0 || args[0] != "take" {
		return fail(item.Usagef("comments needs take: run tillr item comments take --help"))
	}
	fs := newFlagSet("comments take")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "the repository root")
	repo := fs.String("repo", "", "the Vantage repository name (default: root directory's name)")
	doc := fs.String("doc", "", "the repository-relative document")
	vantage := fs.String("vantage", "", "the Vantage HTTP server URL")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	older := fs.Bool("older", false, "include pending comments predating the first intake")
	if err := parseFlagsOptionalStore(fs, args[1:]); err != nil {
		return fail(err)
	}
	config, err := settings.Read(*root)
	if err != nil {
		return fail(item.Usagef("%v", err))
	}
	if c := config.Comments; c != nil {
		if *vantage == "" {
			*vantage = c.VantageURL
		}
		if *repo == "" {
			*repo = c.Repo
		}
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if *doc == "" || *vantage == "" {
		return fail(item.Usagef("comments take needs --doc and --vantage (or comments.vantage_url in .tillr.toml)"))
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(item.Usagef("--now: %v", err))
		}
	}
	if *repo == "" {
		abs, err := filepath.Abs(*root)
		if err != nil {
			return fail(err)
		}
		*repo = filepath.Base(abs)
	}
	ctx := context.Background()
	comments, err := item.ReadReview(ctx, *vantage, *repo, *doc)
	if err != nil {
		return fail(err)
	}
	pending := false
	for _, c := range comments {
		if item.PendingReview(c) {
			pending = true
		}
	}
	if !pending {
		return 0
	}
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	var id string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var e error
		selected := comments
		if c := config.Comments; c != nil {
			if _, e = tx.Exec("INSERT INTO comment_intake(id,first_intake) VALUES(1,?) ON CONFLICT(id) DO NOTHING", at.Format(time.RFC3339Nano)); e != nil {
				return e
			}
			var stamp string
			if e = tx.QueryRow("SELECT first_intake FROM comment_intake WHERE id=1").Scan(&stamp); e != nil {
				return e
			}
			first, e := time.Parse(time.RFC3339Nano, stamp)
			if e != nil {
				return e
			}
			selected, _ = item.QuietComments(comments, first, at, time.Duration(c.QuietSeconds)*time.Second, *older)
		}
		id, e = item.TakeComments(ctx, tx, *root, *doc, selected, at)
		if e == nil && id != "" && *older {
			_, e = tx.Exec("UPDATE comment_intake_documents SET older=0 WHERE document=?", *doc)
		}
		return e
	})
	if err != nil {
		return fail(err)
	}
	if id != "" {
		fmt.Println(id)
	}
	return 0
}

type commentBatchEntry struct {
	Doc      string `json:"doc"`
	Question string `json:"question,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
	Body     string `json:"body"`
}

type commentShowOutput struct {
	ItemID       string                           `json:"item_id"`
	Document     string                           `json:"document"`
	Source       string                           `json:"source,omitempty"`
	State        string                           `json:"state"`
	Title        string                           `json:"title,omitempty"`
	Comments     []item.ReviewComment             `json:"comments"`
	Delivered    bool                             `json:"delivered"`
	LandedCommit string                           `json:"landed_commit,omitempty"`
	DeliveredAt  string                           `json:"delivered_at,omitempty"`
	TouchedPaths []string                         `json:"touched_paths,omitempty"`
	Summaries    []itemmeta.CommentReceiptSummary `json:"summaries,omitempty"`
	Link         string                           `json:"link,omitempty"`
	hasReceipt   bool
	Replies      []json.RawMessage `json:"replies,omitempty"`
}

func commentFace(args []string) int {
	if len(args) > 0 && args[0] == "show" {
		return commentShowFace(args[1:])
	}
	fs := newFlagSet("comment")
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "the repository root")
	doc := fs.String("doc", "", "the repository-relative document")
	question := fs.String("question", "", "optional open question ID (e.g. OQ-1)")
	anchor := fs.String("anchor", "", "optional quoted anchor text in the document")
	body := fs.String("body", "", "the comment or ruling body")
	batch := fs.String("batch", "", "NDJSON file path or - for stdin with {doc, question?, anchor?, body} lines")
	wait := fs.Bool("wait", false, "wait for settlement/delivery and print the reply summary")
	timeout := fs.Duration("timeout", 5*time.Minute, "wait timeout when --wait is set")
	now := fs.String("now", "", "the injected clock, RFC 3339")
	if err := parseFlagsOptionalStore(fs, args); err != nil {
		return fail(err)
	}
	if fs.NArg() != 0 {
		return fail(item.Usagef("comment takes flags or `show <item-id>`; unexpected arguments"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(item.Usagef("--now: %v", err))
		}
	}

	var entries []commentBatchEntry
	if *batch != "" {
		if *doc != "" || *question != "" || *anchor != "" || *body != "" {
			return fail(item.Usagef("--batch cannot be combined with --doc, --question, --anchor, or --body"))
		}
		var data []byte
		var err error
		if *batch == "-" {
			data, err = io.ReadAll(io.LimitReader(os.Stdin, 8<<20))
		} else {
			data, err = os.ReadFile(*batch)
		}
		if err != nil {
			return fail(item.Usagef("reading --batch: %v", err))
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 4096), 8<<20)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var e commentBatchEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				return fail(item.Usagef("--batch line %d: %v", lineNo, err))
			}
			if strings.TrimSpace(e.Doc) == "" || strings.TrimSpace(e.Body) == "" {
				return fail(item.Usagef("--batch line %d: doc and body are required", lineNo))
			}
			entries = append(entries, e)
		}
		if err := scanner.Err(); err != nil {
			return fail(item.Usagef("reading --batch: %v", err))
		}
		if len(entries) == 0 {
			return fail(item.Usagef("--batch contained no entries"))
		}
	} else {
		if strings.TrimSpace(*doc) == "" || strings.TrimSpace(*body) == "" {
			return fail(item.Usagef("comment needs --doc and --body (or --batch <file-or-stdin>)"))
		}
		entries = []commentBatchEntry{{
			Doc:      *doc,
			Question: *question,
			Anchor:   *anchor,
			Body:     *body,
		}}
	}

	var docOrder []string
	byDoc := map[string][]item.ReviewComment{}
	for idx, e := range entries {
		d := filepath.ToSlash(filepath.Clean(strings.TrimSpace(e.Doc)))
		if _, ok := byDoc[d]; !ok {
			docOrder = append(docOrder, d)
		}
		rc := item.ReviewComment{
			ID:            fmt.Sprintf("cli-%d-%d", at.UnixNano(), idx+1),
			Comment:       e.Body,
			CreatedAt:     float64(at.UnixNano()) / 1e9,
			QuestionID:    strings.TrimSpace(e.Question),
			SelectedText:  e.Anchor,
			CapturedBlock: e.Anchor,
			Reactions:     []json.RawMessage{},
		}
		byDoc[d] = append(byDoc[d], rc)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()

	var createdIDs []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, d := range docOrder {
			id, e := item.TakeCommentsWithSource(ctx, tx, *root, d, "cli", byDoc[d], at)
			if e != nil {
				return e
			}
			if id != "" {
				createdIDs = append(createdIDs, id)
			}
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	if !*wait {
		for _, id := range createdIDs {
			fmt.Println(id)
		}
		return 0
	}
	if len(createdIDs) == 0 {
		return 0
	}

	deadline := time.Now().Add(*timeout)
	outputs := make([]commentShowOutput, 0, len(createdIDs))
	for {
		outputs = outputs[:0]
		allDone := true
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			for _, id := range createdIDs {
				out, e := readCommentShowOutput(r, id)
				if e != nil {
					return e
				}
				out.Link = commentLink(*root, out.Document)
				outputs = append(outputs, out)
				if !out.Delivered && !closedWithoutReceipt(out) {
					allDone = false
				}
			}
			return nil
		})
		if err != nil {
			return fail(err)
		}
		if allDone {
			break
		}
		if *timeout > 0 && time.Now().After(deadline) {
			return fail(item.Internalf("timed out waiting for comment items %s", strings.Join(createdIDs, ", ")))
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, out := range outputs {
		raw, err := json.Marshal(out)
		if err != nil {
			return fail(err)
		}
		fmt.Println(string(raw))
	}
	return 0
}

// closedWithoutReceipt is the one case --wait stops without a receipt: an item the queue
// closed with no delivery row, which no later pass will write. A landed or answered item
// keeps waiting, because its receipt follows the save barrier.
func closedWithoutReceipt(out commentShowOutput) bool {
	return !out.Delivered && out.LandedCommit == "" && !out.hasReceipt && (out.State == "closed" || out.State == "resolved-elsewhere")
}

func commentShowFace(args []string) int {
	fs := newFlagSet("comment show")
	path := fs.String("store", "", "the store to read")
	root := fs.String("root", ".", "the repository root")
	itemID := fs.String("item", "", "the comment item id")
	var positionalID string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positionalID = args[0]
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printHelp(fs)
			return 0
		}
		return fail(item.Usagef("%v", err))
	}
	if err := storepath.Default(fs); err != nil {
		return fail(item.Usagef("%v", err))
	}
	id := *itemID
	if id == "" {
		id = positionalID
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fail(item.Usagef("comment show takes at most one positional <item-id>"))
	}
	if id == "" {
		return fail(item.Usagef("comment show needs --item <id> or <item-id>"))
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, *path)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()

	var out commentShowOutput
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		out, e = readCommentShowOutput(r, id)
		out.Link = commentLink(*root, out.Document)
		return e
	})
	if err != nil {
		return fail(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return fail(err)
	}
	fmt.Println(string(raw))
	return 0
}

// commentLink is the Observatory link for doc when a base URL is configured, else empty.
func commentLink(root, doc string) string {
	config, err := settings.Read(root)
	if err != nil || config.Comments == nil {
		return ""
	}
	return vantage.ReviewAdapter{BaseURL: config.Comments.VantageURL}.QuestionLink(doc, "")
}

func readCommentShowOutput(r *store.Reader, id string) (commentShowOutput, error) {
	batch, err := item.ReadCommentBatch(r, id)
	if err != nil {
		return commentShowOutput{}, err
	}
	if batch == nil {
		return commentShowOutput{}, item.Usagef("comment batch not found for %s", id)
	}
	out := commentShowOutput{
		ItemID:   batch.ItemID,
		Document: batch.Document,
		Source:   batch.Source,
		Comments: batch.Comments,
	}
	if err := r.QueryRow("SELECT state, title FROM items WHERE item_id=?", id).Scan(&out.State, &out.Title); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return commentShowOutput{}, err
	}
	receipt, err := itemmeta.ReadCommentReceipt(r, id)
	if err != nil {
		return commentShowOutput{}, err
	}
	if receipt != nil {
		out.hasReceipt = true
		out.Delivered = receipt.Delivered
		out.LandedCommit = receipt.LandedCommit
		out.DeliveredAt = receipt.DeliveredAt
		out.TouchedPaths = receipt.Touched
		out.Summaries = receipt.Summaries
		if out.Source == "" {
			out.Source = receipt.Source
		}
		for _, sum := range receipt.Summaries {
			raw, err := json.Marshal(sum)
			if err != nil {
				return commentShowOutput{}, err
			}
			out.Replies = append(out.Replies, raw)
		}
	}
	return out, nil
}
