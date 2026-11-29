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
