package heavyrun

import "fmt"

// HeavyCleanupOwnerEnv carries a supervisor incarnation's owner token into its command.
// Every descendant inherits it, including one that changed directory, closed its checkout
// descriptors, or left the supervisor's process group, so ownership survives the file
// references a process happens to hold at the moment of the scan.
const HeavyCleanupOwnerEnv = "TILLR_HEAVY_CLEANUP_OWNER"

// cleanupOwnerToken names one supervisor incarnation: its PID and start ticks.
func cleanupOwnerToken(m HeavyCleanupMarker) string {
	return fmt.Sprintf("%d:%s", m.PID, m.StartTicks)
}
