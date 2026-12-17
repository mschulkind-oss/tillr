package buildstamp_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/buildstamp"
)

func TestSupportArchiveCarriesRevisionAndExecBits(t *testing.T) {
	gz, err := gzip.NewReader(bytes.NewReader(buildstamp.SupportArchive()))
	if err != nil {
		t.Fatalf("support archive is not gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	modes := map[string]int64{}
	contents := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("support archive is not tar: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		modes[hdr.Name] = hdr.Mode
		contents[hdr.Name] = string(body)
	}
	if got, want := contents["tillr/buildstamp/support-revision"], buildstamp.SupportRevision()+"\n"; got != want {
		t.Fatalf("archived support-revision %q, want %q", got, want)
	}
	for _, name := range []string{"tillr-run/backends/pi/run-pi", "tillr-run/backends/claude/run-claude", "tillr-run/backends/agy/run-agy"} {
		mode, ok := modes[name]
		if !ok {
			t.Fatalf("archive lacks %s", name)
		}
		if mode&0o111 == 0 {
			t.Fatalf("%s archived without an executable bit: %o", name, mode)
		}
	}
	for name := range modes {
		if strings.Contains(name, "testdata/") {
			t.Fatalf("archive carries test fixture %s", name)
		}
	}
}
