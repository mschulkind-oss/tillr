package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const mainRef = "refs/heads/main"

// checkMarksRepo makes main with four commits after a base: c1 touches tools/a,
// c2 touches docs, c3 touches tools/a. refs/tillr/green points at the base.
func checkMarksRepo(t *testing.T, now time.Time) (root string, commits []string) {
	t.Helper()
	root = t.TempDir()
	git := func(at time.Time, args ...string) string { return fixtureGit(t, root, "", at, args...) }
	git(now, "init", "--quiet", "-b", "main")
	write := func(rel string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel+now.String()+time.Now().String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, rel := range []string{"README.md", "tools/a/x.txt", "docs/y.md", "tools/a/z.txt"} {
		write(rel)
		git(now, "add", ".")
		git(now.Add(time.Duration(i-10)*time.Minute), "commit", "--quiet", "-m", rel)
		commits = append(commits, git(now, "rev-parse", "HEAD"))
	}
	git(now, "update-ref", "refs/tillr/green", commits[0])
	return root, commits
}

func writeWatermarks(t *testing.T, root, body string) {
	t.Helper()
	dir := filepath.Join(root, ".git", "tillr-gate")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "check-watermarks.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const checkLagRule = `[[rule]]
id = "trunk-proof-lag"
scope = "core"
severity = "warning"
[rule.reads]
projections = ["git_refs:refs/heads/main,refs/tillr/green", "check_watermarks:refs/heads/main"]
[rule.when]
pattern = "lag_behind"
group_by = "global"
leader = "refs/heads/main"
follower = "refs/tillr/green"
threshold_commits = 1
[rule.guidance]
summary = "lag {{count}}: {{lagging_checks}}"
check = ["look"]
do = ["fix"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`

const checkAdvisoryRule = `[[rule]]
id = "trunk-check-red-cap-advisory"
scope = "core"
severity = "warning"
thresholds = { red_minutes = 30, overlapping_landings = 5 }
[rule.reads]
projections = ["check_watermarks:refs/heads/main"]
[rule.when]
group_by = "check_id"
pattern = "predicate_match"
match = 'check.status == "red" and (check.red_minutes > threshold.red_minutes or check.overlapping_landings >= threshold.overlapping_landings)'
[rule.guidance]
summary = "{{check.id}} is {{check.status}} for {{check.red_minutes}}m over {{check.overlapping_landings}} landings (fixer {{check.fixer_item}})"
check = ["look at {{subject}}"]
do = ["decide"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`

func checkMarksJSON(now time.Time, commits []string) string {
	ago := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	return `{"version":1,"checks":{
"go-a":{"check_id":"go-a","status":"red","red_since_commit":"` + commits[0] + `","red_since_at":"` + ago(45*time.Minute) + `","effective_reads":["tools/a"],"fixer_item":"fixer-main-abc"},
"go-b":{"check_id":"go-b","status":"green","green_commit":"` + commits[0] + `","effective_reads":["tools/b"]},
"go-w":{"check_id":"go-w","status":"red","red_since_commit":"` + commits[0] + `","red_since_at":"` + ago(10*time.Minute) + `","effective_reads":["."]}}}`
}

func TestParseCheckWatermarksCanonicalTrunkVerdict(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	root, commits := checkMarksRepo(t, now)
	cache := &gitCache{}
	parse := func(body, tip string) (checkWatermarksFact, error) {
		t.Helper()
		writeWatermarks(t, root, body)
		return cache.parseCheckWatermarks(context.Background(), root, filepath.Join(root, ".git", "tillr-gate", checkWatermarksFile), tip, nil, nil)
	}
	base := `{"version":1,"checks":{},"trunk":%s}`
	green, err := parse(fmt.Sprintf(base, `{"tip_sha":"`+commits[3]+`","green_sha":"`+commits[3]+`","green":true}`), commits[3])
	if err != nil {
		t.Fatal(err)
	}
	if mark, _ := green.mark("trunk"); mark.status != "green" {
		t.Fatalf("current tip verdict = %q, want green", mark.status)
	}
	redSince := now.Add(-42 * time.Minute).Format(time.RFC3339)
	red, err := parse(fmt.Sprintf(base, `{"tip_sha":"`+commits[3]+`","green_sha":"`+commits[0]+`","green":false,"red_since_at":"`+redSince+`"}`), commits[3])
	if err != nil {
		t.Fatal(err)
	}
	if mark, _ := red.mark("trunk"); mark.status != "red" || mark.redMinutes(now) != 42 {
		t.Fatalf("current tip red verdict = %+v, want red for 42m", mark)
	}
	moved, err := parse(fmt.Sprintf(base, `{"tip_sha":"`+commits[0]+`","green_sha":"`+commits[0]+`","green":true}`), commits[3])
	if err != nil {
		t.Fatal(err)
	}
	if mark, _ := moved.mark("trunk"); mark.status != "unproved" {
		t.Fatalf("moved-tip verdict = %q, want unproved", mark.status)
	}
	missing, err := parse(`{"version":1,"checks":{}}`, commits[3])
	if err != nil {
		t.Fatal(err)
	}
	if mark, _ := missing.mark("trunk"); mark.status != "unproved" {
		t.Fatalf("missing trunk record verdict = %q, want unproved", mark.status)
	}
	if _, err := parse(`{"version":1,"checks":[`, commits[3]); err == nil {
		t.Fatal("corrupt watermark file parsed successfully")
	}
}

func TestCheckWatermarksLaggingChecksPlaceholder(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	root, commits := checkMarksRepo(t, now)
	writeWatermarks(t, root, checkMarksJSON(now, commits))
	e := Evaluator{Store: watchStore(t), Root: root, Rules: watchRules(t, checkLagRule), Clock: func() time.Time { return now }}
	results, err := e.EvaluateRules(ctx)
	if err != nil || len(results) != 1 || results[0].Diagnostic() != "" {
		t.Fatalf("results %+v: %v", results, err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices %v: %v", notices, err)
	}
	want := "lag 3: go-a (status red, red 45m, 2 overlapping landings); go-w (status red, red 10m, 3 overlapping landings)"
	if got := notices[0].Bundle.Guidance.Summary; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestCheckWatermarksAbsentFileIsEmptyAndLagStaysClean(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	root, _ := checkMarksRepo(t, now)
	e := Evaluator{Store: watchStore(t), Root: root, Rules: watchRules(t, checkLagRule+"\n"+strings.Replace(checkAdvisoryRule, "trunk-check-red-cap-advisory", "adv", 1)), Clock: func() time.Time { return now }}
	results, err := e.EvaluateRules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Diagnostic() != "" {
			t.Fatalf("absent ledger must not be a fault: %+v", r)
		}
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || !strings.HasSuffix(notices[0].Bundle.Guidance.Summary, ": none") {
		t.Fatalf("want one lag notice with lagging_checks none, got %v: %v", notices, err)
	}
}

func TestCheckWatermarksCorruptFileIsUnreadable(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	root, _ := checkMarksRepo(t, now)
	writeWatermarks(t, root, `{"checks": [`)
	e := Evaluator{Store: watchStore(t), Root: root, Rules: watchRules(t, checkLagRule), Clock: func() time.Time { return now }}
	results, err := e.EvaluateRules(ctx)
	if err != nil || len(results) != 1 || !strings.HasPrefix(results[0].Unreadable, "check_watermarks:") {
		t.Fatalf("want unreadable check_watermarks, got %+v: %v", results, err)
	}
	if notices, _ := e.Pending(ctx, "foreground"); len(notices) != 0 {
		t.Fatalf("a corrupt ledger must not claim anything: %v", notices)
	}
}

func TestCheckWatermarksPerCheckAdvisoryFiresOnRedMinutesOrLandings(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	root, commits := checkMarksRepo(t, now)
	writeWatermarks(t, root, checkMarksJSON(now, commits))
	e := Evaluator{Store: watchStore(t), Root: root, Rules: watchRules(t, checkAdvisoryRule), Clock: func() time.Time { return now }}
	if results, err := e.EvaluateRules(ctx); err != nil || len(results) != 1 || results[0].Diagnostic() != "" {
		t.Fatalf("results %+v: %v", results, err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("want only go-a (45m > 30m); go-w has 10m and 3 landings, go-b is green: %v: %v", notices, err)
	}
	b := notices[0].Bundle
	if b.Subject != "go-a" || b.Guidance.Summary != "go-a is red for 45m over 2 landings (fixer fixer-main-abc)" || b.Guidance.Check[0] != "look at go-a" {
		t.Fatalf("bundle %+v", b)
	}

	// Five overlapping landings fire without enough minutes, and an empty fixer renders "none".
	rule := strings.Replace(checkAdvisoryRule, "overlapping_landings = 5", "overlapping_landings = 3", 1)
	e2 := Evaluator{Store: watchStore(t), Root: root, Rules: watchRules(t, rule), Clock: func() time.Time { return now }}
	if _, err := e2.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e2.Pending(ctx, "foreground")
	if err != nil || len(notices) != 2 {
		t.Fatalf("want go-a and go-w: %v: %v", notices, err)
	}
	for _, n := range notices {
		if n.Bundle.Subject == "go-w" && n.Bundle.Guidance.Summary != "go-w is red for 10m over 3 landings (fixer none)" {
			t.Fatalf("go-w summary %q", n.Bundle.Guidance.Summary)
		}
	}
}

func TestLintCheckWatermarksRules(t *testing.T) {
	root := t.TempDir()
	writeLintFile(t, root, "config/tillr/watch/checks.toml", checkLagRule+"\n"+strings.Replace(checkAdvisoryRule, "auto-item", "escalate", 1))
	findings, err := Lint(context.Background(), LintOptions{Root: root})
	if err != nil || len(findings) != 0 {
		t.Fatalf("valid check_watermarks rules: %v: %v", findings, err)
	}
	bad := t.TempDir()
	writeLintFile(t, bad, "config/tillr/watch/bad.toml", strings.NewReplacer(`group_by = "check_id"`, `group_by = "item_id"`, "{{check.id}}", "{{check.nope}}").Replace(checkAdvisoryRule))
	findings, err = Lint(context.Background(), LintOptions{Root: bad})
	if err != nil || len(findings) == 0 {
		t.Fatalf("want findings for check.* under group_by item_id: %v: %v", findings, err)
	}
	badLag := t.TempDir()
	writeLintFile(t, badLag, "config/tillr/watch/badlag.toml", strings.Replace(checkLagRule, `, "check_watermarks:refs/heads/main"`, "", 1))
	findings, err = Lint(context.Background(), LintOptions{Root: badLag})
	if err != nil || len(findings) == 0 || !strings.Contains(findings[0].Detail, "lagging_checks") {
		t.Fatalf("want lagging_checks refused without the projection: %v: %v", findings, err)
	}
}

func TestCheckWatermarksOverlappingLandingsCountOnlyStoreLandings(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	root, commits := checkMarksRepo(t, now)
	writeWatermarks(t, root, checkMarksJSON(now, commits))
	s := watchStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, result TEXT NOT NULL, trunk_after TEXT NOT NULL)`); err != nil {
			return err
		}
		// c1 (tools/a) landed through tillr, c3 (tools/a) was pushed directly, c2 (docs) landed.
		for i, c := range []string{commits[1], commits[2]} {
			if _, err := tx.Exec(`INSERT INTO landings VALUES (?, 'landed', ?)`, "l"+strconv.Itoa(i), c); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e := Evaluator{Store: s, Root: root, Rules: watchRules(t, checkAdvisoryRule), Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || !strings.Contains(notices[0].Bundle.Guidance.Summary, "over 1 landings") {
		t.Fatalf("go-a must count only the landed tools/a commit: %v: %v", notices, err)
	}
}
