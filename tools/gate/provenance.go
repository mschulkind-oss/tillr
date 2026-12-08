package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The provenance check enforces decision-provenance rules D-PR1, D-PR2 and D-PR3
// (docs/tillr/decision-provenance-review.md) over the Markdown files under docs/ that
// a change touches:
//
//   - an added Decision Ledger row that attributes a decision to the owner carries a
//     quotation and an ISO date;
//   - a question closed or answered in the change has a quoted, dated ledger row (or
//     inline answer) in the head, unless its ledger row marks it withdrawn or superseded;
//   - a document whose ledger holds designer's decisions never says "Needs your ruling:
//     None" without disclosing them, and is never titled a ruling.

const provenanceDocsPrefix = "docs/"

var (
	provenanceQuoteRe     = regexp.MustCompile(`"[^"\n]+"|“[^”\n]+”`)
	provenanceDateRe      = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	provenanceDirectiveRe = regexp.MustCompile(`<!--\s*vantage:\s*(?:question|oq)\b[^>]*?\bid=["']?([A-Za-z0-9_.-]+)`)
	provenanceNeedsRe     = regexp.MustCompile(`(?i)^\s*\*\*Needs your ruling:\*\*\s*(.*)$`)
	provenanceEmptyRe     = regexp.MustCompile(`(?i)^(?:none|nothing|no open questions)`)
	provenanceCountRe     = regexp.MustCompile(`(?i)\d|\b(?:one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b|\bD-[A-Za-z]+\d`)
	provenanceRulingRe    = regexp.MustCompile(`(?i)\brulings?\b`)
	provenanceItemStartRe = regexp.MustCompile(`^\s*\d+\.\s`)
)

var provenanceExplicitOwner = []string{"owner ruling", "owner's ruling", "ruled by the owner"}
var provenanceMarked = []string{"designer's decision", "designer decision", "operator request", "withdrawn", "superseded"}
var provenanceExempt = []string{"the owner may overturn", "awaits owner"}

func provenanceNorm(s string) string {
	s = strings.ReplaceAll(s, "’", "'")
	s = strings.ReplaceAll(s, "\u2018", "'")
	return strings.ToLower(s)
}

func provenanceContainsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// fencedMask reports, per line, whether the line sits inside a fenced code block.
func fencedMask(lines []string) []bool {
	inside := make([]bool, len(lines))
	fenced := false
	for i, l := range lines {
		inside[i] = fenced
		trimmed := strings.TrimLeft(l, " \t\v\f\r")
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
		}
	}
	return inside
}

// ledgerRow is one table row inside a Decision Ledger section.
type ledgerRow struct {
	number int
	text   string
	first  string
}

func ledgerRows(lines []string) []ledgerRow {
	inside := fencedMask(lines)
	var rows []ledgerRow
	inLedger := false
	for i, l := range lines {
		if inside[i] {
			continue
		}
		if strings.HasPrefix(l, "## ") {
			inLedger = strings.TrimSpace(strings.TrimPrefix(l, "## ")) == "Decision Ledger"
			continue
		}
		if !inLedger {
			continue
		}
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(t, "|"), "|")
		if strings.Trim(strings.Join(cells, ""), " :-") == "" {
			continue
		}
		rows = append(rows, ledgerRow{number: i + 1, text: t, first: strings.TrimSpace(cells[0])})
	}
	return rows
}

func attributesToOwner(row string) bool {
	n := provenanceNorm(row)
	if provenanceContainsAny(n, provenanceExplicitOwner) {
		return true
	}
	if provenanceContainsAny(n, provenanceMarked) {
		return false
	}
	for _, e := range provenanceExempt {
		n = strings.ReplaceAll(n, e, "")
	}
	return strings.Contains(n, "ruled") || strings.Contains(n, "owner")
}

func hasQuoteAndDate(s string) bool {
	return provenanceQuoteRe.MatchString(s) && provenanceDateRe.MatchString(s)
}

func isIDWordChar(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func idInCell(cell, id string) bool {
	if id == "" {
		return true
	}
	for start := 0; start <= len(cell)-len(id); {
		idx := strings.Index(cell[start:], id)
		if idx < 0 {
			return false
		}
		pos := start + idx
		leftOK := pos == 0 || !isIDWordChar(cell[pos-1])
		rightOK := pos+len(id) == len(cell) || !isIDWordChar(cell[pos+len(id)])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}

func provenanceBatchBlobs(root, base, head string, paths []string) (map[string]string, error) {
	specs := make([]string, 0, len(paths)*2)
	var stdinBuf bytes.Buffer
	for _, p := range paths {
		h := head + ":" + p
		b := base + ":" + p
		specs = append(specs, h, b)
		stdinBuf.WriteString(h)
		stdinBuf.WriteByte('\n')
		stdinBuf.WriteString(b)
		stdinBuf.WriteByte('\n')
	}
	cmd := exec.Command(gitExecutable(), "-C", root, "cat-file", "--batch")
	cmd.Stdin = &stdinBuf
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git cat-file --batch failed"
		}
		return nil, errors.New(msg)
	}
	out := make(map[string]string, len(specs))
	r := bufio.NewReader(&stdout)
	for _, spec := range specs {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("read cat-file header for %s: %w", spec, err)
		}
		header = strings.TrimSuffix(header, "\n")
		if strings.HasSuffix(header, " missing") {
			continue
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected cat-file header %q", header)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid cat-file size %q: %w", fields[2], err)
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, fmt.Errorf("read blob %s: %w", spec, err)
		}
		if nl, err := r.ReadByte(); err != nil || nl != '\n' {
			return nil, fmt.Errorf("read blob %s trailing newline: %v", spec, err)
		}
		if fields[1] == "blob" {
			out[spec] = string(data)
		}
	}
	return out, nil
}

// questionState records, per question id, whether the document holds its directive and whether
// the answer block has been filled in, with the answer text.
type questionState struct {
	answered bool
	answer   string
}

func parseQuestions(text string) map[string]questionState {
	lines := splitLines(text)
	inside := fencedMask(lines)
	type start struct {
		id   string
		line int
	}
	var starts []start
	for i, l := range lines {
		if inside[i] {
			continue
		}
		if m := provenanceDirectiveRe.FindStringSubmatch(l); m != nil {
			starts = append(starts, start{m[1], i})
		}
	}
	out := make(map[string]questionState)
	for k, s := range starts {
		end := len(lines)
		if k+1 < len(starts) {
			end = starts[k+1].line
		}
		answerAt := -1
		for i := s.line + 1; i < end; i++ {
			if inside[i] {
				continue
			}
			if strings.HasPrefix(lines[i], "#") || (i > s.line+1 && provenanceItemStartRe.MatchString(lines[i])) {
				end = i
				break
			}
			if strings.Contains(lines[i], "**Answer:**") && answerAt < 0 {
				answerAt = i
			}
		}
		st := questionState{}
		if answerAt >= 0 {
			var parts []string
			rest := strings.TrimSpace(strings.SplitN(lines[answerAt], "**Answer:**", 2)[1])
			if rest != "" {
				parts = append(parts, rest)
			}
			for i := answerAt + 1; i < end; i++ {
				c := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[i]), ">"))
				if c != "" {
					parts = append(parts, c)
				}
			}
			st.answer = strings.Join(parts, "\n")
			st.answered = st.answer != "" && !strings.Contains(st.answer, "_(empty")
		}
		out[s.id] = st
	}
	return out
}

func provenanceFindings(root, base, head string, docs []string) ([]string, error) {
	var paths []string
	for _, p := range docs {
		if strings.HasPrefix(p, provenanceDocsPrefix) && strings.HasSuffix(p, ".md") {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	sort.Strings(paths)
	var (
		added    map[string][]int
		addedErr error
		blobs    map[string]string
		blobsErr error
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		added, addedErr = addedMarkdownLines(root, base, head, paths)
	}()
	go func() {
		defer wg.Done()
		blobs, blobsErr = provenanceBatchBlobs(root, base, head, paths)
	}()
	wg.Wait()
	if addedErr != nil {
		return nil, addedErr
	}
	if blobsErr != nil {
		return nil, blobsErr
	}
	var findings []string
	for _, p := range paths {
		headText := blobs[head+":"+p]
		if headText == "" {
			continue
		}
		baseText := blobs[base+":"+p]
		lines := splitLines(headText)
		inside := fencedMask(lines)
		addedSet := make(map[int]bool)
		for _, n := range added[p] {
			addedSet[n] = true
		}
		rows := ledgerRows(lines)

		// c2: owner-attributed ledger rows need a quotation and a date.
		designerRows := 0
		for _, r := range rows {
			if strings.Contains(provenanceNorm(r.text), "designer's decision") || strings.Contains(provenanceNorm(r.text), "designer decision") {
				designerRows++
			}
			if addedSet[r.number] && attributesToOwner(r.text) && !hasQuoteAndDate(r.text) {
				findings = append(findings, fmt.Sprintf(
					"%s:%d: decision ledger row attributes a decision to the owner without a quotation and an ISO date (D-PR1, D-PR3); quote the owner's words and date them, or mark the row designer's decision -- %s",
					p, r.number, r.text))
			}
		}

		// c3: a question removed or answered needs a quoted, dated record in the head.
		baseQ := parseQuestions(baseText)
		headQ := parseQuestions(headText)
		ids := make([]string, 0, len(baseQ))
		for id := range baseQ {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			bq := baseQ[id]
			hq, kept := headQ[id]
			closed := !kept || (!bq.answered && hq.answered)
			if !closed {
				continue
			}
			ok := kept && hq.answered && hasQuoteAndDate(hq.answer)
			for _, r := range rows {
				if !idInCell(r.first, id) {
					continue
				}
				n := provenanceNorm(r.text)
				if hasQuoteAndDate(r.text) {
					ok = true
				}
				if (strings.Contains(n, "withdrawn") || strings.Contains(n, "superseded")) && !provenanceContainsAny(n, provenanceExplicitOwner) {
					ok = true
				}
			}
			if !ok {
				findings = append(findings, fmt.Sprintf(
					"%s: %s: question closed or answered without a quotation and an ISO date in its Decision Ledger row or inline answer, and not marked withdrawn or superseded (OQ-PR22, D-PR3)",
					p, id))
			}
		}

		// c4: designer's decisions are disclosed beside "Needs your ruling: None".
		if designerRows == 0 {
			continue
		}
		fmEnd := -1
		if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
			for i := 1; i < len(lines); i++ {
				if strings.TrimSpace(lines[i]) == "---" {
					fmEnd = i
					break
				}
			}
		}
		for i, l := range lines {
			number := i + 1
			if !addedSet[number] {
				continue
			}
			if fmEnd >= 0 && i < fmEnd {
				if strings.HasPrefix(l, "title:") && provenanceRulingRe.MatchString(l) {
					findings = append(findings, fmt.Sprintf(
						"%s:%d: title calls a document that holds designer's decisions a ruling (D-PR2, D-PR3) -- %s", p, number, strings.TrimSpace(l)))
				}
				continue
			}
			if inside[i] {
				continue
			}
			if strings.HasPrefix(l, "# ") && provenanceRulingRe.MatchString(l) {
				findings = append(findings, fmt.Sprintf(
					"%s:%d: heading calls a document that holds designer's decisions a ruling (D-PR2, D-PR3) -- %s", p, number, strings.TrimSpace(l)))
				continue
			}
			if m := provenanceNeedsRe.FindStringSubmatch(l); m != nil && provenanceEmptyRe.MatchString(strings.TrimSpace(m[1])) {
				n := provenanceNorm(l)
				disclosed := (strings.Contains(n, "designer's decision") || strings.Contains(n, "designer decision")) && provenanceCountRe.MatchString(l)
				if !disclosed {
					findings = append(findings, fmt.Sprintf(
						"%s:%d: \"Needs your ruling\" says none without disclosing the designer's decisions in the ledger (D-PR2, D-PR3); name them with a count or D- identifiers -- %s",
						p, number, strings.TrimSpace(l)))
				}
			}
		}
	}
	return findings, nil
}
