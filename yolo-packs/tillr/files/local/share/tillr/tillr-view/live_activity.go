package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// liveActivityTailBytes bounds how much of a lane log is read to find its current activity.
const liveActivityTailBytes = 32 << 10

// liveActivity is what a lane's pi stream log says the worker is doing right now.
type liveActivity struct {
	// State is "tool", "streaming", "thinking", or "waiting"; empty when unknown.
	State string
	// Tool and Target describe the most recent tool call, running or finished.
	Tool   string
	Target string
}

type activityEvent struct {
	Type     string `json:"type"`
	ToolName string `json:"toolName"`
	Args     struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		File    string `json:"file_path"`
		Pattern string `json:"pattern"`
	} `json:"args"`
	AssistantMessageEvent struct {
		Type string `json:"type"`
	} `json:"assistantMessageEvent"`
}

// readLiveActivity reads only the tail of a pi stream log. Unreadable logs give a zero value.
func readLiveActivity(path string) liveActivity {
	f, err := os.Open(path)
	if err != nil {
		return liveActivity{}
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return liveActivity{}
	}
	start := size - liveActivityTailBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && err != io.EOF {
		return liveActivity{}
	}
	return parseLiveActivity(buf, start > 0)
}

func parseLiveActivity(tail []byte, partialFirst bool) liveActivity {
	lines := bytes.Split(tail, []byte("\n"))
	if partialFirst && len(lines) > 0 {
		lines = lines[1:]
	}
	var out liveActivity
	toolSeen := false
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var e activityEvent
		if json.Unmarshal(line, &e) != nil {
			continue // a half-written last line
		}
		if out.State == "" {
			switch e.Type {
			case "message_update":
				if strings.Contains(e.AssistantMessageEvent.Type, "thinking") {
					out.State = "thinking"
				} else {
					out.State = "streaming"
				}
			case "tool_execution_start", "tool_execution_update":
				out.State = "tool"
			case "tool_execution_end", "turn_end", "turn_start", "request_start", "message_end", "message_start":
				out.State = "waiting"
			}
		}
		if !toolSeen {
			switch e.Type {
			case "tool_execution_end":
				// An end seen before any start (reading backwards) means that call is finished.
				if out.State == "tool" {
					out.State = "waiting"
				}
			case "tool_execution_start":
				toolSeen = true
				out.Tool = e.ToolName
				out.Target = activityTarget(e)
			}
		}
		if out.State != "" && toolSeen {
			break
		}
	}
	return out
}

func activityTarget(e activityEvent) string {
	for _, v := range []string{e.Args.Command, e.Args.Path, e.Args.File, e.Args.Pattern} {
		v = strings.Join(strings.Fields(v), " ")
		if v != "" {
			if r := []rune(v); len(r) > 60 {
				return string(r[:59]) + "…"
			}
			return v
		}
	}
	return ""
}
