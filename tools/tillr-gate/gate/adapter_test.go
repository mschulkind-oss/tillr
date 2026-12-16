package gate

import "testing"

func TestTestIDKeyRoundTrip(t *testing.T) {
	cases := []struct {
		id   TestID
		want string
	}{
		{TestID{Adapter: "go-test", Suite: "tools/tillr-gate/gate", Case: []string{"TestX"}}, "go-test:tools/tillr-gate/gate:TestX"},
		{TestID{Adapter: "vitest", Suite: "web/a.test.ts", Case: []string{"describe block", "it works"}}, `test:{"adapter":"vitest","suite":"web/a.test.ts","case":["describe block","it works"]}`},
		{TestID{Adapter: "go-test", Suite: "p", Case: []string{"TestX", "sub"}}, "go-test:p:TestX/sub"},
		{TestID{Adapter: "go-test", Suite: "tools/tillr-drain:github.com/x/drain", Case: []string{"TestX"}}, "go-test:tools/tillr-drain:github.com/x/drain:TestX"},
		{TestID{Adapter: "go-test", Suite: "p", Case: []string{"A:B"}}, `test:{"adapter":"go-test","suite":"p","case":["A:B"]}`},
		{TestID{Adapter: "go-test", Suite: "p", Case: []string{"TestX"}, Variant: "race"}, `test:{"adapter":"go-test","suite":"p","case":["TestX"],"variant":"race"}`},
	}
	for _, c := range cases {
		got := FormatTestKey(c.id)
		if got != c.want {
			t.Fatalf("FormatTestKey(%+v) = %q, want %q", c.id, got, c.want)
		}
		back, err := ParseTestKey(got)
		if err != nil {
			t.Fatalf("ParseTestKey(%q): %v", got, err)
		}
		if FormatTestKey(back) != got {
			t.Fatalf("round trip of %q gave %q", got, FormatTestKey(back))
		}
	}
}

func TestParseTestKeyRefusesNonCanonical(t *testing.T) {
	for _, key := range []string{
		"", "go-test:", "go-test:p", "go-test:p:", "go-test:p:TestX//sub", "bogus:x",
		`test:{"adapter":"go-test","suite":"p","case":["TestX"]}`,
		`test:{"adapter":"go-test","suite":"p","case":["TestX"]}   `,
		`test:{"adapter":"go-test","suite":"p","case":[]}`,
	} {
		if _, err := ParseTestKey(key); err == nil {
			t.Fatalf("ParseTestKey(%q) accepted a non-canonical key", key)
		}
	}
}

func TestValidFailureKind(t *testing.T) {
	for _, k := range FailureKinds {
		if !ValidFailureKind(k) {
			t.Fatalf("%s should be valid", k)
		}
	}
	if ValidFailureKind("oops") {
		t.Fatal("oops should not be a failure kind")
	}
}
