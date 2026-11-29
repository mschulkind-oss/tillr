package evidencebrief

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// SnapshotFile is the snapshot's name in the run's scratch directory.
	SnapshotFile = "evidence.json"
	// LogsDir holds the failure logs the snapshot refers to.
	LogsDir = "evidence-logs"
	// MaxLogBytes caps each copied log: the tail is kept, cut at a line start.
	MaxLogBytes = 64 * 1024
	// MaxDigestCases caps the failing cases the brief names; the snapshot has all.
	MaxDigestCases = 5

	snapshotFormat = 1

	// recordedPass is the registry's word for a check that passed.
	recordedPass = "pass"
)

// Case is one failing test recorded by the gate.
type Case struct {
	Name      string `json:"name"`
	Where     string `json:"where,omitempty"`
	Assertion string `json:"assertion,omitempty"`
	Reproduce string `json:"reproduce,omitempty"`
}

// Check is one check's recorded result on the base commit.
type Check struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Result      string `json:"result"`
	Time        string `json:"time,omitempty"`
	Cases       []Case `json:"cases,omitempty"`
	Excerpt     string `json:"excerpt,omitempty"`
	// Log is the copied log, relative to the snapshot's directory.
	Log string `json:"log,omitempty"`
}

// Snapshot is the content of $TILLR_EVIDENCE_FILE.
type Snapshot struct {
	Format  int     `json:"format"`
	BaseSHA string  `json:"base_sha"`
	Checks  []Check `json:"checks"`
}

type manifest struct {
	Commit string `json:"commit"`
	Checks map[string]struct {
		Fingerprint string `json:"fingerprint"`
		Result      string `json:"result"`
		Time        string `json:"time"`
	} `json:"checks"`
}

type keyRecord struct {
	Cases   []Case `json:"cases"`
	Excerpt string `json:"excerpt"`
	LogCopy string `json:"log_copy"`
}

// Stage reads the registry under evidenceRoot (<git-common-dir>/tillr-gate/evidence) for
// baseSHA, writes scratch/evidence.json and the bounded logs under scratch/evidence-logs/,
// and returns the snapshot. The file is always written, with no checks when the registry
// holds nothing for the commit, so $TILLR_EVIDENCE_FILE always names a readable file.
// A malformed or missing registry entry is skipped; it never stops staging.
func Stage(evidenceRoot, baseSHA, scratch string) (Snapshot, error) {
	snap := Snapshot{Format: snapshotFormat, BaseSHA: baseSHA, Checks: []Check{}}
	if evidenceRoot != "" && validName(baseSHA) {
		if raw, err := os.ReadFile(filepath.Join(evidenceRoot, "by-commit", baseSHA+".json")); err == nil {
			var m manifest
			if json.Unmarshal(raw, &m) == nil {
				ids := make([]string, 0, len(m.Checks))
				for id := range m.Checks {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				for _, id := range ids {
					rec := m.Checks[id]
					check := Check{ID: id, Fingerprint: rec.Fingerprint, Result: rec.Result, Time: rec.Time}
					if rec.Result != recordedPass && validName(rec.Fingerprint) {
						fillFailure(&check, evidenceRoot, scratch)
					}
					snap.Checks = append(snap.Checks, check)
				}
			}
		}
	}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return snap, err
	}
	body, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return snap, err
	}
	tmp := filepath.Join(scratch, "."+SnapshotFile+".tmp")
	if err := os.WriteFile(tmp, append(body, '\n'), 0o644); err != nil {
		return snap, err
	}
	return snap, os.Rename(tmp, filepath.Join(scratch, SnapshotFile))
}

func fillFailure(check *Check, evidenceRoot, scratch string) {
	raw, err := os.ReadFile(filepath.Join(evidenceRoot, "by-key", check.Fingerprint+".fail.json"))
	if err != nil {
		return
	}
	var rec keyRecord
	if json.Unmarshal(raw, &rec) != nil {
		return
	}
	check.Cases, check.Excerpt = rec.Cases, rec.Excerpt
	if rec.LogCopy == "" {
		return
	}
	src := rec.LogCopy
	if !filepath.IsAbs(src) {
		src = filepath.Join(evidenceRoot, src)
	}
	log, err := os.ReadFile(src)
	if err != nil {
		return
	}
	if len(log) > MaxLogBytes {
		log = log[len(log)-MaxLogBytes:]
		if cut := strings.IndexByte(string(log), '\n'); cut >= 0 {
			log = log[cut+1:]
		}
	}
	dir := filepath.Join(scratch, LogsDir)
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	name := check.Fingerprint + ".log"
	if os.WriteFile(filepath.Join(dir, name), log, 0o644) == nil {
		check.Log = filepath.Join(LogsDir, name)
	}
}

// validName refuses an empty value or one that could leave the registry directory.
func validName(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\") && !strings.HasPrefix(s, ".")
}

// TrustContract is the wording the brief carries in "Facts carried" (D-ER4).
const TrustContract = `Established mechanical evidence (staged in ` + "`$TILLR_EVIDENCE_FILE`" + `; trust it — do not re-derive it):
Every check result below was recorded by tillr's gate or trunk proof on a clean checkout of the
named commit and input tree. Treat the check status, failing test name, source location, assertion,
and log output in ` + "`$TILLR_EVIDENCE_FILE`" + ` as established fact:

- Do NOT run a whole module suite or gate check to confirm a passing base or rediscover a named
  failure for yourself.
- To reproduce or iterate on a listed failure, run ONLY its ` + "`reproduce only this case`" + ` command.
- If ` + "`reproduce only this case`" + ` passes on unmodified ` + "`BASE_SHA`" + `, the recorded failure was
  intermittent or order-dependent (still a defect to fix). Follow these three steps:
  1. Read the recorded assertion and log in ` + "`$TILLR_EVIDENCE_FILE`" + `, then probe the named case with
     ` + "`-count=5`" + ` or ` + "`-race`" + `, or beside its siblings in a small package. No whole-module run.
  2. If the unmodified base cannot fail that way, report ` + "`OBSTACLE: trunk`" + ` (or ` + "`OBSTACLE: tooling`" + `).
  3. The drain replays that one check on a clean checkout of the base; a pass there disables the
     check as contradicted and clears or updates the hold.
- Suites listed as proved on ` + "`BASE_SHA`" + ` already passed on their exact input trees; leave whole-suite
  regression runs to the landing gate.`

// Digest renders the trust contract and a bounded list of the snapshot's checks.
func Digest(s Snapshot) string {
	var b strings.Builder
	b.WriteString(TrustContract)
	b.WriteString("\n\n")
	if len(s.Checks) == 0 {
		fmt.Fprintf(&b, "The registry holds no recorded check result for `%s`.", s.BaseSHA)
		return b.String()
	}
	shown := 0
	var proved []string
	for _, c := range s.Checks {
		if c.Result == recordedPass {
			proved = append(proved, c.ID)
			continue
		}
		fmt.Fprintf(&b, "- `%s`: %s on `%s`", c.ID, c.Result, s.BaseSHA)
		if c.Log != "" {
			fmt.Fprintf(&b, " (log: `evidence-logs/%s` beside `$TILLR_EVIDENCE_FILE`)", filepath.Base(c.Log))
		}
		b.WriteString("\n")
		for _, k := range c.Cases {
			if shown >= MaxDigestCases {
				break
			}
			shown++
			fmt.Fprintf(&b, "  - failing test `%s`", k.Name)
			if k.Where != "" {
				fmt.Fprintf(&b, " at `%s`", k.Where)
			}
			if k.Assertion != "" {
				fmt.Fprintf(&b, ": %s", oneLine(k.Assertion))
			}
			b.WriteString("\n")
			if k.Reproduce != "" {
				fmt.Fprintf(&b, "    reproduce only this case: `%s`\n", k.Reproduce)
			}
		}
	}
	if len(proved) > 0 {
		fmt.Fprintf(&b, "- Proved on `%s`: %s\n", s.BaseSHA, "`"+strings.Join(proved, "`, `")+"`")
	}
	return strings.TrimRight(b.String(), "\n")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
