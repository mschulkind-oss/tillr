package graphpolicy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
)

func TestForeignPolicyDecode(t *testing.T) {
	valid := `{"transformation":{"rule":"","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[]}`
	if _, err := DecodeForeignResponse([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, input string }{
		{"invalid UTF-8", strings.Replace(valid, `"rule":""`, "\"rule\":\"\xff\"", 1)},
		{"unknown", strings.Replace(valid, `"rule":""`, `"unknown":1,"rule":""`, 1)},
		{"duplicate", strings.Replace(valid, `"rule":""`, `"rule":"","rule":""`, 1)},
		{"trailing", valid + ` {}`},
		{"garbage", valid + ` !`},
		{"missing", strings.Replace(valid, `"facts":[],`, ``, 1)},
		{"null array", strings.Replace(valid, `"add":[]`, `"add":null`, 1)},
		{"null scalar", strings.Replace(valid, `"rule":""`, `"rule":null`, 1)},
		{"wrong type", strings.Replace(valid, `"rule":""`, `"rule":4`, 1)},
		{"null object", `{"transformation":null,"waits":[]}`},
		{"invalid wait", strings.Replace(valid, `"waits":[]`, `"waits":[{"reason":"oops","mover":"owner","node":""}]`, 1)},
		{"blank mover", strings.Replace(valid, `"waits":[]`, `"waits":[{"reason":"owner","mover":" ","node":""}]`, 1)},
		{"missing node", strings.Replace(valid, `"waits":[]`, `"waits":[{"reason":"owner","mover":"owner"}]`, 1)},
		{"null detail", strings.Replace(valid, `"waits":[]`, `"waits":[{"reason":"owner","mover":"owner","node":"","detail":null}]`, 1)},
		{"forbidden fact", strings.Replace(valid, `"facts":[]`, `"facts":["clock"]`, 1)},
		{"no rule", strings.Replace(valid, `"add":[]`, `"add":[{"id":"w","kind":"work","seat":"build"}]`, 1)},
		{"nested unknown", strings.Replace(valid, `"add":[]`, `"add":[{"id":"w","kind":"work","bogus":true}]`, 1)},
		{"nested null", strings.Replace(valid, `"remove":[]`, `"remove":[null]`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeForeignResponse([]byte(tc.input)); err == nil {
				t.Fatalf("accepted %s", tc.input)
			}
		})
	}
	for _, input := range []string{
		`{"graph":{"item_id":"i","revision":0,"nodes":{}},"facts":{}}`,
	} {
		if _, err := DecodeForeignRequest([]byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []string{
		`{"graph":{"item_id":"i","revision":0,"nodes":{}},"facts":{"clock":1}}`,
		`{"graph":{"item_id":"i","revision":0,"nodes":{}},"facts":{"trunk_moved":null}}`,
		`{"graph":{"item_id":"i","revision":0,"nodes":null},"facts":{}}`,
		`{"graph":{"item_id":"i","revision":0,"nodes":{}},"facts":{"changed_document_paths":{"n":null}}}`,
	} {
		if _, err := DecodeForeignRequest([]byte(input)); err == nil {
			t.Fatalf("accepted request %s", input)
		}
	}
}

func TestForeignPolicyFactsRoundTrip(t *testing.T) {
	facts := Facts{
		BackendReopens: map[string]string{"closed": "soon"}, NextBackend: map[string]string{"build": "next"},
		SessionUnavailable: map[graphstore.NodeID]string{"n": "gone"}, RedChecks: map[string]string{"check": "mechanic"},
		RevertedLandings: map[graphstore.NodeID]string{"land": "reverted"}, ChangedDocumentPaths: map[graphstore.NodeID][]string{"design": {"docs/a.md"}},
		ItemsLanded: []string{"i"}, QuestionsAnswered: []string{"q"}, QueueEdges: []string{"dep"},
		IntakeFinding: "finding", OwnerRelease: "check", NoDocumentDeclares: true, JudgeRequested: true, TrunkMoved: true,
	}
	wire, err := json.Marshal(ForeignRequest{Graph: graphstore.NewGraph("i"), Facts: facts.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	request, err := DecodeForeignRequest(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(request.Facts.Facts(), facts) {
		t.Fatalf("round trip: %+v", request.Facts)
	}
}
