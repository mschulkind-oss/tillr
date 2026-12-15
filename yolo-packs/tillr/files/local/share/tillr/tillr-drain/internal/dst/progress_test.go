package dst

import "testing"

func TestDSTProgress(t *testing.T) {
	deferred := ProgressItem{State: "queued", Plan: Plan{Item: "a", Status: "selected", Action: "claim"},
		Next: []Action{{Actor: "dispatcher", Op: "claim", Arg: "a"}}}
	fixture := func() Progress {
		return Progress{Round: 1, Bound: 3, Goals: []Goal{{Item: "a", State: "claimed"}},
			PlanRequired: []string{"a"}, Observed: map[string]ProgressItem{"a": deferred},
			Offered: []string{"dispatcher"}, Served: []string{"dispatcher"}, CanAct: map[string][]string{"a": {"dispatcher"}}}
	}
	check := func(t *testing.T, p Progress, want string) {
		t.Helper()
		if got := CheckProgress(p); got != want {
			t.Fatalf("round %d: got %s, want %s", p.Round, got, want)
		}
	}
	for _, tc := range []struct{ name, want string }{
		{"missing-roster", "unverified"}, {"missing-served", "unverified"}, {"missing-capabilities", "unverified"},
		{"missing-plan", "unverified"}, {"missing-row", "unverified"}, {"wrong-plan", "unverified"}, {"missing-next", "unverified"},
		{"no-move", "progress"}, {"incapable", "progress"}, {"bound", "progress"},
		{"unfair", "unverified"}, {"dependency", "unverified"}, {"script", "unverified"}, {"watchdog", "unverified"},
		{"safety-before-progress", "safety"}, {"safety-before-missing-plan", "safety"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, item := fixture(), deferred
			switch tc.name {
			case "missing-roster":
				p.Offered, p.Served = nil, []string{}
			case "missing-served":
				p.Offered, p.Served = []string{}, nil
				item.State = "claimed"
			case "missing-capabilities":
				p.CanAct = nil
			case "missing-row":
				item.Plan.Status = "missing"
			case "missing-plan":
				item.Plan = Plan{}
			case "wrong-plan":
				item.Plan.Item = "b"
			case "missing-next":
				item.Next = nil
			case "no-move":
				p.Offered, p.Served = []string{}, []string{}
				item.Next = []Action{}
			case "incapable":
				p.CanAct["a"] = []string{"owner"}
			case "bound":
				p.Round = p.Bound
			case "unfair":
				p.Served = []string{}
			case "dependency":
				p.UnavailableDependency = "store"
			case "script":
				p.BlockedScript = "hook"
			case "watchdog":
				p.WatchdogExpired = true
			case "safety-before-progress", "safety-before-missing-plan":
				p.Safety = []Finding{{Code: "lease", Outcome: "safety"}}
				if tc.name == "safety-before-missing-plan" {
					item.Plan = Plan{}
				}
				item.Next = []Action{}
			}
			p.Observed["a"] = item
			check(t, p, tc.want)
		})
	}
	t.Run("repeated-deferral-then-success", func(t *testing.T) {
		p := fixture()
		for ; p.Round < p.Bound; p.Round++ {
			check(t, p, "continue")
		}
		p.Observed["a"] = ProgressItem{State: "claimed", Plan: deferred.Plan}
		check(t, p, "pass")
	})
	t.Run("late-goal", func(t *testing.T) {
		p := fixture()
		p.Round, p.Bound = 3, 2
		p.Observed["a"] = ProgressItem{State: "claimed", Plan: deferred.Plan}
		check(t, p, "unverified")
		p.Safety = []Finding{{Code: "lease", Outcome: "safety"}}
		check(t, p, "safety")
	})
	t.Run("two-items", func(t *testing.T) {
		p := fixture()
		p.Goals = append(p.Goals, Goal{Item: "b", State: "landed"})
		p.Round = p.Bound
		check(t, p, "unverified") // Missing b, even though a has missed its bound.
		p.Observed["a"] = ProgressItem{State: "claimed", Plan: deferred.Plan}
		p.Observed["b"] = ProgressItem{State: "claimed", Next: []Action{}}
		check(t, p, "unverified")
		p.CanAct["b"] = []string{}
		check(t, p, "progress")
		p.Observed["b"] = ProgressItem{State: "landed"}
		check(t, p, "pass")
		p.PlanRequired = append(p.PlanRequired, "b")
		check(t, p, "unverified")
	})
	t.Run("late-entrant", func(t *testing.T) {
		p := fixture()
		p.CanAct["a"] = append(p.CanAct["a"], "reviewer")
		p.Served = append(p.Served, "reviewer")
		check(t, p, "unverified")
		p.Served = p.Served[:1]
		check(t, p, "continue")
		p.Round++
		p.Offered = append(p.Offered, "reviewer")
		check(t, p, "unverified")
		p.Served = []string{"reviewer", "dispatcher"}
		check(t, p, "unverified")
		p.Served = []string{"dispatcher", "reviewer"}
		check(t, p, "continue")
	})
	t.Run("lost-eligibility", func(t *testing.T) {
		p := fixture()
		p.Offered = append(p.Offered, "reviewer")
		p.LostEligibility = map[string]string{"reviewer": ""}
		check(t, p, "unverified")
		p.LostEligibility["reviewer"] = "dispatch took lane"
		check(t, p, "continue")
		p.Served = append(p.Served, "reviewer")
		check(t, p, "unverified")
	})
	for _, tc := range []struct{ name, want string }{
		{"unobserved-causes", "unverified"}, {"owner", "pass"}, {"late-wait", "unverified"}, {"absent-owner", "progress"}, {"missing-cause", "progress"},
		{"resolved", "progress"}, {"wrong-item", "progress"}, {"wrong-cause", "progress"},
		{"owner-only-on-b", "progress"}, {"owner-on-both", "pass"},
		{"wrong-mover", "progress"}, {"disallowed", "progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture()
			p.Round = p.Bound
			p.AllowedWait = map[string]string{"a": "owner"}
			p.CanAct["a"] = append(p.CanAct["a"], "owner")
			item := ProgressItem{State: "queued", Plan: Plan{Status: "selected", Item: "a", Waiter: "owner"}, Mover: "owner", Cause: "conflict-a", Next: []Action{}}
			p.Unresolved = []WaitCause{{Item: "a", Mover: "owner", ID: "conflict-a"}}
			switch tc.name {
			case "late-wait":
				p.Round, p.Bound = 3, 2
			case "unobserved-causes":
				p.Unresolved = nil
			case "owner-only-on-b", "owner-on-both":
				p.Goals = append(p.Goals, Goal{Item: "b", State: "claimed"})
				p.Observed["b"] = ProgressItem{State: "queued", Mover: "owner", Cause: "conflict-b", Next: []Action{}}
				p.AllowedWait["b"] = "owner"
				p.Unresolved = append(p.Unresolved, WaitCause{Item: "b", Mover: "owner", ID: "conflict-b"})
				p.CanAct["b"] = []string{"owner"}
				if tc.name == "owner-only-on-b" {
					p.CanAct["a"] = []string{}
				}
			case "absent-owner":
				p.Round = 1
				item.Next = deferred.Next
				p.CanAct["a"] = p.CanAct["a"][:1]
			case "missing-cause":
				item.Cause = ""
			case "resolved":
				p.Unresolved = []WaitCause{}
			case "wrong-item":
				p.Unresolved[0].Item = "b"
			case "wrong-cause":
				p.Unresolved[0].ID = "conflict-b"
			case "wrong-mover":
				p.Unresolved[0].Mover = "dispatcher"
			case "disallowed":
				p.AllowedWait = nil
			}
			p.Observed["a"] = item
			check(t, p, tc.want)
		})
	}
}
