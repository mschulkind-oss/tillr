package vantage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReviewAdapter isolates Vantage-specific reply delivery and Observatory link
// formatting behind one seam without ever checking or assuming reachability.
type ReviewAdapter struct {
	BaseURL string
}

// DeliverReplies atomically writes body to <root>/.vantage/inbox/<itemID>.jsonl.
func (ReviewAdapter) DeliverReplies(root, itemID, body string) error {
	if strings.TrimSpace(root) == "" {
		return fmt.Errorf("deliver replies: root is required")
	}
	if strings.TrimSpace(itemID) == "" || strings.ContainsAny(itemID, "/\\") {
		return fmt.Errorf("deliver replies: invalid item id %q", itemID)
	}
	dir := filepath.Join(root, ".vantage", "inbox")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tillr-*.writing")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err = tmp.WriteString(body); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmpPath, filepath.Join(dir, itemID+".jsonl")); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = directory.Sync()
	directory.Close()
	return err
}

// QuestionLink formats an Observatory URL for doc (and optional questionID or
// anchor) from BaseURL without checking or assuming reachability.
func (a ReviewAdapter) QuestionLink(doc, questionID string) string {
	base := strings.TrimRight(strings.TrimSpace(a.BaseURL), "/")
	if base == "" {
		return ""
	}
	document := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(doc)), "/")
	if document == "" {
		return ""
	}
	anchor := strings.TrimPrefix(strings.TrimSpace(questionID), "#")
	if anchor == "" {
		return base + "/#/" + document
	}
	return base + "/#/" + document + "#" + anchor
}
