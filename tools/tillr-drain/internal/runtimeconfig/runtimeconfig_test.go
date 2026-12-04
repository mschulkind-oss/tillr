package runtimeconfig

import "testing"

func TestValidateRuntimeConfigKeys(t *testing.T) {
	good := map[string]string{
		OrdinaryLanes: `0`, ExpressLanes: `3`, PolicyPath: `"config/p.json"`,
		BackendCaps: `{"claude":2,"codex":null}`, SeatCaps: `{}`, WorkCaps: `{"fixer":1}`, SeatProfile: `{"profile":"x"}`,
	}
	for k, v := range good {
		if err := Validate(k, []byte(v)); err != nil {
			t.Errorf("Validate(%s, %s) = %v, want nil", k, v, err)
		}
	}
	bad := map[string]string{
		OrdinaryLanes: `-1`, ExpressLanes: `"x"`, PolicyPath: `""`, BackendCaps: `{"a":-1}`, SeatCaps: `[1]`, WorkCaps: `null`, "bogus": `1`,
	}
	for k, v := range bad {
		if err := Validate(k, []byte(v)); err == nil {
			t.Errorf("Validate(%s, %s) = nil, want an error", k, v)
		}
	}
}

func TestResetGroupsCoverTheKeySet(t *testing.T) {
	if len(Groups["all"]) != len(Keys) {
		t.Fatalf("all resets %d keys, key set has %d", len(Groups["all"]), len(Keys))
	}
	if got := Groups["alloc"]; len(got) != 3 {
		t.Fatalf("alloc = %v, want backend_caps+seat_caps+work_caps", got)
	}
}
