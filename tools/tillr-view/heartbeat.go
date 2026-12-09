package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/stop"
	"github.com/mschulkind-oss/tillr/store"
)

// SessionGraceMS allows ordinary scheduling and read latency after the recorded
// next-pass deadline, using tillr-drain/stop.SessionGrace so the view and drain agree.
const SessionGraceMS int64 = int64(stop.SessionGrace / time.Millisecond)

// HeartbeatIntervalMS matches the loop's one-second session refresh interval.
const HeartbeatIntervalMS int64 = 1000

// LiveOwnerGraceMS is how long a session whose recorded loop_owner process is proven
// alive may lag behind its heartbeat or next-pass deadline (for example during a
// transient SQLITE_BUSY stall) before being treated as stopped.
const LiveOwnerGraceMS int64 = 60_000

// Machine-readable loop.session_state values (TILLR-55).
const (
	sessionStateActive    = "active"
	sessionStateOwnerDead = "owner_dead"
	sessionStateStopped   = "stopped"
	sessionStateFault     = "fault"
	sessionStateNone      = "none"
)

type loopSession struct {
	SessionID     string `json:"session_id"`
	StartedAtMS   int64  `json:"started_at_ms"`
	RefreshedAtMS int64  `json:"refreshed_at_ms"`
	NextPassAtMS  int64  `json:"next_pass_at_ms"`
	EndedAtMS     *int64 `json:"ended_at_ms"`
	// Lanes are the lane ids the loop was configured to run (its `--lanes` count plus
	// the express lanes). A loop or store that predates the column sends none.
	Lanes []string `json:"lanes,omitempty"`
}

func readLoopSession(r *store.Reader, now time.Time) (*loopSession, bool, string, error) {
	session, active, _, note, err := readLoopSessionState(r, now)
	return session, active, note, err
}

func readLoopSessionState(r *store.Reader, now time.Time) (*loopSession, bool, string, string, error) {
	session, active, state, note, err := readLoopSessionClocks(r, now)
	if session != nil {
		var raw sql.NullString
		if r.QueryRow(`SELECT lanes FROM drain_sessions WHERE session_id = ?`, session.SessionID).Scan(&raw) == nil && raw.Valid {
			_ = json.Unmarshal([]byte(raw.String), &session.Lanes)
		}
	}
	return session, active, state, note, err
}

// readConfiguredSessionLanes reads the newest session's configured lane list and a
// cache fingerprint that does not move on 1s heartbeat clock refreshes.
func readConfiguredSessionLanes(r *store.Reader) ([]string, string) {
	var sessionID string
	var raw sql.NullString
	err := r.QueryRow(`SELECT session_id, lanes FROM drain_sessions ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(&sessionID, &raw)
	if err != nil || !raw.Valid {
		return nil, ""
	}
	var lanes []string
	if json.Unmarshal([]byte(raw.String), &lanes) != nil || len(lanes) == 0 {
		return nil, ""
	}
	return lanes, sessionID + ":" + raw.String
}

func readLoopSessionClocks(r *store.Reader, now time.Time) (*loopSession, bool, string, string, error) {
	var session loopSession
	var ended sql.NullInt64
	var rawOwner []byte
	err := r.QueryRow(`SELECT session_id, started_at, refreshed_at, next_pass_at, ended_at, loop_owner
  FROM drain_sessions ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(
		&session.SessionID, &session.StartedAtMS, &session.RefreshedAtMS, &session.NextPassAtMS, &ended, &rawOwner)
	if isMissingColumn(err) {
		err = r.QueryRow(`SELECT session_id, started_at, refreshed_at, next_pass_at, ended_at
  FROM drain_sessions ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(
			&session.SessionID, &session.StartedAtMS, &session.RefreshedAtMS, &session.NextPassAtMS, &ended)
		rawOwner = nil
	}
	if err == sql.ErrNoRows || isMissingTable(err) {
		return nil, false, sessionStateNone, "no loop session has been recorded", nil
	}
	if err != nil {
		return nil, false, sessionStateFault, "the loop session could not be read", err
	}
	if ended.Valid {
		session.EndedAtMS = &ended.Int64
		return &session, false, sessionStateStopped, "the loop session has ended", nil
	}
	var owner presence.Owner
	ownerAlive := false
	if len(rawOwner) > 0 {
		if json.Unmarshal(rawOwner, &owner) == nil {
			storePath := readerStorePath(r)
			if presence.SessionOwnerGone(r, storePath, owner) {
				endedAt := session.RefreshedAtMS
				session.EndedAtMS = &endedAt
				note := "drain exited (owner process not running)"
				if owner.PID > 0 {
					note = fmt.Sprintf("drain exited (PID %d not running)", owner.PID)
				}
				return &session, false, sessionStateOwnerDead, note, nil
			}
			ownerAlive = sessionOwnerAlive(owner)
		}
	}
	heartbeatAge := now.UnixMilli() - session.RefreshedAtMS
	deadlineLag := now.UnixMilli() - session.NextPassAtMS
	missedNormal := heartbeatAge > 2*HeartbeatIntervalMS ||
		(now.UnixMilli() > session.NextPassAtMS && deadlineLag > SessionGraceMS)
	if missedNormal {
		if ownerAlive && heartbeatAge <= LiveOwnerGraceMS &&
			(now.UnixMilli() <= session.NextPassAtMS || deadlineLag <= LiveOwnerGraceMS) {
			return &session, true, sessionStateActive, "the loop session owner is alive (heartbeat delayed)", nil
		}
		note := "the loop missed its recorded next-pass deadline"
		if ownerAlive && owner.PID > 0 {
			note = fmt.Sprintf("drain heartbeat stalled (PID %d missed next-pass deadline)", owner.PID)
		}
		return &session, false, sessionStateFault, note, nil
	}
	return &session, true, sessionStateActive, "the loop session heartbeat is current", nil
}

var localProcessDomain = sync.OnceValues(func() (string, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(boot)) + ":" + ns, nil
})

// sessionOwnerAlive reports whether the recorded loop_owner process is positively
// proven alive on this host via /proc/<pid>/stat start-time match (non-zombie) and
// Unix signal 0.
func sessionOwnerAlive(owner presence.Owner) bool {
	if owner.PID <= 0 {
		return false
	}
	hereDomain, err := localProcessDomain()
	if err != nil || hereDomain == "" {
		return false
	}
	if owner.Domain != hereDomain || owner.UID != uint32(os.Geteuid()) {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", owner.PID))
	if err != nil {
		return false
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[19] != owner.Start {
		return false
	}
	if err := syscall.Kill(owner.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return true
}
