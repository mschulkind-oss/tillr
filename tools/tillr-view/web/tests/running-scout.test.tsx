// A read-only scout on an ordinary lane is its own class: an active scout is never drawn as
// `idle`, and the header and the running-work line both say `${scout} scout`.

import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import { ObservatoryHeaderBar } from "../src/components/ObservatoryHeaderBar";
import { formatRunningWorkSummaryLine } from "../src/components/RunningWork";
import { EMPTY_FILTER } from "../src/models/board";
import type { RunningWorkSummary, SnapshotData } from "../src/models/types";
import { envelope, liveSnapshotData } from "./fixtures";

afterEach(cleanup);

const scoutOnly: RunningWorkSummary = {
  ordinary_running: 0,
  express_running: 0,
  command_running: 0,
  scout_running: 1,
  agent_limit: 4,
  worktrees: {
    on_disk: 0,
    in_use: 0,
    idle: 0,
    count_limit: 0,
    worktree_bytes: 0,
    scratch_bytes: 0,
    total_bytes: 0,
    disk_budget_bytes: 0,
    run_log_bytes: 0,
  },
};

test("an active scout is not rendered as idle, and the running-work line names it", () => {
  expect(formatRunningWorkSummaryLine(scoutOnly)).toContain("0 of 4 running, 1 scout");
  expect(formatRunningWorkSummaryLine(scoutOnly)).not.toContain("idle");
});

test("the header pill names an active scout and is not drawn as idle", () => {
  const data: SnapshotData = { ...liveSnapshotData, running_work: scoutOnly };
  const { container } = render(
    <ObservatoryHeaderBar
      snapshot={envelope(data)}
      error={null}
      onRefresh={() => {}}
      refreshing={false}
      live
      filter={EMPTY_FILTER}
      shown={data.items.length}
      onToggleState={() => {}}
      onClearFilter={() => {}}
    />,
  );
  const pill = container.querySelector(".lane-pill--running");
  expect(pill?.textContent).toContain("0 of 4 running, 1 scout");
  expect(pill?.textContent).not.toContain("idle");
  expect(container.querySelector(".lane-pill--idle")).toBeNull();
});
