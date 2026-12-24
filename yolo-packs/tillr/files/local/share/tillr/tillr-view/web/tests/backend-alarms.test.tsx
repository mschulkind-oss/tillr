import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { BackendAlarms } from "../src/components/BackendAlarms";
import { ObservatoryShell } from "../src/components/ObservatoryShell";
import { waitingActors, waitingOrder } from "../src/models/waiting";
import type { BackendAlarm, WaitingRow } from "../src/models/types";
import { envelope, snapshotData } from "./fixtures";

afterEach(cleanup);

test("the shared shell leads with the measured alarm before navigation and counts", () => {
  const alarm = { kind: "backend-closed", backend: "pi", since: "2026-11-21 03:00:00 EST", cause: "infrastructure failure: run down", items: ["item-a"], lanes: ["lane-1"], clears: "successful probe", command: "tillr drain probe-backend" };
  const shell = (alarms = [alarm]) => <ObservatoryShell route="/items" snapshot={envelope({ ...snapshotData, alarms })} snapshotError={null} live paused={false} onPause={() => {}} onRefresh={() => {}}><main>queue rows</main></ObservatoryShell>;
  const { container, rerender } = render(shell());
  const banner = screen.getByRole("alert", { name: "Backend alarms" });
  expect(container.querySelector(".observatory-shell__sticky")?.firstElementChild).toBe(banner);
  for (const word of ["ALARM backend-closed (pi)", alarm.since, alarm.cause, "1 item(s) [item-a]", "1 lane(s) [lane-1]", alarm.clears, alarm.command]) {
    expect(banner.textContent).toContain(word);
  }
  rerender(shell([]));
  expect(screen.queryByRole("alert", { name: "Backend alarms" })).toBeNull();
});

test("alarm rows sort before place and count only the held item, not a synthetic block", () => {
  const regular: WaitingRow = { item_id: "regular", place: 1, class: "ready", why: "", mover: "drain", where: "queue", since: "", class_source: "planner" };
  const held: WaitingRow = { ...regular, item_id: "held", place: 9, class: "alarm" };
  expect([regular, held].sort(waitingOrder)).toEqual([held, regular]);
  const synthetic: WaitingRow = { ...held, alarm: { kind: "backend-closed", backend: "pi", since: "", cause: "", items: ["held"], lanes: [], clears: "", command: "" } };
  expect(waitingActors([regular, held, synthetic])).toEqual({ owner: 0, drain: 1, design: 0 });
});

test("each backend-closed mover phase names its mover, action and latest probe status", () => {
  const base: BackendAlarm = { kind: "backend-closed", backend: "pi", since: "2026-12-04 08:00:00 EST", cause: "down", items: [], lanes: [], clears: "a successful probe", command: "" };
  const probe = { success: false, trigger: "closing-outcome", at: "2026-12-04 08:01:00 EST", summary: "invalid api key [redacted]" };
  const phases: [BackendAlarm["phase"], string, string, boolean][] = [
    ["probe-owed", "drain", "the loop's probe of the closed backend", false],
    ["probe-backoff", "drain", "the loop's probe of the closed backend", true],
    ["triage-pending", "triage", "the alert triage seat", true],
    ["repair-tracked", "drain; item-fix", "the open repair item item-fix to land", true],
    ["escalated", "operator-session", "rotate the key", true],
    ["escalated", "owner", "spend more?", true],
  ];
  for (const [phase, mover, command, hasProbe] of phases) {
    const { container, unmount } = render(<BackendAlarms alarms={[{ ...base, phase, mover, command, probe: hasProbe ? probe : undefined }]} />);
    const text = container.textContent ?? "";
    expect(text).toContain(`${mover}: ${command}`);
    expect(text).not.toContain("operator: ");
    if (hasProbe) {
      expect(text).toContain("last probe failed 2026-12-04 08:01:00 EST (closing-outcome): invalid api key [redacted]");
    } else {
      expect(text).not.toContain("last probe");
    }
    unmount();
  }
});

test("an authentication probe failure names auth and its reauthentication guidance, other failures do not", () => {
  const base: BackendAlarm = { kind: "backend-closed", backend: "claude-build", phase: "escalated", mover: "owner", since: "", cause: "", items: [], lanes: [], clears: "a successful probe", command: "decide" };
  const guidance = "Authentication failed: reauthenticate backend claude-build manually (run `claude auth login` in the backend's environment); keep claude-build closed without automatic login or model fallback until verified.";
  const auth = { success: false, trigger: "closing-outcome", at: "2026-12-24 08:01:00 EST", summary: "Run claude auth login.", failure_class: "auth", guidance };
  const { container, unmount } = render(<BackendAlarms alarms={[{ ...base, probe: auth }]} />);
  expect(container.textContent).toContain(`last probe failed 2026-12-24 08:01:00 EST (closing-outcome, auth): Run claude auth login.; guidance: ${guidance}`);
  unmount();
  const { container: plain } = render(<BackendAlarms alarms={[{ ...base, probe: { success: false, trigger: "closing-outcome", at: "t", summary: "quota exceeded" } }]} />);
  expect(plain.textContent).toContain("last probe failed t (closing-outcome): quota exceeded");
  expect(plain.textContent).not.toContain("guidance:");
});
