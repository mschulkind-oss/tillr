package run

import "strings"

// noteBashCall follows which bash tool calls are in flight. Pi writes tool_execution_start when
// the shell starts and tool_execution_end when it returns, and may write nothing in between. A
// turn that starts, ends or settles leaves no call running, so an unmatched start is dropped.
func (m *settledMonitor) noteBashCall(event, tool, callID string) {
	switch event {
	case "tool_execution_start":
		if callID == "" || !strings.EqualFold(tool, "bash") {
			return
		}
		if m.openBash == nil {
			m.openBash = map[string]struct{}{}
		}
		m.openBash[callID] = struct{}{}
	case "tool_execution_end":
		delete(m.openBash, callID)
	case "agent_start", "agent_end", "agent_settled":
		m.openBash = nil
	}
}

// waitingOnBash says the stream is quiet because a shell command is still running. A command that
// sleeps or waits on a remote host uses no CPU, so no process sample can tell it from a stall. The
// run's wall bounds it instead; a run without a wall keeps the silence watchdog as its only bound.
func (m *settledMonitor) waitingOnBash() bool {
	return m.walled && len(m.openBash) > 0
}
