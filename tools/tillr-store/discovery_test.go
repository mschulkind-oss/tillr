package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/discovery"
)

func TestDiscoverySchemaAndDocs(t *testing.T) {
	want := tillrStoreSchema()
	var out, errBuf bytes.Buffer
	handled, code := tillrStoreDiscovery([]string{"__schema"}, &out, &errBuf)
	if !handled || code != 0 || errBuf.Len() != 0 || strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("__schema handled=%v code=%d err=%q", handled, code, errBuf.String())
	}
	var got discovery.Schema
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.SchemaVersion != discovery.SchemaVersion || got.Name != "tillr-store" || len(got.Commands) != len(want.Commands) || len(got.Commands) == 0 {
		t.Fatalf("unexpected schema: %+v", got)
	}
	for _, args := range [][]string{{"docs"}, {"docs", "--reference"}, {"docs", "--output", "json"}} {
		out.Reset()
		errBuf.Reset()
		handled, code := tillrStoreDiscovery(args, &out, &errBuf)
		if !handled || code != 0 || errBuf.Len() != 0 || strings.Contains(out.String(), "\x1b[") || !strings.Contains(out.String(), want.Commands[0].Name) {
			t.Fatalf("%v handled=%v code=%d err=%q out=%q", args, handled, code, errBuf.String(), out.String())
		}
	}
	if handled, _ := tillrStoreDiscovery([]string{"--help"}, &out, &errBuf); handled {
		t.Fatal("--help must not be handled by discovery")
	}
}
