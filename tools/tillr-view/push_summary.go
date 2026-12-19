package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func trunkBranchFor(root string) string {
	if root == "" {
		return settings.DefaultTrunkBranch
	}
	s, err := settings.Read(root)
	if err != nil {
		return settings.DefaultTrunkBranch
	}
	return s.TrunkBranch()
}

// pushSummary combines the latest push outcome with current ref counts. Green measures
// proven work and main measures total work, regardless of what the push attempted.
// Unreadable counts are null, not zero.
type pushSummary struct {
	What                  string `json:"what"`
	Remote                string `json:"remote,omitempty"`
	Ref                   string `json:"ref,omitempty"`
	PublishedSHA          string `json:"published_sha,omitempty"`
	UnpublishedGreenCount *int   `json:"unpublished_green_count"`
	UnpublishedMainCount  *int   `json:"unpublished_main_count"`
	StateKind             string `json:"state_kind,omitempty"`
	Detail                string `json:"detail,omitempty"`
	Mover                 string `json:"mover,omitempty"`
	Since                 string `json:"since,omitempty"`
}

func readPushSummary(ctx context.Context, r *store.Reader, root string) *pushSummary {
	return fillPushSummaryGit(ctx, root, readPushSummaryStore(r))
}

// readPushSummaryStore reads the latest push event from SQLite without spawning git.
func readPushSummaryStore(r *store.Reader) *pushSummary {
	out := &pushSummary{What: "none"}
	var payload, tip string
	var ts int64
	if err := r.QueryRow(`SELECT payload, COALESCE(object_id,''), ts FROM events
 WHERE kind = 'drain.post-landing-action' AND json_extract(payload,'$.action') = 'push' ORDER BY seq DESC LIMIT 1`).Scan(&payload, &tip, &ts); err != nil {
		return out
	}
	ev, err := parsePushEvent(payload, tip, ts)
	if err != nil {
		return out
	}
	out.What = ev.What
	if out.What == "" {
		out.What = "tip"
	}
	out.Remote, out.Ref = ev.Remote, strings.TrimPrefix(ev.Ref, "refs/heads/")
	if ev.Kind != "" && ev.Kind != "push-ok" && ev.Kind != "remote-sync-cleared" {
		out.StateKind, out.Detail, out.Since = ev.Kind, firstLine(ev.Detail), ev.since()
		_, out.Mover, _, _ = ev.pushRow()
	}
	return out
}

// fillPushSummaryGit enriches a store-read pushSummary with git ref counts outside ReadTx.
// The current [push] configuration is projected first, so status reports the configured
// mode even when a prior push event recorded a different one.
func fillPushSummaryGit(ctx context.Context, root string, stored *pushSummary) *pushSummary {
	if stored == nil {
		stored = &pushSummary{What: "none"}
	}
	cp := *stored
	projectConfiguredPush(root, &cp)
	if root != "" && cp.Remote != "" && cp.Ref != "" {
		cp.PublishedSHA = pushRefCommit(ctx, root, "refs/tillr/published/"+cp.Remote+"/"+cp.Ref)
		cp.UnpublishedGreenCount = commitsAhead(ctx, root, cp.PublishedSHA, "refs/tillr/green")
		cp.UnpublishedMainCount = commitsAhead(ctx, root, cp.PublishedSHA, "refs/heads/"+trunkBranchFor(root))
	}
	return &cp
}

// projectConfiguredPush sets What from <root>/.tillr.toml, the current configuration, and
// lets a configured remote and ref replace the event's. The event keeps only the last push
// outcome (state kind, detail, mover, since). Without a settings file the stored values
// stand, and an unreadable settings file leaves them unchanged too.
func projectConfiguredPush(root string, cp *pushSummary) {
	if root == "" || !hasSettingsFile(root) {
		return
	}
	s, err := settings.Read(root)
	if err != nil {
		return
	}
	cp.What = s.Push.What
	if s.Push.Remote != "" {
		cp.Remote = s.Push.Remote
	}
	if s.Push.Ref != "" {
		cp.Ref = s.Push.Ref
	}
}

// hasSettingsFile reports whether <root>/.tillr.toml or <root>/.tillr/local.toml exists.
// settings.Read returns defaults for a checkout with neither, which must not override a stored event.
func hasSettingsFile(root string) bool {
	for _, p := range []string{filepath.Join(root, ".tillr.toml"), filepath.Join(root, ".tillr", "local.toml")} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func pushRefCommit(ctx context.Context, root, ref string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func commitsAhead(ctx context.Context, root, published, ref string) *int {
	if published == "" {
		return nil
	}
	tip := pushRefCommit(ctx, root, ref)
	if tip == "" {
		return nil
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-list", "--count", published+".."+tip).Output()
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return nil
	}
	return &n
}

func pushCountLabel(count *int) string {
	if count == nil {
		return "unknown"
	}
	return strconv.Itoa(*count)
}

func (p *pushSummary) text() string {
	if p == nil || p.What == "none" {
		return ""
	}
	kind := p.StateKind
	if kind == "push-ok" || kind == "remote-sync-cleared" {
		kind = ""
	}
	green, main := p.UnpublishedGreenCount, p.UnpublishedMainCount
	if kind == "" && (green == nil || *green == 0) && (main == nil || *main == 0) {
		return ""
	}
	line := "push: " + pushCountLabel(green) + " proven of " + pushCountLabel(main) + " total commit(s) unpublished"
	if p.Remote != "" && p.Ref != "" {
		line += " to " + p.Remote + "/" + p.Ref
	}
	if kind != "" {
		line += " — " + kind
		if p.Mover != "" {
			line += "; waits on " + p.Mover
		}
		if p.Since != "" {
			line += " since " + p.Since
		}
	}
	return line
}

// pushRefDeps names the files the summary's git reads depend on, as they are now, so the
// summary can be shared until a ref moves: packed-refs and the three refs it resolves
// (the published ref, refs/tillr/green and the main branch), each of which git stores
// either as a loose file or in packed-refs. ok is false when the checkout's git directory
// is not a plain directory (a linked worktree or a bare layout), where the refs cannot be
// watched cheaply and the summary is read fresh instead.
func pushRefDeps(root string, summary *pushSummary) (deps []fileDep, ok bool) {
	if summary == nil || root == "" {
		return nil, true
	}
	// The configured mode and remote/ref come from the settings file, so it is a dependency too.
	settingsPath := filepath.Join(root, ".tillr.toml")
	if fi, err := os.Stat(settingsPath); err == nil {
		deps = append(deps, depOf(settingsPath, fi))
	} else {
		deps = append(deps, fileDep{path: settingsPath})
	}
	if summary.What == "none" || summary.Remote == "" || summary.Ref == "" {
		// No git read happened, so the summary depends on the settings file and the store alone.
		return deps, true
	}
	gitDir := filepath.Join(root, ".git")
	info, err := os.Stat(gitDir)
	if err != nil || !info.IsDir() {
		return nil, false
	}
	for _, p := range []string{
		filepath.Join(gitDir, "packed-refs"),
		filepath.Join(gitDir, "refs", "tillr", "published", summary.Remote, filepath.FromSlash(summary.Ref)),
		filepath.Join(gitDir, "refs", "tillr", "green"),
		filepath.Join(gitDir, "refs", "heads", filepath.FromSlash(trunkBranchFor(root))),
	} {
		if fi, err := os.Stat(p); err == nil {
			deps = append(deps, depOf(p, fi))
		} else {
			deps = append(deps, fileDep{path: p})
		}
	}
	return deps, true
}
