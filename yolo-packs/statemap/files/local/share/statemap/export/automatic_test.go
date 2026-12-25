package export

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const automaticRecoverySpec = `machine parked_work

actor drain    trigger=automatic
actor operator trigger=manual

state start initial role=operational
state parked held role=fault
state investigating role=operational
state done terminal

event begin
event admit
event settle
event unpark

from start on begin -> parked
  actor drain

from parked on admit -> investigating
  guard  InvestigationCommitted
  actor  drain
  admission committed

from parked on admit -> parked
  guard   InvestigationNotCommitted
  actor   drain
  admission failed
  witness "admission_retried_next_pass"

from investigating on settle -> done
  actor drain

from parked on unpark -> done
  actor operator
`

func TestRenderMarkdownAutomaticRecoveryColumns(t *testing.T) {
	m, err := spec.ParseString("parked.sm", automaticRecoverySpec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RenderMarkdown(m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := string(got)
	for _, want := range []string{
		"## Actors",
		"| `drain` | automatic |",
		"| `operator` | manual |",
		"| `parked` | role=fault, held |",
		"| `drain`, automatic, admission `committed` |",
		"| `drain`, automatic, admission `failed` |",
		"| `operator`, manual |",
		"admission: committed (automatic)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown lacks %q\n%s", want, out)
		}
	}
}

func TestRenderJSONAutomaticRecoveryFields(t *testing.T) {
	m, err := spec.ParseString("parked.sm", automaticRecoverySpec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := RenderJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	out := string(got)
	for _, want := range []string{
		`"actors": [`,
		`"name": "drain",`,
		`"trigger": "manual"`,
		`"role": "fault"`,
		`"admission": "committed"`,
		`"admission": "failed"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("json lacks %s\n%s", want, out)
		}
	}
}
