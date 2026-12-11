package loopmem

import (
	"runtime"
	"testing"
)

func TestPruneRemovesRejectedKeys(t *testing.T) {
	m := map[string]bool{"live": true, "done1": true, "done2": true}
	n := Prune(m, func(k string) bool { return k == "live" })
	if n != 2 || len(m) != 1 || !m["live"] {
		t.Fatalf("removed %d, map %v", n, m)
	}
	if Prune(m, nil) != 0 || Prune[string, bool](nil, func(string) bool { return false }) != 0 {
		t.Fatal("nil keep or nil map must remove nothing")
	}
}

func TestCapBoundsMap(t *testing.T) {
	m := map[int]int{}
	for i := 0; i < 100; i++ {
		m[i] = i
	}
	if n := Cap(m, 10); n != 90 || len(m) != 10 {
		t.Fatalf("removed %d, len %d", n, len(m))
	}
	if Cap(m, 50) != 0 || len(m) != 10 {
		t.Fatal("under the cap must keep all")
	}
	Cap(m, -1)
	if len(m) != 0 {
		t.Fatal("negative cap empties")
	}
}

func TestConfigureLimitRespectsEnv(t *testing.T) {
	var got int64
	set := func(v int64) int64 { got = v; return 0 }
	if ConfigureLimit("2GiB", 100, set) != 0 || got != 0 {
		t.Fatal("GOMEMLIMIT set: must not override")
	}
	if ConfigureLimit("", 100, set) != 100 || got != 100 {
		t.Fatal("unset: must set the default")
	}
	if ConfigureLimit("", 0, set) != 0 {
		t.Fatal("non-positive limit sets nothing")
	}
}

func TestShouldScavengeThreshold(t *testing.T) {
	m := runtime.MemStats{HeapIdle: 500, HeapReleased: 100}
	if !ShouldScavenge(m, 300) || ShouldScavenge(m, 400) || ShouldScavenge(m, 0) {
		t.Fatal("threshold compares idle minus released")
	}
	if ShouldScavenge(runtime.MemStats{HeapIdle: 1, HeapReleased: 5}, 1) {
		t.Fatal("released above idle must not underflow")
	}
}

func TestScavengerTickFreesOnlyOverThreshold(t *testing.T) {
	freed := 0
	s := Scavenger{Threshold: 100, Free: func() { freed++ }}
	s.Read = func(m *runtime.MemStats) { m.HeapIdle = 50 }
	if s.Tick() || freed != 0 {
		t.Fatal("below threshold must not free")
	}
	s.Read = func(m *runtime.MemStats) { m.HeapIdle = 500 }
	if !s.Tick() || freed != 1 {
		t.Fatal("above threshold must free")
	}
}
