import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { blockedItemData } from "./fixtures";
import type { EditHistoryEntry } from "../src/models/types";

afterEach(cleanup);

test("ItemDetailPane omits Edit history section on unedited items", () => {
  const { container } = render(
    <ItemDetailPane
      itemId={blockedItemData.item.item_id}
      item={blockedItemData}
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
  expect(container.querySelector('section[aria-label="Edit history"]')).toBeNull();
});

test("ItemDetailPane renders Edit history newest-first with prior and updated fields", () => {
  const editHistory: EditHistoryEntry[] = [
    {
      edit_id: "edit-2",
      item_id: blockedItemData.item.item_id,
      revision: 1,
      edited_by: "planner",
      reason: "clarify request wording",
      edited_at: "2026-12-03T10:05:00Z",
      wording_changed: true,
      before: {
        request_words: "old request wording",
        title: "Old title",
        express: false,
        criteria: [{ criterion_id: "c5", text: "old criterion" }],
      },
      after: {
        request_words: "new request wording",
        title: "Updated title",
        express: false,
        criteria: [{ criterion_id: "c5", text: "new criterion" }],
      },
    },
    {
      edit_id: "edit-1",
      item_id: blockedItemData.item.item_id,
      revision: 0,
      edited_by: "whale",
      reason: "route to tricky",
      edited_at: "2026-12-03T10:00:00Z",
      wording_changed: false,
      before: {
        title: "Old title",
        seat: "build",
        express: false,
        criteria: [],
      },
      after: {
        title: "Old title",
        seat: "tricky",
        express: false,
        criteria: [],
      },
    },
  ];

  const item = {
    ...blockedItemData,
    edit_revision: 1,
    edit_history: editHistory,
  };

  const { container } = render(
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

  const section = container.querySelector('section[aria-label="Edit history"]');
  expect(section).not.toBeNull();
  const entries = section!.querySelectorAll(".edit-history-entry");
  expect(entries.length).toBe(2);

  // Newest-first: revision 1 (planner) before revision 0 (whale)
  expect(entries[0].textContent).toContain("revision 1");
  expect(entries[0].textContent).toContain("2026-12-03T10:05:00Z");
  expect(entries[0].textContent).toContain("edited by planner");
  expect(entries[0].textContent).toContain("clarify request wording");
  expect(entries[0].textContent).toContain("old request wording");
  expect(entries[0].textContent).toContain("new request wording");
  expect(entries[0].textContent).toContain("old criterion");
  expect(entries[0].textContent).toContain("new criterion");

  expect(entries[1].textContent).toContain("revision 0");
  expect(entries[1].textContent).toContain("2026-12-03T10:00:00Z");
  expect(entries[1].textContent).toContain("edited by whale");
  expect(entries[1].textContent).toContain("route to tricky");
  expect(entries[1].textContent).toContain("build");
  expect(entries[1].textContent).toContain("tricky");
});
