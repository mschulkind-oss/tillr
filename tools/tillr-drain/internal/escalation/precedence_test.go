package escalation

import "testing"

func TestPrecedenceSelectsOneSignal(t *testing.T) {
	cases := []struct {
		b, a, c bool
		want    Signal
	}{
		{true, true, true, SignalB},
		{true, true, false, SignalB},
		{true, false, true, SignalB},
		{false, true, true, SignalA},
		{false, true, false, SignalA},
		{false, false, true, SignalC},
		{false, false, false, SignalNone},
	}
	for _, tc := range cases {
		if got := Precedence(tc.b, tc.a, tc.c); got != tc.want {
			t.Errorf("Precedence(%v,%v,%v) = %v, want %v", tc.b, tc.a, tc.c, got, tc.want)
		}
	}
}
