package extract

import (
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-run/run"
)

func init() {
	// A child's cost estimate comes from the same pricing table as a parent's.
	run.ChildCostEstimator = EstimateModelCostUSD
}

// ParentCalls counts the parent session's own `read` calls and its shell calls that are
// neither document checks nor git bookkeeping, from a Pi or Claude stream. Each tool call
// is counted once by id, however many stream records repeat it, and Claude records that
// carry a parent_tool_use_id (a subagent's own messages) are not the parent's.
func ParentCalls(records []map[string]any) (reads, search int64) {
	seen := map[string]struct{}{}
	count := func(block map[string]any) {
		kind, _ := asString(block["type"])
		if kind != "toolCall" && kind != "tool_use" {
			return
		}
		if id, _ := asString(block["id"]); id != "" {
			if _, dup := seen[id]; dup {
				return
			}
			seen[id] = struct{}{}
		}
		name, _ := asString(block["name"])
		args := asMap(block["arguments"])
		if args == nil {
			args = asMap(block["input"])
		}
		switch strings.ToLower(name) {
		case "read":
			reads++
		case "bash", "shell":
			command, _ := asString(args["command"])
			if IsSearchShellCommand(command) {
				search++
			}
		}
	}
	scan := func(message map[string]any) {
		if role, _ := asString(message["role"]); role != "assistant" {
			return
		}
		blocks, _ := message["content"].([]any)
		for _, raw := range blocks {
			if block := asMap(raw); block != nil {
				count(block)
			}
		}
	}
	for _, record := range records {
		if parent, _ := asString(record["parent_tool_use_id"]); parent != "" {
			continue
		}
		if message := asMap(record["message"]); message != nil {
			scan(message)
		}
		if messages, ok := record["messages"].([]any); ok {
			for _, raw := range messages {
				if message := asMap(raw); message != nil {
					scan(message)
				}
			}
		}
	}
	return reads, search
}

var shellSegmentSplit = regexp.MustCompile(`&&|\|\||;|\||\n`)

// checkCommandPrefixes are the shell commands that check or record the parent's own work:
// the document checker, the fast document gate checks, and git status, diff, add, commit, and hash-object.
var checkCommandPrefixes = []string{
	"uvx vantage-check", "vantage-check", "tillr-gate", "tools/gate/repo-gate",
	"go run -C tools/tillr-gate", "go run -C tools/tillr ./cmd/tillr-docs-check",
	"just fast-checks", "just format", "just pack-sync",
	"git status", "git diff", "git add", "git commit", "git hash-object",
}

// IsSearchShellCommand reports whether a shell command counts toward the parent's
// non-check shell calls. A compound command is a check only when every part is a check
// (or a `cd`, which names no work of its own).
func IsSearchShellCommand(command string) bool {
	counted := false
	for _, part := range shellSegmentSplit.Split(command, -1) {
		part = strings.TrimSpace(part)
		if part == "" || part == "cd" || strings.HasPrefix(part, "cd ") {
			continue
		}
		check := false
		for _, prefix := range checkCommandPrefixes {
			if part == prefix || strings.HasPrefix(part, prefix+" ") {
				check = true
				break
			}
		}
		if !check {
			counted = true
		}
	}
	return counted
}
