package pack_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr/pack"
)

func TestCredPackManifestRefusesLiteralSecret(t *testing.T) {
	raw := []byte("requires_credentials = [\"chart_api\"]\n\n[pack]\nname = \"leaky\"\nschema = 1\ndescription = \"ghp_abcdefghijklmnopqrstuvwxyz0123456789\"\n")
	_, err := pack.DecodeManifest("pack.toml", raw)
	if err == nil {
		t.Fatal("pack.toml with a literal token must be refused")
	}
}
