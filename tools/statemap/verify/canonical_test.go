package verify

import (
	"strings"
	"testing"
)

func TestLoadCanonicalLocalSingleFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "job_queue.sm", nonGoSampleSpec)
	machines, err := LoadCanonical(root, "", nil)
	if err != nil {
		t.Fatalf("local mode: %v", err)
	}
	if len(machines) != 1 || machines[0].Name != "job_queue" {
		t.Fatalf("local mode loaded %d machines", len(machines))
	}
}

func TestLoadCanonicalHonorsRootsAndExcludes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "canon/job_queue.sm", nonGoSampleSpec)
	writeTestFile(t, root, "mirror/job_queue.sm", nonGoSampleSpec)
	writeTestFile(t, root, ".statemap.json", `{"roots":["canon"]}`)
	machines, err := LoadCanonical(root, "", nil)
	if err != nil {
		t.Fatalf("roots mode: %v", err)
	}
	if len(machines) != 1 {
		t.Fatalf("roots mode loaded %d machines, want 1", len(machines))
	}

	writeTestFile(t, root, ".statemap.json", `{"exclude":["mirror"]}`)
	if machines, err = LoadCanonical(root, "", nil); err != nil || len(machines) != 1 {
		t.Fatalf("exclude mode: %d machines, err %v", len(machines), err)
	}

	writeTestFile(t, root, ".statemap.json", `{}`)
	if _, err = LoadCanonical(root, "", []string{"mirror/"}); err != nil {
		t.Fatalf("extra exclude: %v", err)
	}
	if _, err = LoadCanonical(root, "", nil); err == nil || !strings.Contains(err.Error(), "duplicate canonical machine") {
		t.Fatalf("unexcluded mirror must be a duplicate canonical machine, got %v", err)
	}
}

func TestDuplicateCanonicalNamesRejectedByVerifierAndLoader(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "a/job_queue.sm", nonGoSampleSpec)
	writeTestFile(t, root, "b/job_queue.sm", nonGoSampleSpec)
	if _, err := LoadCanonical(root, "", nil); err == nil || !strings.Contains(err.Error(), "duplicate canonical machine") {
		t.Fatalf("loader accepted duplicate names: %v", err)
	}
	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range res.Findings {
		if strings.Contains(f.Message, "duplicate canonical machine") {
			found = true
		}
	}
	if res.OK || !found {
		t.Fatalf("verifier did not report duplicate names: %+v", res.Findings)
	}
}
