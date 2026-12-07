// Package intake implements the inbound ticket intake engine for tillr-bridge:
// watch/list cursor loops, echo suppression, 3-layer deduplication, request/idea/triage
// routing, and atomic item + link + triaged-outbox persistence (D-ETB3, D-ETB4).
package intake

import (
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-item/item"
)

// Door constants for inbound ticket routing (D-ETB4).
const (
	DoorRequest = "request"
	DoorIdea    = "idea"
	DoorTriage  = "triage"
)

// ResolveDoor deterministically selects the intake door ("request", "idea", or "triage")
// for an inbound ExternalTicket per D-ETB4.
func ResolveDoor(t contract.ExternalTicket, defaultDoor string) string {
	for _, lbl := range t.Labels {
		switch strings.ToLower(strings.TrimSpace(lbl)) {
		case "tillr:request":
			return DoorRequest
		case "tillr:idea":
			return DoorIdea
		}
	}
	switch strings.ToLower(strings.TrimSpace(t.Kind)) {
	case "bug", "task", "defect", "fix":
		return DoorRequest
	case "idea", "rfc", "proposal", "feature", "design":
		return DoorIdea
	}
	switch strings.ToLower(strings.TrimSpace(defaultDoor)) {
	case DoorRequest:
		return DoorRequest
	case DoorTriage:
		return DoorTriage
	default:
		return DoorIdea
	}
}

// SanitizeTitle returns a single-line title safe for item.RequestFiling (no newlines or "{{").
func SanitizeTitle(bridgeName string, t contract.ExternalTicket) string {
	s := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "{{", "{ {").Replace(t.Title)
	s = strings.TrimSpace(s)
	if s == "" {
		return fmt.Sprintf("%s %s", bridgeName, t.ExternalID)
	}
	return s
}

// ComposeWords builds the verbatim request/idea words for an inbound ticket and its comments,
// capping the result at item.MaxIdeaWords (256 KiB) by truncating oldest non-root comments
// with an explicit notice (or truncating the body if needed).
func ComposeWords(bridgeName string, t contract.ExternalTicket, comments []contract.ExternalComment, reopenedFromItemID, landedSHA string) []byte {
	var hdr strings.Builder
	title := strings.TrimSpace(t.Title)
	if title == "" {
		title = fmt.Sprintf("%s %s", bridgeName, t.ExternalID)
	}
	fmt.Fprintf(&hdr, "# %s (%s:%s)\n\n", title, bridgeName, t.ExternalID)
	if t.Project != "" {
		fmt.Fprintf(&hdr, "- Project: %s\n", t.Project)
	}
	if t.URL != "" {
		fmt.Fprintf(&hdr, "- URL: %s\n", t.URL)
	}
	if t.Reporter != "" {
		fmt.Fprintf(&hdr, "- Reporter: %s\n", t.Reporter)
	}
	if t.Kind != "" {
		fmt.Fprintf(&hdr, "- Kind: %s\n", t.Kind)
	}
	if reopenedFromItemID != "" {
		if landedSHA != "" {
			fmt.Fprintf(&hdr, "- Reopened follow-up for: %s (landed commit %s)\n", reopenedFromItemID, landedSHA)
		} else {
			fmt.Fprintf(&hdr, "- Reopened follow-up for: %s\n", reopenedFromItemID)
		}
	}
	hdr.WriteString("\n")

	body := strings.TrimSpace(t.Body)
	if body == "" {
		body = "(no description)"
	}

	commentBlocks := make([]string, 0, len(comments))
	for _, c := range comments {
		commentBlocks = append(commentBlocks, formatComment(c))
	}

	full := renderWords(hdr.String(), body, commentBlocks, 0)
	if len(full) <= item.MaxIdeaWords {
		return []byte(full)
	}

	// Truncate oldest non-root comments (keep index 0 as root if present, drop from index 1..k).
	if len(commentBlocks) > 1 {
		root := commentBlocks[0]
		rest := commentBlocks[1:]
		for drop := 1; drop <= len(rest); drop++ {
			kept := append([]string{root}, rest[drop:]...)
			cand := renderWords(hdr.String(), body, kept, drop)
			if len(cand) <= item.MaxIdeaWords {
				return []byte(cand)
			}
		}
		// Even keeping only root exceeded 256 KiB; drop root too.
		cand := renderWords(hdr.String(), body, nil, len(commentBlocks))
		if len(cand) <= item.MaxIdeaWords {
			return []byte(cand)
		}
	} else if len(commentBlocks) == 1 {
		cand := renderWords(hdr.String(), body, nil, 1)
		if len(cand) <= item.MaxIdeaWords {
			return []byte(cand)
		}
	}

	// Body alone (plus header) exceeds 256 KiB; truncate body.
	notice := "\n\n[... body truncated to stay within 256 KiB limit ...]\n"
	prefix := hdr.String()
	budget := item.MaxIdeaWords - len(prefix) - len(notice)
	if budget < 0 {
		budget = 0
	}
	if budget > len(body) {
		budget = len(body)
	}
	// Ensure we don't split a UTF-8 rune.
	truncated := truncateUTF8(body, budget)
	out := prefix + truncated + notice
	if len(out) > item.MaxIdeaWords {
		out = truncateUTF8(out, item.MaxIdeaWords)
	}
	return []byte(out)
}

func formatComment(c contract.ExternalComment) string {
	ts := ""
	if !c.CreatedAt.IsZero() {
		ts = " at " + c.CreatedAt.UTC().Format(time.RFC3339)
	}
	actor := c.Actor
	if actor == "" {
		actor = "unknown"
	}
	return fmt.Sprintf("### Comment %s by %s%s\n\n%s\n", c.CommentID, actor, ts, strings.TrimSpace(c.Body))
}

func renderWords(header, body string, comments []string, dropped int) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(body)
	b.WriteString("\n")
	if dropped > 0 || len(comments) > 0 {
		b.WriteString("\n## Comments\n\n")
		if dropped > 0 {
			fmt.Fprintf(&b, "[... %d older comments truncated to stay within 256 KiB limit ...]\n\n", dropped)
		}
		for _, c := range comments {
			b.WriteString(c)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && (s[maxBytes]&0xc0) == 0x80 {
		maxBytes--
	}
	return s[:maxBytes]
}
