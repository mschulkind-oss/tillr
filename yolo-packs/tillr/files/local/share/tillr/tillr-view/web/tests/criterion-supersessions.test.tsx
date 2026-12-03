import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { blockedItemData } from "./fixtures";
import type { ItemData } from "../src/models/types";

afterEach(cleanup);

test("ItemDetailPane omits supersession history when criteria have none", () => {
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
  expect(container.querySelector(".criterion__supersessions")).toBeNull();
});

test("ItemDetailPane renders criterion supersession history with replaced text, current text, reason, actor/time, and which replaced which", () => {
  const item: ItemData = {
    ...blockedItemData,
    criteria: [
      {
        criterion_id: "c1",
        text: "Final standing criterion text",
        state: "",
        supersessions: [
          {
            seq: 1,
            prior_text: "Original wrong criterion text",
            new_text: "Intermediate criterion text",
            reason: "premise expired",
            by: "design",
            at: "2026-12-03T10:00:00Z",
          },
          {
            seq: 2,
            prior_text: "Intermediate criterion text",
            new_text: "Final standing criterion text",
            reason: "clarify verification target",
            by: "design",
            at: "2026-12-03T10:05:00Z",
          },
        ],
      },
    ],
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

  const history = container.querySelector('ul[aria-label="Supersession history for c1"]');
  expect(history).not.toBeNull();
  const text = history!.textContent ?? "";
  expect(text).toContain("#1 replaced Original wrong criterion text with Intermediate criterion text");
  expect(text).toContain("Reason: premise expired · by design · 2026-12-03T10:00:00Z");
  expect(text).toContain("#2 replaced Intermediate criterion text with Final standing criterion text");
  expect(text).toContain("Reason: clarify verification target · by design · 2026-12-03T10:05:00Z");
  expect(text).not.toMatch(/\badded\b/i);

  const criterionText = container.querySelector(".criterion")?.textContent ?? "";
  expect(criterionText).toContain("Final standing criterion text");
});
