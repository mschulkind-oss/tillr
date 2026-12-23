//go:build linux

package heavyrun

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeProcEntry writes one fake /proc/<pid> directory. A nil stat leaves the entry without
// a stat file; a stat, cwd, or fd value that is a directory or regular file is unreadable
// as a link or as a file, which is the failure each channel test needs.
func fakeProcEntry(t *testing.T, procDir, pid, stat string) string {
	t.Helper()
	base := filepath.Join(procDir, pid)
	if err := os.MkdirAll(filepath.Join(base, "fd"), 0755); err != nil {
		t.Fatal(err)
	}
	if stat != "" {
		if err := os.WriteFile(filepath.Join(base, "stat"), []byte(stat), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

// Unrelated process in group 1 with a stat readable, and no channels: the baseline.
const fakeUnrelatedStat = "4242 (x) S 1 1 1 0"

func TestCheckoutHoldersRetainsProofProcessWithUnreadableStat(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	base := fakeProcEntry(t, procDir, "4242", "")
	// A directory where stat should be is unreadable, not absent: the process may still hold the proof.
	if err := os.Remove(filepath.Join(base, "stat")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "stat"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "environ"), []byte("PATH=/bin\x00"+HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker)+"\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want the owned process 4242 despite an unreadable stat", holders)
	}
}

func TestCheckoutHoldersUnreadableCwdDoesNotMaskOwnerToken(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	base := fakeProcEntry(t, procDir, "4242", fakeUnrelatedStat)
	// cwd is a regular file: reading it as a link fails with a non-vanished error.
	if err := os.WriteFile(filepath.Join(base, "cwd"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "environ"), []byte(HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker)+"\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its owner token despite an unreadable cwd", holders)
	}
}

func TestCheckoutHoldersUnreadableLinksDoNotMaskOpenDescriptor(t *testing.T) {
	procDir := t.TempDir()
	checkout := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: checkout}
	file := filepath.Join(checkout, "held")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	base := fakeProcEntry(t, procDir, "4242", fakeUnrelatedStat)
	// cwd, root, and exe are unreadable as links; fd/3 still names a checkout file.
	for _, name := range []string{"cwd", "root", "exe"} {
		if err := os.WriteFile(filepath.Join(base, name), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(file, filepath.Join(base, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its open checkout descriptor", holders)
	}
}

func TestCheckoutHoldersUnreadableStatDoesNotMaskCwd(t *testing.T) {
	procDir := t.TempDir()
	checkout := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: checkout}
	base := fakeProcEntry(t, procDir, "4242", "")
	if err := os.Mkdir(filepath.Join(base, "stat"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, filepath.Join(base, "cwd")); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its cwd despite an unreadable stat", holders)
	}
}

func TestCheckoutHoldersIgnoresZombieProofProcess(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	base := fakeProcEntry(t, procDir, "4242", "4242 (x) Z 1 2147483646 2147483646 0")
	if err := os.WriteFile(filepath.Join(base, "environ"), []byte(HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker)+"\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 0 {
		t.Fatalf("holders=%v, want none: a zombie has already exited", holders)
	}
}

// Top-level process enumeration that fails must fail closed, never report no holders.
func TestCheckoutHoldersFailsClosedWhenProcessTableUnreadable(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "proc")
	if err := os.WriteFile(notADir, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := checkoutHoldersIn(notADir, HeavyCleanupMarker{PID: 2147483646, StartTicks: "1", Checkout: t.TempDir()}); err == nil {
		t.Fatal("unreadable process table reported as an empty holder set")
	}
}

// A dead supervisor's guard is retained, not reconciled, while the process table cannot
// be inspected; once it can be, the guard and checkout are reconciled without an operator.
func TestHeavyCleanupRetainedWhenProcessTableUnreadable(t *testing.T) {
	root, _ := heavyRepo(t)
	guard, checkout := deadSupervisorGuard(t, root, HeavyCleanupGuard+".procfs")
	dir := filepath.Dir(guard)

	saved := heavyProcRoot
	t.Cleanup(func() { heavyProcRoot = saved })
	heavyProcRoot = filepath.Join(t.TempDir(), "not-a-proc-table")
	if err := os.WriteFile(heavyProcRoot, nil, 0644); err != nil {
		t.Fatal(err)
	}

	msg, recovered, err := RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "cannot attribute") || len(recovered) != 0 {
		t.Fatalf("msg=%q recovered=%v, want the guard held while attribution is impossible", msg, recovered)
	}
	if _, err := os.Stat(guard); err != nil {
		t.Fatalf("guard removed without attributing processes: %v", err)
	}
	if _, err := os.Stat(checkout); err != nil {
		t.Fatalf("checkout removed without attributing processes: %v", err)
	}

	heavyProcRoot = saved
	if _, recovered, err := RecoverHeavyCleanupGuardsDetailed(context.Background(), root, dir, nil); err != nil || len(recovered) != 1 {
		t.Fatalf("recovered=%v err=%v, want the guard reconciled once the table is readable", recovered, err)
	}
	if _, err := os.Stat(guard); !os.IsNotExist(err) {
		t.Fatalf("guard not reconciled after the table became readable: %v", err)
	}
}

// A still-visible /proc/<pid> with no stat file (ENOENT) is attributed by its owner token.
func TestCheckoutHoldersMissingStatStillVisibleAttributedByOwnerToken(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	base := fakeProcEntry(t, procDir, "4242", "")
	if err := os.WriteFile(filepath.Join(base, "environ"), []byte(HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker)+"\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its owner token despite a missing stat", holders)
	}
}

// A still-visible /proc/<pid> with no stat file (ENOENT) is attributed by its cwd.
func TestCheckoutHoldersMissingStatStillVisibleAttributedByCwd(t *testing.T) {
	procDir := t.TempDir()
	checkout := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: checkout}
	base := fakeProcEntry(t, procDir, "4242", "")
	if err := os.Symlink(checkout, filepath.Join(base, "cwd")); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its cwd despite a missing stat", holders)
	}
}

// A still-visible /proc/<pid> with no stat file (ENOENT) is attributed by an open checkout fd.
func TestCheckoutHoldersMissingStatStillVisibleAttributedByOpenFd(t *testing.T) {
	procDir := t.TempDir()
	checkout := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: checkout}
	file := filepath.Join(checkout, "held")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	base := fakeProcEntry(t, procDir, "4242", "")
	if err := os.Symlink(file, filepath.Join(base, "fd", "3")); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 1 || holders[0] != 4242 {
		t.Fatalf("holders=%v, want 4242 attributed by its open fd despite a missing stat", holders)
	}
}

// An unrelated still-visible PID with a missing stat and no positive attribution does not block.
func TestCheckoutHoldersMissingStatUnrelatedDoesNotBlock(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	fakeProcEntry(t, procDir, "4242", "")
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 0 {
		t.Fatalf("holders=%v, want none: an unrelated PID with no attribution", holders)
	}
}

// A vanished /proc/<pid> directory is skipped cleanly; a dangling entry stands for it.
func TestCheckoutHoldersVanishedPidDirectorySkipped(t *testing.T) {
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	if err := os.Symlink(filepath.Join(procDir, "missing-target"), filepath.Join(procDir, "4242")); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 0 {
		t.Fatalf("holders=%v, want none: the PID directory has vanished", holders)
	}
}

// The scanning process's own fake /proc entry is attributed on each positive channel.
func TestCheckoutHoldersAttributesScannerPIDOnPositiveAttribution(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	file := filepath.Join(marker.Checkout, "held")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(t *testing.T, base string){
		"open checkout fd": func(t *testing.T, base string) {
			if err := os.Symlink(file, filepath.Join(base, "fd", "3")); err != nil {
				t.Fatal(err)
			}
		},
		"owner token": func(t *testing.T, base string) {
			if err := os.WriteFile(filepath.Join(base, "environ"), []byte(HeavyCleanupOwnerEnv+"="+cleanupOwnerToken(marker)+"\x00"), 0644); err != nil {
				t.Fatal(err)
			}
		},
		"supervisor process group": func(t *testing.T, base string) {
			if err := os.WriteFile(filepath.Join(base, "stat"), []byte(self+" (x) S 1 2147483646 2147483646 0"), 0644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, attribute := range cases {
		t.Run(name, func(t *testing.T) {
			procDir := t.TempDir()
			base := filepath.Join(procDir, self)
			if err := os.MkdirAll(filepath.Join(base, "fd"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "stat"), []byte(fakeUnrelatedStat), 0644); err != nil {
				t.Fatal(err)
			}
			attribute(t, base)
			holders, err := checkoutHoldersIn(procDir, marker)
			if err != nil {
				t.Fatal(err)
			}
			if len(holders) != 1 || strconv.Itoa(holders[0]) != self {
				t.Fatalf("holders=%v, want scanner %s attributed by %s", holders, self, name)
			}
		})
	}
}

// The scanning process without positive attribution is unrelated and blocks nothing.
func TestCheckoutHoldersUnattributedScannerPIDDoesNotBlock(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	procDir := t.TempDir()
	marker := HeavyCleanupMarker{PID: 2147483646, StartTicks: "77", Checkout: t.TempDir()}
	base := fakeProcEntry(t, procDir, self, fakeUnrelatedStat)
	if err := os.WriteFile(filepath.Join(base, "environ"), []byte("PATH=/bin\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	holders, err := checkoutHoldersIn(procDir, marker)
	if err != nil {
		t.Fatal(err)
	}
	if len(holders) != 0 {
		t.Fatalf("holders=%v, want none for an unattributed scanner %s", holders, self)
	}
}
