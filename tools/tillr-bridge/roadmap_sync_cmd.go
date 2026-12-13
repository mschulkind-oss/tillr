package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/roadmapsync"
)

func runRoadmapSync(args []string, stdout, stderr io.Writer, _ func(string) (string, bool)) int {
	fs := flag.NewFlagSet("roadmap-sync", flag.ContinueOnError)
	fs.SetOutput(stderr)

	repoDir := fs.String("repo", ".", "path to git repository")
	remote := fs.String("remote", "origin", "git remote name")
	branch := fs.String("branch", "main", "target branch")
	roadmapPath := fs.String("roadmap", "", "repo-relative path to roadmap markdown file")
	heading := fs.String("heading", "", "target Markdown heading line (e.g. \"## Next\")")
	worktreeDir := fs.String("worktree", "", "isolated worktree directory (e.g. under $YOLO_DURABLE_DIR)")
	checkCmd := fs.String("check-cmd", "", "optional shell check command run in isolated worktree")
	maxRetries := fs.Int("max-rebase-retries", roadmapsync.DefaultMaxRebaseRetries, "max rebase retries on push race")
	authorName := fs.String("author-name", "", "optional git commit author name override")
	authorEmail := fs.String("author-email", "", "optional git commit author email override")
	commitMsg := fs.String("commit-message", "docs(roadmap): sync origin items", "commit message")
	entriesFile := fs.String("entries-file", "", "JSON array file of entries (or - for stdin)")
	ref := fs.String("ref", "", "optional ref applied to --title entries")
	notes := fs.String("notes", "", "optional notes applied to --title entries")
	var titles stringSliceFlag
	fs.Var(&titles, "title", "roadmap entry title to insert (repeatable)")

	if err := fs.Parse(args); err != nil {
		return contract.ExitUsage
	}
	if *roadmapPath == "" || strings.TrimSpace(*heading) == "" || *worktreeDir == "" {
		fmt.Fprintln(stderr, "tillr-bridge roadmap-sync: --roadmap, --heading, and --worktree are required")
		return contract.ExitUsage
	}

	var entries []roadmapsync.Entry
	if *entriesFile != "" {
		var raw []byte
		var err error
		if *entriesFile == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(*entriesFile)
		}
		if err != nil {
			fmt.Fprintf(stderr, "tillr-bridge roadmap-sync: read entries: %v\n", err)
			return contract.ExitExternal
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			fmt.Fprintf(stderr, "tillr-bridge roadmap-sync: decode entries JSON: %v\n", err)
			return contract.ExitUsage
		}
	}
	for _, t := range titles {
		entries = append(entries, roadmapsync.Entry{
			Title: t,
			Ref:   *ref,
			Notes: *notes,
		})
	}
	if len(entries) == 0 {
		fmt.Fprintln(stderr, "tillr-bridge roadmap-sync: at least one --title or --entries-file entry is required")
		return contract.ExitUsage
	}

	var checkArgs []string
	if strings.TrimSpace(*checkCmd) != "" {
		checkArgs = []string{"sh", "-c", *checkCmd}
	}

	runner, err := roadmapsync.NewRunner(roadmapsync.Config{
		RepoDir:          *repoDir,
		Remote:           *remote,
		Branch:           *branch,
		RoadmapPath:      *roadmapPath,
		TargetHeading:    *heading,
		WorktreeDir:      *worktreeDir,
		CheckCmd:         checkArgs,
		MaxRebaseRetries: *maxRetries,
		AuthorName:       *authorName,
		AuthorEmail:      *authorEmail,
		CommitMessage:    *commitMsg,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge roadmap-sync: %v\n", err)
		return contract.ExitUsage
	}

	res, err := runner.SyncOnce(context.Background(), entries)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge roadmap-sync: %v\n", err)
		return contract.ExitExternal
	}
	b, err := json.Marshal(res)
	if err != nil {
		fmt.Fprintf(stderr, "tillr-bridge roadmap-sync: marshal result: %v\n", err)
		return contract.ExitInternal
	}
	fmt.Fprintln(stdout, string(b))
	return contract.ExitOK
}
