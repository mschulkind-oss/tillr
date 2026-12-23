package run

import "testing"

func TestWithGitConfigEntryRejectsMalformedCount(t *testing.T) {
	env := []string{"GIT_CONFIG_COUNT=many", "PATH=/bin"}
	if _, err := withGitConfigEntry(env, "gc.auto", "0"); err == nil {
		t.Fatal("malformed GIT_CONFIG_COUNT accepted; want refusal")
	}
}

func TestWithGitConfigEntryAcceptsGitValidCount(t *testing.T) {
	for _, raw := range []string{" 1", "\t1", "+1"} {
		env := []string{"GIT_CONFIG_COUNT=" + raw, "PATH=/bin"}
		got, err := withGitConfigEntry(env, "gc.auto", "0")
		if err != nil {
			t.Fatalf("GIT_CONFIG_COUNT=%q refused: %v", raw, err)
		}
		if v := lookupEnvValue(got, "GIT_CONFIG_COUNT"); v != "2" {
			t.Fatalf("GIT_CONFIG_COUNT=%q became %q; want 2", raw, v)
		}
		if v := lookupEnvValue(got, "GIT_CONFIG_KEY_1"); v != "gc.auto" {
			t.Fatalf("GIT_CONFIG_COUNT=%q: KEY_1=%q; want gc.auto", raw, v)
		}
	}
}
