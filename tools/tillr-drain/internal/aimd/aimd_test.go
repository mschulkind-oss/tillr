package aimd

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParsePSISomeAvg60(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		want   float64
		wantOK bool
	}{
		{
			name:   "standard cpu psi",
			input:  "some avg10=12.34 avg60=23.45 avg300=10.00 total=123456\nfull avg10=0.00 avg60=1.23 avg300=0.50 total=12345\n",
			want:   23.45,
			wantOK: true,
		},
		{
			name:   "zero values",
			input:  "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
			want:   0,
			wantOK: true,
		},
		{
			name:   "full line only",
			input:  "full avg10=10.00 avg60=55.50 avg300=20.00 total=999\n",
			want:   0,
			wantOK: false,
		},
		{
			name:   "empty",
			input:  "",
			want:   0,
			wantOK: false,
		},
		{
			name:   "malformed avg60",
			input:  "some avg10=1.00 avg60=notanumber avg300=2.00 total=3\n",
			want:   0,
			wantOK: false,
		},
		{
			name:   "negative rejected",
			input:  "some avg10=1.00 avg60=-5.00 avg300=2.00 total=3\n",
			want:   0,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParsePSISomeAvg60(tc.input)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("ParsePSISomeAvg60 = (%v, %v), want (%v, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestReadPSIFromFallbackAndParsing(t *testing.T) {
	dir := t.TempDir()
	cpuPath := filepath.Join(dir, "cpu")
	ioPath := filepath.Join(dir, "io")
	memPath := filepath.Join(dir, "memory")
	if err := os.WriteFile(cpuPath, []byte("some avg10=10.00 avg60=42.50 avg300=12.00 total=100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ioPath, []byte("some avg10=1.00 avg60=7.25 avg300=3.00 total=200\nfull avg10=0.00 avg60=0.50 avg300=0.10 total=10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memPath, []byte("some avg10=0.50 avg60=3.50 avg300=1.00 total=50\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := ReadPSIFrom(cpuPath, ioPath, memPath)
	if got.CPUAvg60 != 42.50 || got.IOAvg60 != 7.25 || got.MemAvg60 != 3.50 {
		t.Fatalf("ReadPSIFrom = %+v, want {CPUAvg60:42.5 IOAvg60:7.25 MemAvg60:3.5}", got)
	}

	// Missing files gracefully fall back to zero.
	missing := ReadPSIFrom(filepath.Join(dir, "nope-cpu"), filepath.Join(dir, "nope-io"), filepath.Join(dir, "nope-mem"))
	if missing.CPUAvg60 != 0 || missing.IOAvg60 != 0 || missing.MemAvg60 != 0 {
		t.Fatalf("ReadPSIFrom(missing) = %+v, want zeros", missing)
	}
}

func TestControllerMultiplicativeDecreaseAndFloor(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Cooldown = 60 * time.Second
	c := NewController(cfg)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	congested := Signals{CPUPSIAvg60: 95.0}

	// 8 -> floor(8 * 0.75) = 6
	d := c.Update(base, 8, congested)
	if d.Target != 6 || !d.Changed || d.State != StateCongested {
		t.Fatalf("step 1 = %+v, want Target=6 Changed=true State=congested", d)
	}

	// Within cooldown: holds at 6.
	d = c.Update(base.Add(30*time.Second), 8, congested)
	if d.Target != 6 || d.Changed {
		t.Fatalf("within cooldown = %+v, want Target=6 Changed=false", d)
	}

	// After cooldown: 6 -> floor(6 * 0.75) = 4
	d = c.Update(base.Add(60*time.Second), 8, congested)
	if d.Target != 4 || !d.Changed {
		t.Fatalf("step 2 = %+v, want Target=4 Changed=true", d)
	}

	// 4 -> floor(4 * 0.75) = 3
	d = c.Update(base.Add(120*time.Second), 8, congested)
	if d.Target != 3 || !d.Changed {
		t.Fatalf("step 3 = %+v, want Target=3 Changed=true", d)
	}

	// 3 -> floor(3 * 0.75) = 2 (floor)
	d = c.Update(base.Add(180*time.Second), 8, congested)
	if d.Target != 2 || !d.Changed {
		t.Fatalf("step 4 = %+v, want Target=2 Changed=true", d)
	}

	// Floor holds at 2 even under continued congestion.
	d = c.Update(base.Add(240*time.Second), 8, congested)
	if d.Target != 2 || d.Changed {
		t.Fatalf("at floor = %+v, want Target=2 Changed=false", d)
	}
}

func TestControllerAdditiveIncreaseAndCeiling(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Cooldown = 60 * time.Second
	c := NewControllerWithTarget(cfg, 2, 5)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	headroom := Signals{
		CPUPSIAvg60:          10.0,
		IOPSIAvg60:           1.0,
		WallCPUStretch:       1.1,
		GateQueueWaitP50:     2 * time.Second,
		PromptCacheTTLMisses: 0,
	}

	// 2 -> 3
	d := c.Update(base, 5, headroom)
	if d.Target != 3 || !d.Changed || d.State != StateHeadroom {
		t.Fatalf("step 1 = %+v, want Target=3 Changed=true State=headroom", d)
	}

	// Within cooldown: stays 3.
	d = c.Update(base.Add(45*time.Second), 5, headroom)
	if d.Target != 3 || d.Changed {
		t.Fatalf("within cooldown = %+v, want Target=3 Changed=false", d)
	}

	// 3 -> 4
	d = c.Update(base.Add(60*time.Second), 5, headroom)
	if d.Target != 4 || !d.Changed {
		t.Fatalf("step 2 = %+v, want Target=4 Changed=true", d)
	}

	// 4 -> 5 (ceiling)
	d = c.Update(base.Add(120*time.Second), 5, headroom)
	if d.Target != 5 || !d.Changed {
		t.Fatalf("step 3 = %+v, want Target=5 Changed=true", d)
	}

	// Never exceeds ceiling.
	d = c.Update(base.Add(180*time.Second), 5, headroom)
	if d.Target != 5 || d.Changed {
		t.Fatalf("at ceiling = %+v, want Target=5 Changed=false", d)
	}
}

func TestControllerCPUOversubscriptionClimbsWithoutBackoff(t *testing.T) {
	cfg := DefaultConfig()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	oversub := Signals{
		CPUPSIAvg60: 65.0,
		MemPSIAvg60: 0.0,
		IOPSIAvg60:  0.0,
	}

	// At ceiling (12 lanes), moderate CPU PSI (65%) with healthy mem/io PSI
	// stays in headroom and never backs off.
	atCeiling := NewController(cfg)
	for step := 0; step < 5; step++ {
		d := atCeiling.Update(base.Add(time.Duration(step)*cfg.Cooldown), 12, oversub)
		if d.State != StateHeadroom || d.Target != 12 || d.Changed {
			t.Fatalf("step %d at ceiling = %+v, want State=headroom Target=12 Changed=false", step, d)
		}
	}

	// Below ceiling (2 -> 12), the same signal climbs +1 per cooldown to ceiling.
	climbing := NewControllerWithTarget(cfg, 2, 12)
	for want := 3; want <= 12; want++ {
		d := climbing.Update(base.Add(time.Duration(want-3)*cfg.Cooldown), 12, oversub)
		if d.State != StateHeadroom || d.Target != want || !d.Changed {
			t.Fatalf("climb to %d = %+v, want State=headroom Target=%d Changed=true", want, d, want)
		}
	}
}

func TestControllerHysteresisHold(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Cooldown = 60 * time.Second
	c := NewControllerWithTarget(cfg, 4, 8)
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	holdSignals := []Signals{
		{CPUPSIAvg60: 88.0},                  // between 85% and 92%
		{MemPSIAvg60: 10.0},                  // between 5% and 15%
		{IOPSIAvg60: 10.0},                   // between 5% and 15%
		{GateQueueWaitP50: 30 * time.Second}, // between 15s and 60s
		{WallCPUStretch: 2.0},                // between 1.5 and 3.0
		{PromptCacheTTLMisses: 1},            // between 0 and 3
	}

	for i, sig := range holdSignals {
		d := c.Update(base.Add(time.Duration(i)*2*time.Minute), 8, sig)
		if d.State != StateHold {
			t.Fatalf("case %d (%+v): State = %q, want %q", i, sig, d.State, StateHold)
		}
		if d.Target != 4 || d.Changed {
			t.Fatalf("case %d (%+v): Target = %d (changed=%v), want 4 (changed=false)", i, sig, d.Target, d.Changed)
		}
	}
}

func TestControllerCongestionTriggers(t *testing.T) {
	c := NewController(DefaultConfig())
	cases := []struct {
		name string
		sig  Signals
	}{
		{"cpu psi", Signals{CPUPSIAvg60: 92.0}},
		{"mem psi", Signals{MemPSIAvg60: 15.0}},
		{"io psi", Signals{IOPSIAvg60: 15.0}},
		{"gate queue wait", Signals{GateQueueWaitP50: 60 * time.Second}},
		{"wall cpu stretch", Signals{WallCPUStretch: 3.0}},
		{"ttl misses", Signals{PromptCacheTTLMisses: 3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := c.Classify(tc.sig)
			if st != StateCongested {
				t.Fatalf("Classify(%+v) = %q, want %q", tc.sig, st, StateCongested)
			}
		})
	}
}

func TestControllerBoundsWhenCeilingBelowMinLanes(t *testing.T) {
	c := NewController(DefaultConfig())
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Ceiling of 1: never exceeds 1, even though MinLanes is 2.
	d := c.Update(base, 1, Signals{CPUPSIAvg60: 95.0})
	if d.Target != 1 {
		t.Fatalf("ceiling=1 Target = %d, want 1", d.Target)
	}

	// Ceiling lowered to 0: immediately clamps to 0.
	d = c.Update(base.Add(10*time.Second), 0, Signals{})
	if d.Target != 0 {
		t.Fatalf("ceiling=0 Target = %d, want 0", d.Target)
	}

	// Dynamic ceiling lower from 6 -> 3 clamps immediately.
	c2 := NewControllerWithTarget(DefaultConfig(), 6, 6)
	d = c2.Update(base, 3, Signals{})
	if d.Target != 3 || !d.Changed {
		t.Fatalf("lowered ceiling 6->3: %+v, want Target=3 Changed=true", d)
	}
}
