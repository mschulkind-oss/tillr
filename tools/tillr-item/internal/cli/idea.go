package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func ideaFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("idea")
	fs.Usage = func() {
		out := fs.Output()
		fmt.Fprintf(out, "Usage: tillr-item idea --store <db> (--to first|last | --before <item> | --after <item>) [--root <repo>] [flags] < words\n\n")
		fmt.Fprintf(out, "Reads one idea from standard input and saves it as an item in the queue.\n")
		fmt.Fprintf(out, "Saving needs the repository's .tillr.toml to carry an [intake] table; without it\n")
		fmt.Fprintf(out, "the words are kept at <store dir>/intake/<id>.txt and the save refuses intake-not-configured:\n\n")
		fmt.Fprintf(out, "  [intake]\n  dir = \"docs/ideas\"\n  paths = [\"docs/design/\", \"docs/tillr/roadmap.md\"]\n\n")
		fmt.Fprintf(out, "Imported roadmap items are configured separately under [sync] roadmaps; see sync --help.\n\n")
		fmt.Fprintf(out, "Happy path for rich foreground context (a design handoff, not a build plan):\n")
		fmt.Fprintf(out, "  Hand off everything gathered in the foreground: settled owner rulings and hard constraints,\n")
		fmt.Fprintf(out, "  gap analysis, live measurements, rejected options, and open questions, with settled rulings\n")
		fmt.Fprintf(out, "  kept separate from open questions. Do not short-circuit to stage: DECIDED build tasks.\n")
		fmt.Fprintf(out, "  Two routes, both for the design seat (the design, review, and plan seats each build on them):\n")
		fmt.Fprintf(out, "    - this idea (tillr item idea), when [intake] is configured;\n")
		fmt.Fprintf(out, "    - a design doc with status: draft and stage: DESIGN, or docs/brainstorming/<topic>-seed.md,\n")
		fmt.Fprintf(out, "      linked from your repository's roadmap.\n\n")
		fmt.Fprintf(out, "Keep the idea queue short: save an idea only when no open item already says it,\n")
		fmt.Fprintf(out, "and place it with --to first or --before for work that should run next.\n\n")
		fs.PrintDefaults()
	}
	path := fs.String("store", "", "the store to write")
	root := fs.String("root", ".", "repository containing .tillr.toml")
	to := fs.String("to", "", "first or last")
	before := fs.String("before", "", "place before this item")
	after := fs.String("after", "", "place after this item")
	by := fs.String("by", "owner", "actor saving the idea")
	via := fs.String("via", "cli", "face saving the idea")
	now := fs.String("now", "", "injected RFC 3339 clock")
	var externalRefs []string
	fs.Func("external-ref", "an external ticket <bridge>:<id> to link the idea to as an inbound link; repeat for each", func(ref string) error {
		externalRefs = append(externalRefs, ref)
		return nil
	})
	var topics []string
	fs.Func("topic", "a topic tag stored with the idea; repeat for each", func(t string) error {
		topics = append(topics, t)
		return nil
	})
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	dest := item.Destination{To: *to, Before: *before, After: *after}
	if *path == "" || !dest.Valid() {
		return record.Envelope{}, fail(item.Usagef("idea needs --store and exactly one of --to first|last, --before <item>, --after <item>; words come from standard input"))
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("invalid --now: %v", err))
		}
	}
	refs, err := item.ParseExternalRefs(externalRefs)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	topics, err = item.NormalizeTopics(topics)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	words, err := io.ReadAll(io.LimitReader(os.Stdin, item.MaxIdeaWords+1))
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	hash, err := item.IdeaHash(words)
	if err != nil {
		return rejectionOrFailure(err, at)
	}
	config, err := settings.Read(*root)
	if err != nil {
		return record.Envelope{}, fail(item.Usagef("%v", err))
	}
	denyList, err := item.ReadDenyList(*root)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	abs, err := filepath.Abs(*path)
	if err != nil {
		return record.Envelope{}, fail(err)
	}
	intakeDir := filepath.Join(filepath.Dir(abs), "intake")
	ctx := context.Background()
	// Do not create a store implicitly. An open or lock-acquisition refusal writes
	// nothing. After acquisition, a failed store write preserves and names the words.
	preserveFailure := func(err error) (record.Envelope, int) {
		file, saveErr := item.PreserveUnassignedIdea(intakeDir, hash, words)
		if saveErr != nil {
			return rejectionOrFailure(item.Rejectionf("intake-store-failed", "", "could not preserve words at %s: %v; store error: %v", file, saveErr, err), at)
		}
		return rejectionOrFailure(item.Rejectionf("intake-store-failed", "", "words saved at %s; item was not saved: %v", file, err), at)
	}
	if _, err := os.Stat(abs); err != nil {
		return record.Envelope{}, fail(openFailure(err))
	}
	s, err := store.Open(ctx, abs, true)
	if err != nil {
		if store.IsBusy(err) {
			return rejectionOrFailure(item.Rejectionf("store-busy", "", "the store's writer lock did not become available; no idea was saved"), at)
		}
		return record.Envelope{}, fail(openFailure(err))
	}
	defer s.Close()
	intakeCfg := config.Intake
	if len(config.Sync.Roadmaps) > 0 {
		if intakeCfg.Dir == "" {
			intakeCfg.Dir = "docs/ideas"
		}
		if len(intakeCfg.Paths) == 0 {
			seen := map[string]bool{"docs/design/": true}
			intakeCfg.Paths = []string{"docs/design/"}
			for _, r := range config.Sync.Roadmaps {
				if r != "" && !seen[r] {
					seen[r] = true
					intakeCfg.Paths = append(intakeCfg.Paths, r)
				}
			}
		}
	}
	var result record.Envelope
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		result, err = item.IdeaWithDenyList(ctx, tx, words, hash, intakeDir, intakeCfg, denyList, dest, at, *by, *via)
		if err != nil {
			return err
		}
		itemID, err := item.ItemIDOf(result)
		if err != nil {
			return err
		}
		if err := item.LinkExternalRefs(tx, itemID, refs, at); err != nil {
			return err
		}
		if len(topics) == 0 {
			return nil
		}
		return item.RecordIdeaTopics(ctx, tx, hash, topics)
	})
	if err != nil {
		if store.IsBusy(err) {
			return rejectionOrFailure(item.Rejectionf("store-busy", "", "the store's writer lock did not become available; no idea was saved"), at)
		}
		if _, ok := item.RejectionOf(err); ok {
			return rejectionOrFailure(err, at)
		}
		return preserveFailure(err)
	}
	return result, record.ExitOK
}
