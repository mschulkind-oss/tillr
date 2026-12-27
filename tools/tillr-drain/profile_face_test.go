package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
)

func profileDoc(extra string) string {
	return `{` + extra + `"default_backend":"b","seats":{"build":"b"},` +
		`"backends":{"b":{"adapter":"run-pi","model":"m1","effort":"low","reserve":0.1,"quota":["q","--x"],"quota_group":"g"},` +
		`"c":{"adapter":"run-pi","model":"m2","effort":"high"}}}`
}

func profileFixture(t *testing.T) (root, cfg string) {
	t.Helper()
	root, cfg = scratch(t, "profile-root"), t.TempDir()
	t.Setenv("TILLR_CONFIG_DIR", cfg)
	writeRefusalCfg(t, cfg, "backend-policy.alpha.json", profileDoc(`"summary":"alpha summary",`))
	writeRefusalCfg(t, cfg, "backend-policy.beta.json", profileDoc(`"about":"beta about",`))
	writeRefusalCfg(t, cfg, "backend-policy.held.json", profileDoc(`"hold":{"reason":"not yet","depends_on":["OQ-1"]},`))
	writeRefusalCfg(t, cfg, "backend-policy.broken.json", `{"default_backend":"zzz","backends":{}}`)
	writeRefusalCfg(t, cfg, "backend-policy.Bad_Name.json", profileDoc(""))
	return root, cfg
}

func setActiveProfile(t *testing.T, root, cfg, name string) {
	t.Helper()
	path := filepath.Join(cfg, "backend-policy."+name+".json")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state := drain.PolicyState{Ref: path, Source: "user-default", Profile: name, Hash: fmt.Sprintf("%x", sha256.Sum256(content)), Content: string(content)}
	raw, _ := json.Marshal(state)
	if err := os.MkdirAll(drain.LoopDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, drain.PolicyStateFile(root), string(raw))
}

func TestProfileListClassifiesEveryFile(t *testing.T) {
	root, cfg := profileFixture(t)
	setActiveProfile(t, root, cfg, "alpha")
	before, _ := os.ReadDir(cfg)
	for _, args := range [][]string{{"profile", "--root", root}, {"profile", "list", "--root", root}} {
		code, out := invoke(t, args...)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		for _, want := range []string{"profiles in " + cfg + " (from $TILLR_CONFIG_DIR)", "* alpha", "active", "alpha summary", "beta about", "held", "broken", "invalid", "ignored", "backend-policy.Bad_Name.json"} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("%v lacks %q:\n%s", args, want, out)
			}
		}
	}
	code, out := invoke(t, "profile", "list", "--root", root, "--json")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	var got struct {
		ConfigDirSource string `json:"config_dir_source"`
		Profiles        []struct{ Name, State, Error string }
		Ignored         []string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	states := map[string]string{}
	for _, p := range got.Profiles {
		states[p.Name] = p.State
		if p.Name == "broken" && p.Error == "" {
			t.Error("invalid profile carries no error")
		}
	}
	want := map[string]string{"alpha": "active", "beta": "ready", "held": "held", "broken": "invalid"}
	if fmt.Sprint(states) != fmt.Sprint(want) || got.ConfigDirSource != "$TILLR_CONFIG_DIR" || len(got.Ignored) != 1 {
		t.Fatalf("states %v source %q ignored %v", states, got.ConfigDirSource, got.Ignored)
	}
	if after, _ := os.ReadDir(cfg); len(after) != len(before) {
		t.Fatalf("list wrote into the config dir: %d -> %d entries", len(before), len(after))
	}
}

func TestProfileShow(t *testing.T) {
	root, cfg := profileFixture(t)
	t.Run("no active profile", func(t *testing.T) {
		if code, out := invoke(t, "profile", "show", "--root", root); code != 2 || !strings.Contains(string(out), "no profile is active") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	setActiveProfile(t, root, cfg, "alpha")
	t.Run("active", func(t *testing.T) {
		code, out := invoke(t, "profile", "show", "--root", root)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		for _, want := range []string{"profile: alpha", "state: active", "source: user-default", "hash: ", "alpha summary", "default backend: b", "build", "reserve 0.10", "m1"} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("lacks %q:\n%s", want, out)
			}
		}
	})
	t.Run("held by name as json", func(t *testing.T) {
		code, out := invoke(t, "profile", "show", "held", "--root", root, "--json")
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		var got struct {
			State, Source, Hash string
			Hold                struct{ Reason string }
			Seats               map[string][]string
			Escalate            map[string][]string
			Backends            []struct {
				Name       string
				QuotaGroup string `json:"quota_group"`
			}
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "held" || got.Hold.Reason != "not yet" || got.Source != "" || got.Hash != policy.ContentHash([]byte(profileDoc(`"hold":{"reason":"not yet","depends_on":["OQ-1"]},`))) || len(got.Seats["build"]) != 1 || len(got.Escalate) != 0 || len(got.Backends) != 2 || got.Backends[0].QuotaGroup != "g" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("named active carries source and hash", func(t *testing.T) {
		_, out := invoke(t, "profile", "show", "--root", root, "alpha")
		if !strings.Contains(string(out), "source: user-default") {
			t.Fatalf("\n%s", out)
		}
	})
	for _, name := range []string{"missing", "broken"} {
		t.Run(name, func(t *testing.T) {
			if code, out := invoke(t, "profile", "show", name, "--root", root); code != 2 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
		})
	}
}

func TestProfileHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"profile", "--help"}, {"profile", "list", "--help"}, {"profile", "show", "--help"}} {
		if code, out := invoke(t, args...); code != 0 || !strings.Contains(string(out), "-json") {
			t.Fatalf("%v: exit %d:\n%s", args, code, out)
		}
	}
}

func TestProfileShowFallbackChain(t *testing.T) {
	root, cfg := profileFixture(t)
	writeRefusalCfg(t, cfg, "drain.json", `{"profiles":["alpha","beta","held"]}`)
	code, out := invoke(t, "profile", "show", "--root", root)
	if text := string(out); code != 0 || !strings.Contains(text, "no profile is active") || !strings.Contains(text, "alpha -> beta -> held") {
		t.Fatalf("unstarted: exit %d:\n%s", code, out)
	}
	setActiveProfile(t, root, cfg, "beta")
	state, err := drain.ReadPolicyState(root)
	if err != nil {
		t.Fatal(err)
	}
	state.Profiles, state.ProfileIndex = []string{"alpha", "beta", "held"}, 1
	state.Why = "alpha quota exhausted; beta selected"
	state.SkippedProfiles = []drain.SkippedProfileQuota{{Profile: "alpha", Backend: "a"}}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, drain.PolicyStateFile(root), string(raw))
	code, out = invoke(t, "profile", "show", "--root", root)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"configured fallback chain: alpha -> beta -> held", "beta: active", "held: not selected (later than active)", state.Why, "skipped alpha: quota closed on a"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}
	code, out = invoke(t, "profile", "show", "--root", root, "--json", "alpha")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	var got struct {
		Name, Active, Why string
		Profiles          []string
		Configured        []string                    `json:"configured_profiles"`
		Skipped           []drain.SkippedProfileQuota `json:"skipped_profiles"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Name != "alpha" || got.Active != "beta" || got.Why != state.Why || strings.Join(got.Profiles, ",") != "alpha,beta,held" || strings.Join(got.Configured, ",") != "alpha,beta,held" || len(got.Skipped) != 1 || got.Skipped[0].Profile != "alpha" {
		t.Fatalf("chain: %+v", got)
	}
}

func TestProfileShowUsesOneRevisionForHashRoutesAndCaps(t *testing.T) {
	root, cfg := profileFixture(t)
	doc := strings.Replace(profileDoc(`"backend_caps":{"b":0},"seat_caps":{"build":3},"work_caps":{"fixer":4},`), `"build":"b"`, `"build":[{"backend":"b","share":0.25},{"backend":"c","share":0.75}]`, 1)
	path := filepath.Join(cfg, "backend-policy.p.json")
	writeFile(t, path, doc)
	var active *policy.Policy
	state := policy.PolicyState{Profile: "p", Source: "user-default"}
	var recorded bool
	if err := policy.RefreshPolicy(root, path, time.Now, &sync.RWMutex{}, &active, &state, &recorded, t.Logf); err != nil {
		t.Fatal(err)
	}
	acceptedHash := fmt.Sprintf("%x", sha256.Sum256([]byte(doc)))
	if active == nil || state.Refusal != "" || state.Hash != acceptedHash {
		t.Fatalf("profile was not accepted: %+v", state)
	}
	edited := strings.NewReplacer(`"m1"`, `"disk-model"`, `"build":3`, `"build":6`, `"share":0.25`, `"share":0.4`, `"share":0.75`, `"share":0.6`).Replace(doc)
	writeFile(t, path, edited)
	diskHash := fmt.Sprintf("%x", sha256.Sum256([]byte(edited)))
	for _, tt := range []struct {
		label, name, model, hash, accepted string
		cap                                int
		shares                             []policy.SeatShare
	}{
		{"accepted snapshot", "", "m1", acceptedHash, "", 3, []policy.SeatShare{{Backend: "b", Share: 0.25}, {Backend: "c", Share: 0.75}}},
		{"named disk revision", "p", "disk-model", diskHash, acceptedHash, 6, []policy.SeatShare{{Backend: "b", Share: 0.4}, {Backend: "c", Share: 0.6}}},
	} {
		t.Run(tt.label, func(t *testing.T) {
			var names []string
			if tt.name != "" {
				names = []string{tt.name}
			}
			code, out := invoke(t, append([]string{"profile", "show", "--root", root}, names...)...)
			if code != 0 {
				t.Fatalf("text exit %d: %s", code, out)
			}
			hashLines := "\nhash: " + tt.hash + "\n"
			if tt.accepted != "" {
				hashLines = "\ndisk hash: " + tt.hash + "\naccepted hash: " + tt.accepted + "\n"
			}
			for _, want := range []string{hashLines, "model " + tt.model + " ", fmt.Sprintf("b (share %g), c (share %g)", tt.shares[0].Share, tt.shares[1].Share), "backend caps:\n  b: 0\n", fmt.Sprintf("seat caps:\n  build: %d\n", tt.cap), "work caps:\n  fixer: 4\n"} {
				if !strings.Contains(string(out), want) {
					t.Errorf("text lacks %q:\n%s", want, out)
				}
			}
			if tt.accepted != "" && strings.Contains(string(out), "\nhash: "+tt.accepted+"\n") {
				t.Fatalf("disk revision uses accepted hash:\n%s", out)
			}
			code, out = invoke(t, append([]string{"profile", "show", "--root", root, "--json"}, names...)...)
			var got struct {
				Hash         string
				AcceptedHash string                        `json:"accepted_hash"`
				SeatShares   map[string][]policy.SeatShare `json:"seat_shares"`
				BackendCaps  map[string]int                `json:"backend_caps"`
				SeatCaps     map[string]int                `json:"seat_caps"`
				WorkCaps     map[string]int                `json:"work_caps"`
				Backends     []struct{ Name, Model string }
			}
			if err := json.Unmarshal(out, &got); code != 0 || err != nil {
				t.Fatalf("JSON exit %d, decode %v: %s", code, err, out)
			}
			if got.Hash != tt.hash || got.AcceptedHash != tt.accepted || len(got.Backends) != 2 || got.Backends[0].Name != "b" || got.Backends[0].Model != tt.model ||
				!reflect.DeepEqual(got.BackendCaps, map[string]int{"b": 0}) || !reflect.DeepEqual(got.SeatCaps, map[string]int{"build": tt.cap}) || !reflect.DeepEqual(got.WorkCaps, map[string]int{"fixer": 4}) ||
				!reflect.DeepEqual(got.SeatShares, map[string][]policy.SeatShare{"build": tt.shares}) {
				t.Fatalf("unexpected profile projection: %s", out)
			}
		})
	}
}
