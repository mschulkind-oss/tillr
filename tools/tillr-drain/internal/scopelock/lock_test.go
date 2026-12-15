package scopelock

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAcquireWritesLeaseAndCloseUnlinks(t *testing.T) {
	dir := t.TempDir()
	lock, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if !lock.Held() {
		t.Fatal("scoped drain holds no lease")
	}
	body, err := os.ReadFile(LeasePath(dir, "/work/alpha", "alpha"))
	if err != nil {
		t.Fatalf("reading lease: %v", err)
	}
	var lease Lease
	if err := json.Unmarshal(body, &lease); err != nil {
		t.Fatalf("lease payload is not JSON: %v", err)
	}
	if lease.PID != os.Getpid() || lease.DrainRoot != "/work/alpha" || lease.Tool != "alpha" ||
		len(lease.Owns) != 1 || lease.Owns[0] != "tools/alpha/**" || lease.AcquiredAt == "" {
		t.Fatalf("lease payload = %+v", lease)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(LeasePath(dir, "/work/alpha", "alpha")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lease survived Close: %v", err)
	}
}

func TestAcquireEmptyOwnsHoldsNoLease(t *testing.T) {
	dir := t.TempDir()
	lock, err := Acquire(dir, "/work/unscoped", "", nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if lock.Held() {
		t.Fatal("unscoped drain holds a lease")
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), leaseSuffix) && entry.Name() != scanLockName {
			t.Fatalf("unscoped drain wrote lease %s", entry.Name())
		}
	}
}

func TestAcquireRefusesOverlappingLiveLease(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer first.Close()
	_, err = Acquire(dir, "/work/alpha-2", "alpha", []string{"tools/alpha/cmd/*.go"})
	var conflict *Conflict
	if !errors.As(err, &conflict) {
		t.Fatalf("overlapping Acquire error = %v, want *Conflict", err)
	}
	for _, want := range []string{"pid", "/work/alpha", `"alpha"`, "tools/alpha/**"} {
		if !strings.Contains(conflict.Error(), want) {
			t.Fatalf("conflict message %q lacks %q", conflict.Error(), want)
		}
	}
	if conflict.Lease.PID != os.Getpid() {
		t.Fatalf("conflict names pid %d, want %d", conflict.Lease.PID, os.Getpid())
	}
}

func TestAcquireSameDrainRootAndToolReportsConflictNotEAGAIN(t *testing.T) {
	dir := t.TempDir()
	first, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer first.Close()
	_, err = Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/cmd/*.go"})
	var conflict *Conflict
	if !errors.As(err, &conflict) {
		t.Fatalf("second Acquire error = %v, want *Conflict", err)
	}
	for _, want := range []string{"pid", "/work/alpha", `"alpha"`, "tools/alpha/**"} {
		if !strings.Contains(conflict.Error(), want) {
			t.Fatalf("conflict message %q lacks %q", conflict.Error(), want)
		}
	}
}

func TestAcquireAllowsDisjointConcurrentLeases(t *testing.T) {
	dir := t.TempDir()
	alpha, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("alpha Acquire: %v", err)
	}
	defer alpha.Close()
	beta, err := Acquire(dir, "/work/beta", "beta", []string{"tools/beta/**"})
	if err != nil {
		t.Fatalf("disjoint beta Acquire: %v", err)
	}
	defer beta.Close()
	if !alpha.Held() || !beta.Held() {
		t.Fatal("disjoint drains do not both hold leases")
	}
}

func TestAcquireReclaimsStaleUnlockedLease(t *testing.T) {
	dir := t.TempDir()
	stale := LeasePath(dir, "/work/gone", "gone")
	if err := os.WriteFile(stale, []byte(`{"pid":1,"drain_root":"/work/gone","tool":"gone","owns":["tools/alpha/**"]}`), 0o644); err != nil {
		t.Fatalf("writing stale lease: %v", err)
	}
	lock, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("Acquire over stale lease: %v", err)
	}
	defer lock.Close()
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale lease was not reclaimed: %v", err)
	}
}

func TestLiveLeaseWithUnparseablePayloadFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	live := LeasePath(dir, "/work/broken", "broken")
	f, err := os.OpenFile(live, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"}); err == nil || !strings.Contains(err.Error(), "parsing live scope lease") {
		t.Fatalf("Acquire over unparseable live lease error = %v", err)
	}
}

func TestUpdateOwnsRewritesLeaseAndRefusesConflict(t *testing.T) {
	dir := t.TempDir()
	beta, err := Acquire(dir, "/work/beta", "beta", []string{"tools/beta/**"})
	if err != nil {
		t.Fatalf("beta Acquire: %v", err)
	}
	defer beta.Close()
	alpha, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("alpha Acquire: %v", err)
	}
	defer alpha.Close()
	if err := alpha.UpdateOwns([]string{"tools/beta/x/**"}); err == nil {
		t.Fatal("UpdateOwns into beta's owns succeeded")
	}
	body, _ := os.ReadFile(LeasePath(dir, "/work/alpha", "alpha"))
	if !strings.Contains(string(body), "tools/alpha/**") {
		t.Fatalf("refused UpdateOwns changed the lease: %s", body)
	}
	if err := alpha.UpdateOwns([]string{"tools/alpha/new/**"}); err != nil {
		t.Fatalf("UpdateOwns: %v", err)
	}
	body, _ = os.ReadFile(LeasePath(dir, "/work/alpha", "alpha"))
	if !strings.Contains(string(body), "tools/alpha/new/**") {
		t.Fatalf("UpdateOwns did not rewrite the lease: %s", body)
	}
}

func TestUpdateOwnsEmptyReleasesLease(t *testing.T) {
	dir := t.TempDir()
	lock, err := Acquire(dir, "/work/alpha", "alpha", []string{"tools/alpha/**"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := lock.UpdateOwns(nil); err != nil {
		t.Fatalf("UpdateOwns(nil): %v", err)
	}
	if lock.Held() {
		t.Fatal("empty owns still holds the lease")
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.Base(LeasePath(dir, "/work/alpha", "alpha")))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lease file survived empty owns: %v", err)
	}
}
