import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";

import { HostedCiPill } from "../src/components/ObservatoryHeaderBar";
import type { HostedCiTarget } from "../src/models/types";

afterEach(cleanup);

const base: HostedCiTarget = { target: "trunk", configured: true, in_flight_commits: 0 };

describe("the hosted CI pill", () => {
  test("is absent with no target configured and no CI event", () => {
    expect(render(<HostedCiPill />).container.textContent).toBe("");
    expect(render(<HostedCiPill targets={[]} />).container.textContent).toBe("");
  });
  test("shows the latest conclusion, commit, workflow, url, signature and in-flight count per target", () => {
    const v = render(<HostedCiPill targets={[
      { ...base, conclusion: "failure", commit_sha: "abc123", workflow: "ci", url: "https://ci.example/run/2", failure_signature: "TestA", in_flight_commits: 2 },
      { ...base, target: "pi-fork", conclusion: "success" },
    ]} />);
    expect(v.container.textContent).toBe("ci trunk: failureci pi-fork: success");
    const trunk = v.container.querySelector(".push-pill--held")?.getAttribute("title") ?? "";
    for (const part of ["workflow: ci", "commit: abc123", "failure signature: TestA", "run: https://ci.example/run/2", "2 commit(s) in flight"]) {
      expect(trunk).toContain(part);
    }
    expect(v.container.querySelectorAll(".push-pill--held")).toHaveLength(1);
  });
  test("shows an active probe error and a target with no run yet", () => {
    const v = render(<HostedCiPill targets={[{ ...base, probe_error: { reason: "exit 1", exit_code: 1 } }, { ...base, target: "fork" }]} />);
    expect(v.container.textContent).toBe("ci trunk: probe errorci fork: no run yet");
    expect(v.container.querySelector(".push-pill--held")?.getAttribute("title")).toContain("probe error: exit 1 (exit 1)");
  });
});
