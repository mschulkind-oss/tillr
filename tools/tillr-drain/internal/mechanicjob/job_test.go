package mechanicjob

import (
	"strings"
	"testing"
)

func TestSectionNamesEachFailureWithItsSliceAndLandings(t *testing.T) {
	t.Parallel()
	text := Section(Proof{Proved: "abcdef1234", Since: "1234567890", Landings: []string{"aaa1111 feat: x"}, Failures: []Failure{{Selector: "go-test:m:p:TestA", FirstLine: "boom", Output: "line1\nline2"}}})
	for _, want := range []string{"proof of abcdef1", "passed in the proof of 1234567", "Landing: aaa1111 feat: x", SelectorLabel + "go-test:m:p:TestA", "First line: boom", "line1\nline2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if !Covers(text, "go-test:m:p:TestA") || Covers(text, "go-test:m:p:Test") || Covers(text, "") {
		t.Fatal("Covers must match whole selector lines only")
	}
}

func TestAMassFailureIsBoundedButEveryTestIsNamed(t *testing.T) {
	t.Parallel()
	var fs []Failure
	for i := 0; i < 200; i++ {
		fs = append(fs, Failure{Selector: "go-test:m:p:T" + itoa(i), Output: strings.Repeat("x", 2000)})
	}
	text := Section(Proof{Proved: "abc", Failures: fs})
	if len(text) > MaxTextBytes+MaxOutputBytes+200*60 {
		t.Fatalf("text is %d bytes", len(text))
	}
	if !Covers(text, "go-test:m:p:T199") {
		t.Fatal("the last test must still be named")
	}
}

func TestAnOutputSliceIsCutToItsBounds(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("l\n", 100)
	got := Slice(long)
	if strings.Count(got, "\n") > MaxOutputLines+1 || !strings.Contains(got, "output cut") {
		t.Fatalf("slice: %q", got)
	}
}
