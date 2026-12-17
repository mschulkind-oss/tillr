package ddl

// BaseReplayMemoDDL is drain's base-replay acquittal memo. base_replay_verdicts
// holds only definite Known==true verdicts keyed by (base_sha, check_id, registry_digest,
// target_scope); base_replay_inflight is the cross-process in-flight lease for one key.
// Only tillr-drain's loop-owned base-replay orchestration reads or writes these tables.
const BaseReplayMemoDDL = `
CREATE TABLE IF NOT EXISTS base_replay_verdicts (
 base_sha        TEXT NOT NULL,
 check_id        TEXT NOT NULL,
 registry_digest TEXT NOT NULL,
 target_scope    TEXT NOT NULL DEFAULT '',
 verdict         TEXT NOT NULL CHECK (verdict IN ('green', 'red')),
 log_path        TEXT NOT NULL DEFAULT '',
 run_id          TEXT NOT NULL DEFAULT '',
 recorded_at     TEXT NOT NULL,
 PRIMARY KEY (base_sha, check_id, registry_digest, target_scope)
);
CREATE TABLE IF NOT EXISTS base_replay_inflight (
 base_sha        TEXT NOT NULL,
 check_id        TEXT NOT NULL,
 registry_digest TEXT NOT NULL,
 target_scope    TEXT NOT NULL DEFAULT '',
 owner_pid       INTEGER NOT NULL,
 session_id      TEXT NOT NULL DEFAULT '',
 run_id          TEXT NOT NULL DEFAULT '',
 started_at      TEXT NOT NULL,
 PRIMARY KEY (base_sha, check_id, registry_digest, target_scope)
);
`
