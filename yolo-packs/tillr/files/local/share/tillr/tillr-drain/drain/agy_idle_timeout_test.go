package drain

import (
	"testing"
	"time"
)

func TestAgyMaxIdleTimeout(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want time.Duration
	}{
		{name: "default", env: "", want: 15 * time.Minute},
		{name: "custom duration", env: "5m", want: 5 * time.Minute},
		{name: "zero disables", env: "0", want: 0},
		{name: "zero duration disables", env: "0s", want: 0},
		{name: "invalid falls back to default", env: "not-a-duration", want: 15 * time.Minute},
		{name: "negative falls back to default", env: "-1m", want: 15 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := agyMaxIdleTimeout(func(k string) string {
				if k == "TILLR_AGY_MAX_IDLE_TIMEOUT" {
					return tc.env
				}
				return ""
			})
			if got != tc.want {
				t.Fatalf("agyMaxIdleTimeout(%q) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}
