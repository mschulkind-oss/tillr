package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	if err := definition.RegisterOccupiedStatesChecker("test-fixture", func(*store.Reader, definition.Definition) ([]string, error) {
		return nil, nil
	}); err != nil {
		panic(err)
	}
}

func TestWaitingDefinitionHeader(t *testing.T) {
	h := newServeHarness(t)
	bin := builtViewBinary(t)
	for _, custom := range []bool{false, true} {
		name := definition.GitLandingName
		if custom {
			s, err := store.Open(context.Background(), h.store, true)
			if err != nil {
				t.Fatal(err)
			}
			d, err := definition.GitLanding()
			if err != nil {
				t.Fatal(err)
			}
			d.Name = "findings"
			name = d.Name
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := definition.Set(context.Background(), s, raw); err != nil {
				t.Fatal(err)
			}
			s.Close()
		}
		out, err := exec.Command(bin, "waiting", "--history", "--store", h.store).Output()
		if err != nil || !strings.HasPrefix(string(out), "definition: "+name+"\n") {
			t.Fatalf("header: %v %s", err, out)
		}
	}
}
