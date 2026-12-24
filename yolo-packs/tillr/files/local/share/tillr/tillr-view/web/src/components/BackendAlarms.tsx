import type { BackendAlarm, BackendProbeStatus } from "../models/types";

// probeLabel is the parenthetical after "last probe": the trigger, plus the failure
// class when the probe failed with authentication evidence.
function probeLabel(probe: BackendProbeStatus): string {
  const parts = [probe.trigger, probe.failure_class].filter(Boolean);
  return parts.length ? ` (${parts.join(", ")})` : "";
}

export function BackendAlarms({ alarms }: { alarms?: BackendAlarm[] }) {
  if (!alarms?.length) return null;
  return <section className="backend-alarms" role="alert" aria-label="Backend alarms">
    <ul>{alarms.map(alarm => <li key={`${alarm.kind}:${alarm.backend}`}>
      <strong>ALARM {alarm.kind} ({alarm.backend})</strong>, since {alarm.since}: {alarm.cause};{" "}
      {alarm.items.length} item(s){alarm.items.length ? ` [${alarm.items.join(", ")}]` : ""},{" "}
      {alarm.lanes.length} lane(s){alarm.lanes.length ? ` [${alarm.lanes.join(", ")}]` : ""};{" "}
      clears: {alarm.clears}; {alarm.mover || "operator"}: <code>{alarm.command}</code>
      {alarm.probe ? <>; last probe {alarm.probe.success ? "succeeded" : "failed"} {alarm.probe.at}
        {probeLabel(alarm.probe)}{alarm.probe.summary ? `: ${alarm.probe.summary}` : ""}
        {alarm.probe.guidance ? `; guidance: ${alarm.probe.guidance}` : ""}</> : null}
    </li>)}</ul>
  </section>;
}
