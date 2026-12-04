package restart

import (
	"context"
	"testing"
)

func TestAdoptWithInjectedEnvNeverTouchesProcessEnvironment(t *testing.T) {
	t.Parallel()
	cleared := map[string]bool{}
	rs := Restarter{
		GetEnv:   func(string) string { return "" },
		Unsetenv: func(k string) error { cleared[k] = true; return nil },
	}
	adopted, err := rs.Adopt(context.Background())
	if err != nil || adopted {
		t.Fatalf("Adopt with no carried request = %v, %v; want false, nil", adopted, err)
	}
	if len(cleared) != 0 {
		t.Fatalf("cleared %v without a carried request", cleared)
	}
}

func TestLauncherCandidateWithReadsInjectedLauncher(t *testing.T) {
	t.Parallel()
	got, err := LauncherCandidateWith("/fallback", func(string) string { return "" })(context.Background())
	if err != nil || got != "/fallback" {
		t.Fatalf("candidate = %q, %v; want /fallback", got, err)
	}
	if _, err := LauncherCandidateWith("/fallback", func(k string) string {
		if k == LauncherEnv {
			return "/nonexistent/launcher"
		}
		return ""
	})(context.Background()); err == nil {
		t.Fatal("an injected launcher that cannot run must be an error, not the fallback")
	}
}
