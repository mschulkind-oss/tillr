package policy

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

func TestPolicyCheckRejectsNonEmptyEscalate(t *testing.T) {
	t.Parallel()
	base := func() Policy {
		return Policy{
			DefaultBackend: "first",
			Seats:          map[string]string{"build": "first", "design": "second"},
			Backends: map[string]Backend{
				"first":  {Adapter: "run-pi", Model: "m1"},
				"second": {Adapter: "run-pi", Model: "m2"},
			},
		}
	}

	if err := base().Check(); err != nil {
		t.Fatalf("empty escalate refused: %v", err)
	}

	emptyMap := base()
	emptyMap.Escalate = map[string][]string{"build": {}, "triage": {}}
	if err := emptyMap.Check(); err != nil {
		t.Fatalf("empty escalate lists refused: %v", err)
	}

	for _, tc := range []struct {
		name     string
		escalate map[string][]string
		wantSub  string
	}{
		{
			name:     "build seat",
			escalate: map[string][]string{"build": {"second"}},
			wantSub:  "escalate.build",
		},
		{
			name:     "triage seat",
			escalate: map[string][]string{"triage": {"second"}},
			wantSub:  "escalate.triage",
		},
		{
			name:     "unmapped seat",
			escalate: map[string][]string{"desk": {"first"}},
			wantSub:  "escalate.desk",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := base()
			p.Escalate = tc.escalate
			err := p.Check()
			if err == nil || drainmodel.ExitCode(err) != 2 || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Check() = %v, want exit-2 error containing %q", err, tc.wantSub)
			}
		})
	}
}

func TestPilotConsultationPolicy(t *testing.T) {
	for _, tc := range []struct {
		ref, appetite string
		ask           bool
	}{{"repository-policy.json", "consult", true}, {"owner-profile.json", "bounded-default", false}} {
		raw := []byte(`{"default_backend":"fixture","backends":{"fixture":{"adapter":"run-pi","model":"fixture"}},"owner_consultation":{"version":1,"appetite":"` + tc.appetite + `"}}`)
		p, err := DecodePolicy(tc.ref, raw)
		if err != nil {
			t.Fatal(err)
		}
		optional, mandatory := p.DecideConsultation(true), p.DecideConsultation(false)
		if optional.AskOwner != tc.ask || optional.Mandatory || !mandatory.AskOwner || !mandatory.Mandatory {
			t.Fatalf("optional=%+v mandatory=%+v", optional, mandatory)
		}
		for _, got := range []ConsultationDecision{optional, mandatory} {
			if got.Effective.Version != 1 || got.Effective.Appetite != tc.appetite || got.PolicyRef != tc.ref {
				t.Fatalf("effective evidence=%+v", got)
			}
		}
		p.OwnerConsultation.Version = 2
		if err := p.Check(); err == nil || !strings.Contains(err.Error(), "owner_consultation") {
			t.Fatalf("unsupported version: %v", err)
		}
		p.OwnerConsultation = &OwnerConsultation{Version: 1, Appetite: "ignore-owner"}
		if err := p.Check(); err == nil || !strings.Contains(err.Error(), "owner_consultation") {
			t.Fatalf("unsupported appetite: %v", err)
		}
	}
}
