import { afterEach, expect, test } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { blockedItemData } from "./fixtures";

afterEach(cleanup);

test("item page names the stored workflow and its source", () => {
  const item = { ...blockedItemData, item: { ...blockedItemData.item,
    selected_workflow: "build@v2", workflow_source: "default" } };
  render(<ItemDetailPane itemId={item.item.item_id} item={item}
    itemError={null} loading={false} onRetry={() => {}} latestRun={null}
    updatedAtMs={null} selectedRunId={null} onSelectRun={() => {}}
    doc={{ doc: undefined, error: null, pending: false, onRetry: () => {}, baseUrl: "" }} />);
  expect(screen.getByText("build@v2")).toBeTruthy();
  expect(screen.getByText("Source: default")).toBeTruthy();
});

const pane = (item: typeof blockedItemData) => render(<ItemDetailPane itemId={item.item.item_id} item={item}
  itemError={null} loading={false} onRetry={() => {}} latestRun={null}
  updatedAtMs={null} selectedRunId={null} onSelectRun={() => {}}
  doc={{ doc: undefined, error: null, pending: false, onRetry: () => {}, baseUrl: "" }} />);

test("item page shows a filed request's saved words verbatim with the filer", () => {
  const words = "Exact words\n  <not markup> 雪\n";
  pane({ ...blockedItemData, request_words: words, filed_by: "operator" });
  const region = screen.getByRole("region", { name: "Saved request words" });
  expect(region.querySelector("pre")?.textContent).toBe(words);
  expect(region.textContent).toContain("filed by operator");
});

test("item page shows saved words without a filer badge on a legacy request", () => {
  pane({ ...blockedItemData, request_words: "Old words" });
  const region = screen.getByRole("region", { name: "Saved request words" });
  expect(region.textContent).not.toContain("filed by");
});

test("item page omits the saved-words section on a document-backed item", () => {
  pane(blockedItemData);
  expect(screen.queryByRole("region", { name: "Saved request words" })).toBeNull();
});

test("item page renders amendments newest-first with replaced criteria and no-change calls", () => {
  pane({
    ...blockedItemData,
    request_words: "Saved words here.",
    amendments: [
      {
        amendment_id: "amend-2",
        seq: 2,
        design_run_id: "run-design-2",
        call_ids: ["call-2"],
        callers: ["operator"],
        created_at: "2026-12-01T10:03:00Z",
        statement: {
          reasons: [{ flaw: "F3", evidence: "tree has 1 file" }],
          readings: [{ quote: "Saved words", reading: "Read as 1 file" }],
          scope: ["Only touch cache.go"],
        },
        replaced_criteria: [
          {
            criterion_id: "c5",
            action: "replace",
            old_text: "Old c5 text",
            new_text: "New c5 text",
            reason: "F3: tree differs",
          },
        ],
      },
      {
        amendment_id: "amend-1",
        seq: 1,
        design_run_id: "run-design-1",
        call_ids: ["call-1"],
        callers: ["worker"],
        created_at: "2026-12-01T10:01:00Z",
        statement: { reasons: [{ flaw: "F2", evidence: "cause unrecorded" }] },
        replaced_criteria: [],
      },
    ],
    rewrite_calls: [
      {
        call_id: "call-3",
        item_id: blockedItemData.item.item_id,
        caller: "verifier",
        flaws: ["F2"],
        evidence: "ev3",
        status: "no-change",
        design_run_id: "run-design-3",
        no_change_reason: "request is clear as written",
        created_at: "2026-12-01T10:04:00Z",
        answered_at: "2026-12-01T10:05:00Z",
      },
    ],
  });
  const region = screen.getByRole("region", { name: "Amendments" });
  expect(region.textContent).toContain("amend-2");
  expect(region.textContent).toContain("run-design-2");
  expect(region.textContent).toContain("called by operator");
  expect(region.textContent).toContain("*replaced*");
  expect(region.textContent).toContain("Old c5 text");
  expect(region.textContent).toContain("New c5 text");
  expect(region.textContent).toContain("no change");
  expect(region.textContent).toContain("request is clear as written");
});

test("item page renders left-undone lists and per-entry answers", () => {
  pane({
    ...blockedItemData,
    left_undone: [
      {
        entry_id: "lu-1",
        item_id: blockedItemData.item.item_id,
        run_id: "run-w1",
        head_sha: "abc123",
        seq: 1,
        quote: "Mark slice built.",
        reason: "other-seat",
        evidence: "only design marks slices built",
        status: "stands",
        design_run_id: "run-d1",
        amendment_id: "amend-1",
        answer_note: "F1 accepted",
        created_at: "2026-12-01T10:00:00Z",
        answered_at: "2026-12-01T10:01:00Z",
      },
    ],
  });
  const region = screen.getByRole("region", { name: "Left-undone lists" });
  expect(region.textContent).toContain("lu-1");
  expect(region.textContent).toContain("stands");
  expect(region.textContent).toContain("Mark slice built.");
  expect(region.textContent).toContain("run-d1");
  expect(region.textContent).toContain("amend-1");
  expect(region.textContent).toContain("F1 accepted");
});
