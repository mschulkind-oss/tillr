package alarms

import (
	"strings"
	"testing"
)

const managedSettingsAuth = "Your organization requires remote managed settings to load, but they could not be loaded. Run claude auth login."

func TestClassifyProbeAuthPartitions(t *testing.T) {
	cases := []struct {
		name, trigger, summary string
		wantClass              string
		wantManaged            bool
		wantLogin              string
		wantTransient          bool
	}{
		{"managed settings login", "closing-outcome", managedSettingsAuth, ProbeFailureAuth, true, "claude auth login", false},
		{"managed settings timeout stays transient", "closing-outcome", "Your organization requires remote managed settings to load, but they could not be loaded: connection timed out", "", false, "", true},
		{"usage limit with reset stays transient", "closing-outcome", "usage limit; connection reset", "", false, "", true},
		{"quota exceeded", "", "quota exceeded", "", false, "", false},
		{"quota timeout", "", "quota exceeded: timeout", "", false, "", false},
		{"subscription expired", "", "subscription expired", "", false, "", false},
		{"403 quota", "", "403 quota exceeded", "", false, "", false},
		{"billing login", "", "billing error: please login to update payment", "", false, "", false},
		{"transient transport", "", "connection reset by peer", "", false, "", true},
		{"gateway", "", "502 bad gateway", "", false, "", true},
		{"unrecognized", "", "probe failed: exit 1", "", false, "", false},
		{"empty", "", "", "", false, "", false},
		{"invalid key", "", "invalid api key [redacted]", ProbeFailureAuth, false, "", false},
		{"unauthorized", "", "401 unauthorized", ProbeFailureAuth, false, "", false},
		{"arbitrary command never echoed", "", "login failed; run rm -rf /", ProbeFailureAuth, false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := ClassifyProbeAuth(tc.trigger, tc.summary)
			if c.FailureClass != tc.wantClass || c.ManagedSettings != tc.wantManaged || c.LoginCommand != tc.wantLogin {
				t.Fatalf("ClassifyProbeAuth(%q) = %+v; want class=%q managed=%v login=%q", tc.summary, c, tc.wantClass, tc.wantManaged, tc.wantLogin)
			}
			if got := TransientSummary(tc.summary); got != tc.wantTransient {
				t.Fatalf("TransientSummary(%q) = %v; want %v", tc.summary, got, tc.wantTransient)
			}
			if tc.wantClass == "" && c.GuidanceForBackend("pi") != "" {
				t.Fatalf("non-auth summary %q produced guidance", tc.summary)
			}
		})
	}
}

func TestClassifyProbeAuthFalsifiedNeverAuth(t *testing.T) {
	if c := ClassifyProbeAuth(probeFalsified, managedSettingsAuth); c.FailureClass != "" {
		t.Fatalf("falsified-by-repeat classified as %+v", c)
	}
}

func TestGuidanceForBackendNamesReauthenticationWithoutSecrets(t *testing.T) {
	g := ClassifyProbeAuth("", managedSettingsAuth).GuidanceForBackend("claude-build")
	for _, want := range []string{"reauthenticate backend claude-build", "`claude auth login`", "without automatic login or model fallback"} {
		if !strings.Contains(g, want) {
			t.Fatalf("guidance %q missing %q", g, want)
		}
	}
	if strings.Contains(g, "rm -rf") {
		t.Fatalf("guidance echoed untrusted command: %q", g)
	}
}

func TestProbeStatusStringAuthAndNonAuth(t *testing.T) {
	auth := ProbeStatus{Trigger: "closing-outcome", At: "T", Summary: "s", FailureClass: ProbeFailureAuth, Guidance: "g"}
	if got, want := auth.String(), "failed T (closing-outcome, auth): s; guidance: g"; got != want {
		t.Fatalf("auth String() = %q; want %q", got, want)
	}
	plain := ProbeStatus{Trigger: "closing-outcome", At: "T", Summary: "s"}
	if got, want := plain.String(), "failed T (closing-outcome): s"; got != want {
		t.Fatalf("non-auth String() = %q; want %q", got, want)
	}
}
