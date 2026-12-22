package pihelper

import (
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"
)

// LandingResultDelivered reports whether the Pi JSONL transcript at path, written by the
// session sessionID, holds the tool result for callID on its active branch: the chain of
// parentId links from the last entry back to the root. A result on an abandoned branch does
// not count, and neither does a transcript whose session header names another session.
// A compaction entry on the active branch is not a stop: pi keeps the entries it summarizes
// in the file and links the kept entries through the compaction's parentId, so the walk
// continues across it and the delivery evidence survives a compacted restart.
func LandingResultDelivered(path, callID, sessionID string) bool {
	if callID == "" || sessionID == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	lines := splitLines(string(raw))
	if len(lines) == 0 {
		return false
	}
	entries := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil || obj == nil {
			return false
		}
		entries = append(entries, obj)
	}
	if typ, _ := entries[0]["type"].(string); typ != "session" {
		return false
	}
	if id, _ := entries[0]["id"].(string); id != sessionID {
		return false
	}
	byID := make(map[string]map[string]any, len(entries)-1)
	leaf := ""
	for _, entry := range entries[1:] {
		id, ok := entry["id"].(string)
		if !ok || id == "" {
			return false
		}
		if _, dup := byID[id]; dup {
			return false
		}
		byID[id] = entry
		leaf = id
	}
	resultSeen := false
	visited := make(map[string]struct{})
	for leaf != "" {
		entry, ok := byID[leaf]
		if !ok {
			return false
		}
		if _, seen := visited[leaf]; seen {
			return false
		}
		visited[leaf] = struct{}{}
		typ, _ := entry["type"].(string)
		if typ == "message" {
			msg, _ := entry["message"].(map[string]any)
			role, _ := msg["role"].(string)
			switch role {
			case "toolResult":
				if tcID, _ := msg["toolCallId"].(string); tcID == callID {
					resultSeen = true
				}
			case "assistant":
				if content, ok := msg["content"].([]any); ok && resultSeen && hasToolCall(content, callID) {
					return true
				}
			}
		}
		parent, _ := entry["parentId"].(string)
		leaf = strings.TrimSpace(parent)
	}
	return false
}
