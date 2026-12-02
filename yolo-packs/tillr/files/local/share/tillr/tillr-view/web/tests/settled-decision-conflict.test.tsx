import { cleanup, fireEvent, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { Home } from "../src/components/Home";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { blockedItemData, snapshotData } from "./fixtures";

afterEach(cleanup);

const cited = [
  {
    id: "R-OD1",
    authority: "owner",
    source: "docs/design/operator-decisions-inside-tillr.md#1-the-ruling",
    summary: "Escalate inside tillr when the owner is not needed",
  },
  {
    id: "D-OD3",
    authority: "designer",
    source: "docs/design/operator-decisions-inside-tillr.md#decision-ledger",
    summary: "Route definition to design",
    named_in_request: true,
  },
];

test("Home renders SettledDecisionConflictCard for waiting rows with cited_decisions", () => {
  const waiting = [
    {
      place: 1,
      item_id: "item-sdc-1",
      class: "needs you",
      where: "queue",
      why: "breaks R-OD1",
      mover: "operator; close or retry",
      since: "1m",
      class_source: "rule",
      filed_by: "operator",
      request_words: "skip the gate check",
      cited_decisions: cited,
      conflict_run_id: "run-sdc-1",
      conflict_evidence: "request contradicts R-OD1",
    },
  ];
  const { container } = render(
    <Home snapshot={snapshotData} waiting={waiting} passes={[]} />
  );
  const text = container.textContent ?? "";
  expect(text).toContain("Settled-decision conflict");
  expect(text).toContain("skip the gate check");
  expect(text).toContain("owner ruling");
  expect(text).toContain("designer decision");
  expect(text).toContain("OBSERVED");
  expect(text).toContain("request contradicts R-OD1");
  expect(text).toContain("tillr item close --item item-sdc-1 --by operator");
  expect(text).toContain("tillr drain retry --item item-sdc-1 --run run-sdc-1 --by operator");
  const docLink = container.querySelector('a[href="/doc/docs%2Fdesign%2Foperator-decisions-inside-tillr.md#1-the-ruling"]');
  expect(docLink).not.toBeNull();
});

test("ItemDetailPane renders SettledDecisionConflictCard above Runs with copyable commands", () => {
  const item = {
    ...blockedItemData,
    filed_by: "operator",
    request_words: "skip the gate check",
    mover: "operator",
    cited_decisions: cited,
    conflict_run_id: "run-sdc-1",
    conflict_evidence: "request contradicts R-OD1",
  };
  const { container, getAllByRole } = render(
    <ItemDetailPane
      itemId={item.item.item_id}
      item={item}
      itemError={null}
      loading={false}
      onRetry={() => {}}
      latestRun={null}
      updatedAtMs={null}
      selectedRunId={null}
      onSelectRun={() => {}}
      doc={{ doc: undefined, error: null, pending: false, onRetry: () => {}, baseUrl: "" }}
    />
  );
  const text = container.textContent ?? "";
  expect(text).toContain("Settled-decision conflict");
  expect(text).toContain("waiting on operator");
  expect(text).toContain("skip the gate check");
  expect(text).toContain("owner ruling");
  expect(text).toContain("named in request");
  expect(text).toContain("request contradicts R-OD1");
  expect(text).toContain("tillr item close --item " + item.item.item_id);
  expect(text).toContain("tillr drain retry --item " + item.item.item_id + " --run run-sdc-1");

  const copyButtons = getAllByRole("button", { name: "Copy" });
  expect(copyButtons.length).toBe(2);
  fireEvent.click(copyButtons[0]);
  expect(container.textContent).toContain("Copied");
});
