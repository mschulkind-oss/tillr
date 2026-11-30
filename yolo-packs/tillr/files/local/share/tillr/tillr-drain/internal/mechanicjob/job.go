package mechanicjob

import (
	"strings"
)

const (
	// SelectorLabel starts the line that names one disabled test in a job's text.
	SelectorLabel = "Disabled test: "

	// MaxOutputLines and MaxOutputBytes bound one test's output slice in the job text.
	MaxOutputLines = 40
	MaxOutputBytes = 3000
	// MaxTextBytes bounds everything one proof adds to a job. A test past the bound is
	// still named, with its first line, so a mass failure cannot bloat the item.
	MaxTextBytes = 30000
	// MaxLandings bounds the landings listed for one proof.
	MaxLandings = 30
)

// Failure is one test the proof disabled.
type Failure struct {
	Selector  string
	FirstLine string
	Output    string
}

// Proof states what one trunk proof found, for the job that will cover it.
type Proof struct {
	// Proved is the commit the proof ran.
	Proved string
	// Since is the proved commit of the last proof that passed; empty when none is known.
	Since string
	// Landings lists the first-parent landings in Since..Proved, one line each, newest first.
	Landings []string
	Failures []Failure
}

// Section words the proof's evidence for a job: the proved commit, the landings since each
// failing test last passed, and each failure's selector, first line and output slice.
func Section(p Proof) string {
	var b strings.Builder
	b.WriteString("The trunk proof of " + short(p.Proved) + " disabled these failed tests and listed them in the tracked disabled list. Decide for each whether to fix it in your own change, hand it to the item that caused it, revert a landing, or repair a flaky test, and remove its entry in the commit that fixes it")
	if p.Since != "" {
		b.WriteString(". Every one passed in the proof of " + short(p.Since) + ", so the landings since then are the suspects")
	} else {
		b.WriteString(". No earlier proof is known, so the landings since the last pass cannot be named")
	}
	b.WriteString(":")
	for _, l := range limit(p.Landings, MaxLandings) {
		b.WriteString("\nLanding: " + l)
	}
	if extra := len(p.Landings) - MaxLandings; extra > 0 {
		b.WriteString("\nLanding: and " + itoa(extra) + " more")
	}
	for _, f := range p.Failures {
		b.WriteString(failure(f, b.Len() < MaxTextBytes))
	}
	return b.String()
}

// Extension words a repeat: the same job's tests failed again in a later proof before their
// entries were removed, so the job gains the new proof's evidence and no second job opens.
func Extension(p Proof) string {
	var b strings.Builder
	b.WriteString("The trunk proof of " + short(p.Proved) + " disabled these again")
	if p.Since != "" {
		b.WriteString(" (last passed in the proof of " + short(p.Since) + ")")
	}
	b.WriteString(":")
	for _, l := range limit(p.Landings, MaxLandings) {
		b.WriteString("\nLanding: " + l)
	}
	for _, f := range p.Failures {
		b.WriteString(failure(f, b.Len() < MaxTextBytes))
	}
	return b.String()
}

func failure(f Failure, withOutput bool) string {
	var b strings.Builder
	b.WriteString("\n" + SelectorLabel + f.Selector)
	if f.FirstLine != "" {
		b.WriteString("\nFirst line: " + f.FirstLine)
	}
	if out := Slice(f.Output); withOutput && out != "" {
		b.WriteString("\nOutput:\n" + out + "\nEnd of output")
	}
	return b.String()
}

// Covers answers whether a job's text already names selector.
func Covers(text, selector string) bool {
	if selector == "" {
		return false
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, SelectorLabel) && strings.TrimSpace(strings.TrimPrefix(line, SelectorLabel)) == selector {
			return true
		}
	}
	return false
}

// Slice keeps the head of one test's output within the per-test bounds.
func Slice(out string) string {
	out = strings.TrimSpace(out)
	lines := strings.Split(out, "\n")
	if len(lines) > MaxOutputLines {
		lines = append(lines[:MaxOutputLines], "... output cut")
	}
	out = strings.Join(lines, "\n")
	if len(out) > MaxOutputBytes {
		out = out[:MaxOutputBytes] + "\n... output cut"
	}
	return out
}

func limit(in []string, n int) []string {
	if len(in) > n {
		return in[:n]
	}
	return in
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

// LandingsNote words the landings since the last proof that passed, for a job filed for a
// failure that names no test.
func LandingsNote(since, proved string, landings []string) string {
	if since == "" {
		return "No earlier proof is known, so the landings since the last pass cannot be named"
	}
	var b strings.Builder
	b.WriteString("The last proof that passed was of " + short(since) + ", so the landings since then up to " + short(proved) + " are the suspects:")
	for _, l := range limit(landings, MaxLandings) {
		b.WriteString("\nLanding: " + l)
	}
	if extra := len(landings) - MaxLandings; extra > 0 {
		b.WriteString("\nLanding: and " + itoa(extra) + " more")
	}
	return b.String()
}
