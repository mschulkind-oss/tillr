package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	endingCapabilityFile          = "ending-capability"
	endingCapabilityMigrationKind = "drain.ending-capability-migrated"
)

var errEndingCapabilityMissing = errors.New("ending capability file is missing")

func stagedEndingCapability(dir string) (string, error) {
	path := filepath.Join(dir, endingCapabilityFile)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", fmt.Errorf("%w: %s", errEndingCapabilityMissing, path)
	}
	if err != nil {
		return "", Externalf("reading %s: %v", path, err)
	}
	switch capability := strings.TrimSpace(string(raw)); capability {
	case run.EndingFooter, run.EndingCallSuspends:
		return capability, nil
	default:
		return "", Externalf("invalid staged ending capability %q in %s", capability, path)
	}
}

// migratePrePinningEndingCapabilities writes footer once to any run or lane directory
// staged before ending-capability pinning, recording the migration in the store so
// stagedEndingCapability never needs an implicit default.
func (l *Loop) migratePrePinningEndingCapabilities(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()

	var already int
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT 1 FROM events WHERE kind = ? LIMIT 1`, endingCapabilityMigrationKind).Scan(&already)
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	var candidates []string
	addIfStaged := func(dir string) {
		for _, marker := range []string{BriefFile, SessionIDFile} {
			if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
				candidates = append(candidates, dir)
				return
			}
		}
	}
	for _, root := range []string{LoopDir(l.cfg.Root), l.cfg.LaneRoot} {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			addIfStaged(dir)
			nodesDir := filepath.Join(dir, "nodes")
			if nodeEntries, nErr := os.ReadDir(nodesDir); nErr == nil {
				for _, nodeEntry := range nodeEntries {
					if nodeEntry.IsDir() {
						addIfStaged(filepath.Join(nodesDir, nodeEntry.Name()))
					}
				}
			}
		}
	}

	var migrated []string
	for _, dir := range candidates {
		capPath := filepath.Join(dir, endingCapabilityFile)
		if _, err := os.Stat(capPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.WriteFile(capPath, []byte(run.EndingFooter+"\n"), 0644); err != nil {
			return err
		}
		migrated = append(migrated, capPath)
	}

	body, err := json.Marshal(struct {
		Migrated []string `json:"migrated,omitempty"`
	}{Migrated: migrated})
	if err != nil {
		return err
	}
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		var seen int
		err := tx.QueryRow(`SELECT 1 FROM events WHERE kind = ? LIMIT 1`, endingCapabilityMigrationKind).Scan(&seen)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       endingCapabilityMigrationKind,
			ObjectType: "drain",
			Payload:    body,
			At:         l.cfg.Now().UTC(),
		})
		return err
	})
}

const callEndingRequired = `This run ends with one
tool call, and a message without it is not an ending: you will be asked to continue.`

const finishing = `## Finishing

You are running unattended. Nobody reads a message from you. ` + callEndingRequired + `

Call ` + "`" + `land` + "`" + ` with no arguments when your change is committed on this branch and its verification has run.

The commit at the head of this branch when you call is what you offer. Uncommitted work
is not offered, and the call returns at once, naming the paths, if there is any.

The call does not return while your change is checked and landed. If it lands and holds,
you will never see a result: this session ends there, and that is success. If a result
arrives, it is one of these, and none is counted against the item:

  refused        a check said no. The result names the check and carries its output.
  conflict       your commit does not apply to the trunk. The result names the paths
                 and the trunk commit. Reconcile by merge or rebase, your choice.
  reverted       your change landed, the full suite then failed on a check tied to it,
                 and it was taken back out. The result carries that check's output.
  design-answer  the design seat changed the item on this branch. Continue from there.

Every result states the branch head. Check it before you change anything. Fix what the
result names, commit, and call ` + "`" + `land` + "`" + ` again.

If a fact you cannot change stops you, call ` + "`" + `obstacle` + "`" + ` instead, with ` + "`" + `kind` + "`" + ` and its required fields.
`

func callEndingBrief(body string) (string, error) {
	prefix, report, ok := strings.Cut(body, "\n## Report shape\n")
	_, obstacle, table := strings.Cut(report, "The only other ending is an **obstacle**:")
	obstacle, _, end := strings.Cut(obstacle, "\nYour final message ")
	if !ok || !table || !end {
		return "", Externalf("the brief template needs Report shape and its obstacle table to render Finishing")
	}
	prefix = strings.Replace(prefix, `Your
first message without a tool call ends the run, so keep
working with tools until the goal in **Report shape** is met or one of the obstacles it
names holds.`, "See **Finishing** for how to end this run.", 1)
	prefix = strings.ReplaceAll(prefix, "**Report shape**", "**Finishing**")
	return prefix + "\n" + finishing + "\nThe only other ending is an **obstacle**:" + obstacle + "\nCall `obstacle` with `kind` and that kind's fields in lowercase (`criteria`, `evidence`, `decisions`, `paths`, `checks`, `base`, `command`, `tried`, `missing`, `question`) instead of writing a `RESULT: blocked` footer.\n", nil
}

const noChangeMarkerLine = "A reproduced no-change finding may finish with no_change."

const noChangeFinishingNote = `If your reproductions establish that nothing in the repository needs changing, leave the
worktree clean at the staged base and call ` + "`" + `no_change` + "`" + ` with ` + "`" + `cause` + "`" + `, ` + "`" + `evidence` + "`" + `, and
` + "`" + `why_no_change` + "`" + ` instead of ` + "`" + `land` + "`" + ` or ` + "`" + `obstacle` + "`" + `.
`

func addNoChangeToFinishing(ending string) string {
	if strings.Contains(ending, noChangeMarkerLine) {
		return ending
	}
	return ending + "\n" + noChangeMarkerLine + "\n" + noChangeFinishingNote
}
