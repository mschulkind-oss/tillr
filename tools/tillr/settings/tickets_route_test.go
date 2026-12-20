package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadTicketsRoutesStrict(t *testing.T) {
	routes := `
[[tickets.route]]
kind = "bug"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all", "scoped"]
execution = "immediate"

[[tickets.route]]
kind = "feature"
trust = "*"
origin = "*"
drain_modes = ["*"]
execution = "hold"

[[tickets.route]]
kind = "question"
trust = "untrusted"
origin = "human"
drain_modes = ["only"]
execution = "roadmap"

[[tickets.route]]
kind = "unclassified"
trust = "*"
origin = "*"
drain_modes = ["none"]
execution = "disabled"
`
	dir := writeTicketRouteFixture(t, routes)
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tickets.Routes) != 4 {
		t.Fatalf("routes = %d, want 4", len(got.Tickets.Routes))
	}
	if got.Tickets.Routes[0].Execution != "immediate" || !reflect.DeepEqual(got.Tickets.Routes[0].DrainModes, []string{"all", "scoped"}) {
		t.Fatalf("first route = %+v", got.Tickets.Routes[0])
	}
}

func TestLoadTicketsRouteValidationErrors(t *testing.T) {
	valid := `kind = "bug"
trust = "trusted"
origin = "local-agent"
drain_modes = ["all"]
execution = "immediate"
`
	cases := []struct {
		name, routes, want string
	}{
		{"duplicate matcher", valid + valid, "duplicate matcher"},
		{"duplicate mode", strings.Replace(valid, `["all"]`, `["all", "all"]`, 1), "duplicate mode"},
		{"unknown kind", strings.Replace(valid, `"bug"`, `"task"`, 1), ".kind"},
		{"unknown trust", strings.Replace(valid, `"trusted"`, `"owner"`, 1), ".trust"},
		{"unknown origin", strings.Replace(valid, `"local-agent"`, `"website"`, 1), ".origin"},
		{"unknown drain mode", strings.Replace(valid, `"all"`, `"paused"`, 1), ".drain_modes"},
		{"unknown execution", strings.Replace(valid, `"immediate"`, `"build"`, 1), ".execution"},
		{"unknown key", strings.Replace(valid, `execution = "immediate"`, "execution = \"immediate\"\nbogus = true", 1), ".bogus"},
		{"missing drain modes", strings.Replace(valid, "drain_modes = [\"all\"]\n", "", 1), ".drain_modes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTicketRouteFixture(t, tableRoutes(tc.routes))
			_, err := Read(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTicketsBridgeAcceptedKindsRequireRouteCoverage(t *testing.T) {
	dir := writeTicketRouteFixture(t, `
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]
accepted_kinds = ["bug", "feature"]

[[tickets.route]]
kind = "bug"
trust = "*"
origin = "*"
drain_modes = ["*"]
execution = "immediate"
`)
	_, err := Read(dir)
	if err == nil || !strings.Contains(err.Error(), "kind \"feature\" has no [[tickets.route]] policy") {
		t.Fatalf("Read error = %v", err)
	}
}

func TestTicketsBridgeAcceptedKindsRejectUnknownAndDuplicate(t *testing.T) {
	for _, tc := range []struct{ accepted, want string }{
		{`["bug", "task"]`, "accepted_kinds"},
		{`["bug", "bug"]`, "duplicate"},
		{`[]`, "nonempty array"},
	} {
		dir := writeTicketRouteFixture(t, `
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]
accepted_kinds = `+tc.accepted+`
`)
		_, err := Read(dir)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("accepted_kinds %s error = %v, want %q", tc.accepted, err, tc.want)
		}
	}
}

func tableRoutes(body string) string {
	parts := strings.Split(strings.TrimSuffix(body, "\n"), "kind =")
	if len(parts) == 1 {
		return "[[tickets.route]]\n" + body
	}
	var b strings.Builder
	for i, part := range parts {
		if i > 0 {
			b.WriteString("[[tickets.route]]\nkind =")
		}
		b.WriteString(part)
	}
	if !strings.HasPrefix(b.String(), "[[tickets.route]]") {
		return "[[tickets.route]]\n" + b.String()
	}
	return b.String()
}

func writeTicketRouteFixture(t *testing.T, toml string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
