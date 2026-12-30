package drain

import (
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
)

const (
	// DefaultHostCPUPSIThreshold is the /proc/pressure/cpu `some avg10`
	// percentage above which new lane launches are paused/backed off.
	DefaultHostCPUPSIThreshold = 40.0

	// DefaultHostPSIThrottleBackoff is the initial backoff wait before
	// re-checking host CPU pressure and retrying new lane launches.
	DefaultHostPSIThrottleBackoff = 5 * time.Second

	maxHostPSIThrottleBackoff = 60 * time.Second
	hostPressureDeferredBy    = "host-pressure"
)

func (l *Loop) hostPressureEnabled() bool {
	return l.cfg.HostCPUPSIThreshold > 0 || l.cfg.HostLoadThrottle
}

func (l *Loop) hostPressureBaseBackoff() time.Duration {
	if l.cfg.HostPSIThrottleBackoff > 0 {
		return l.cfg.HostPSIThrottleBackoff
	}
	return DefaultHostPSIThrottleBackoff
}

func (l *Loop) hostPressureNextExpiry() time.Time {
	l.scale.mu.Lock()
	defer l.scale.mu.Unlock()
	return l.scale.hostPressureUntil
}

func (l *Loop) readHostPressure() aimd.HostPressure {
	if l.cfg.ReadHostPressure != nil {
		return l.cfg.ReadHostPressure()
	}
	return aimd.ReadHostPressure()
}

func isCommandOnlyDispatch(d Decision) bool {
	nodes := parallelNodes(d)
	if len(nodes) == 0 {
		return false
	}
	for _, node := range nodes {
		if commandStage(node) || (node.RunRequest != nil && node.RunRequest.Backend == "command") {
			continue
		}
		return false
	}
	return true
}

func (l *Loop) activeWorkerCount(claimedWorkers map[string]bool) int {
	l.mu.Lock()
	seen := make(map[string]bool, len(l.active)+len(l.activeBrackets)+len(l.stageLaunch.Stage.Runs)+len(l.stageLaunch.Launch.Runs)+len(claimedWorkers))
	for id := range l.active {
		if id != "" {
			seen[id] = true
		}
	}
	for id := range l.activeBrackets {
		if id != "" {
			seen[id] = true
		}
	}
	for id := range l.stageLaunch.Stage.Runs {
		if id != "" {
			seen[id] = true
		}
	}
	for id := range l.stageLaunch.Launch.Runs {
		if id != "" {
			seen[id] = true
		}
	}
	l.mu.Unlock()
	for id, claimed := range claimedWorkers {
		if claimed && id != "" {
			seen[id] = true
		}
	}
	return len(seen)
}

func (l *Loop) hostPressureMinLanes() int {
	if p := l.scale.minLanes.Load(); p != nil {
		if *p <= 0 {
			return 0
		}
		return *p
	}
	return 1
}

func (l *Loop) allowDispatchUnderHostPressure(d Decision, claimedWorkers map[string]bool, at time.Time) (bool, string) {
	if !l.hostPressureEnabled() {
		return true, ""
	}
	if isCommandOnlyDispatch(d) {
		return true, ""
	}
	if floor := l.hostPressureMinLanes(); floor > 0 && l.activeWorkerCount(claimedWorkers) < floor {
		return true, ""
	}
	return l.checkHostPressureForDispatch(at)
}

func (l *Loop) checkHostPressureForDispatch(at time.Time) (bool, string) {
	if !l.hostPressureEnabled() {
		return true, ""
	}
	l.scale.mu.Lock()
	if !l.scale.hostPressureUntil.IsZero() && at.Before(l.scale.hostPressureUntil) {
		reason := l.scale.hostPressureLastReason
		l.scale.mu.Unlock()
		return false, reason
	}
	l.scale.mu.Unlock()

	hp := l.readHostPressure()
	var reasons []string
	if l.cfg.HostCPUPSIThreshold > 0 && hp.CPUAvg10Available && hp.CPUAvg10 > l.cfg.HostCPUPSIThreshold {
		reasons = append(reasons, fmt.Sprintf("cpu_psi_avg10=%.1f%%>%.1f%%", hp.CPUAvg10, l.cfg.HostCPUPSIThreshold))
	}
	if l.cfg.HostLoadThrottle && hp.LoadAvgAvailable && hp.NumCPU > 0 && hp.LoadAvg1 > float64(hp.NumCPU) {
		reasons = append(reasons, fmt.Sprintf("loadavg=%.2f>cpus=%d", hp.LoadAvg1, hp.NumCPU))
	}

	l.scale.mu.Lock()
	if len(reasons) == 0 {
		wasActive := l.scale.hostPressureActive
		l.scale.hostPressureActive = false
		l.scale.hostPressureStreak = 0
		l.scale.hostPressureUntil = time.Time{}
		l.scale.hostPressureLastReason = ""
		l.scale.mu.Unlock()
		if wasActive {
			l.reportf("loop: host CPU pressure cleared; resuming lane launches\n")
		}
		return true, ""
	}

	l.scale.hostPressureStreak++
	streak := l.scale.hostPressureStreak
	delay := l.hostPressureBaseBackoff()
	for i := 1; i < streak && delay < maxHostPSIThrottleBackoff; i++ {
		delay = min(delay*2, maxHostPSIThrottleBackoff)
	}
	reason := strings.Join(reasons, ", ")
	l.scale.hostPressureActive = true
	l.scale.hostPressureUntil = at.Add(delay)
	l.scale.hostPressureLastReason = reason
	l.scale.mu.Unlock()

	l.reportf("loop: host CPU pressure high (%s); backing off new lane launches for %s\n", reason, delay)
	return false, reason
}

func hasHostPressureHold(holds []Decision) bool {
	for _, h := range holds {
		if h.Reason == ReasonAgentLimit && h.DeferredBy == hostPressureDeferredBy {
			return true
		}
	}
	return false
}
