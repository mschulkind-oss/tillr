// tillr-arch: layer=0 imports=

// Package auditsched implements periodic scheduling for bug-class-audit passes
// in tillr-drain, evaluating trigger.interval and trigger.every_landings from
// config/tillr/loops/bug-class-audit.json against the latest closed audit cycle
// timestamp and landing count and invoking loops.RunBugClassAudit without
// blocking ordinary lane dispatch.
package auditsched
