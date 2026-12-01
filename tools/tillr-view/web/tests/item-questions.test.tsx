import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";

import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { dispatchedItemData } from "./fixtures";
import type { ItemData } from "../src/models/types";

afterEach(() => {
  cleanup();
});

function renderItem(item: ItemData, baseUrl = "https://vantage.example") {
  return render(
    <ItemDetailPane
      itemId={item.item.item_id}
      item={item}
      itemError={null}
      loading={false}
      onRetry={() => {}}
      latestRun={null}
      updatedAtMs={1000}
      selectedRunId={null}
      onSelectRun={() => {}}
      doc={{
        doc: undefined,
        error: null,
        pending: false,
        onRetry: () => {},
        baseUrl,
      }}
    />,
  );
}

describe("ItemDetailPane open questions", () => {
  test("renders unanswered questions with their source and Vantage links", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      questions_source: "docs/design/example.md",
      questions_state: "questions-ok",
      questions: [
        {
          question_id: "OQ-1",
          text: "Which retention window?",
          state: "open",
          preference: true,
          leaning: "7 days",
        },
        {
          question_id: "OQ-2",
          text: "How should conflicts surface?",
          state: "blocked",
          blocked_on: ["OQ-1"],
        },
      ],
    };
    const { container } = renderItem(item);

    expect(screen.getByText("Open questions")).toBeTruthy();
    expect(screen.getByText("2 open · docs/design/example.md")).toBeTruthy();
    expect(screen.getByText("Which retention window?")).toBeTruthy();
    expect(screen.getByText("How should conflicts surface?")).toBeTruthy();
    expect(screen.getByText("preference")).toBeTruthy();
    expect(screen.getByText("leaning: 7 days")).toBeTruthy();
    expect(screen.getByText("blocked on: OQ-1")).toBeTruthy();

    const link = container.querySelector(
      'a[href="https://vantage.example/#/docs/design/example.md#OQ-1"]',
    );
    expect(link).toBeTruthy();
  });

  test("renders no open questions when questions-ok and list is empty", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      questions_source: "docs/design/example.md",
      questions_state: "questions-ok",
      questions: [],
    };
    renderItem(item);

    expect(screen.getByText("Open questions")).toBeTruthy();
    expect(screen.getByText("no open questions")).toBeTruthy();
  });

  test("renders questions-unknown as unknown and not as zero questions", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      questions_source: "docs/design/example.md",
      questions_state: "questions-unknown",
    };
    renderItem(item);

    expect(screen.getByText("Open questions")).toBeTruthy();
    expect(screen.getByText(/question state unknown/i)).toBeTruthy();
    expect(screen.queryByText(/0 open/i)).toBeNull();
    expect(screen.queryByText(/no open questions/i)).toBeNull();
  });

  test("renders design-doc-missing without claiming zero questions", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      questions_source: "docs/design/missing.md",
      questions_state: "design-doc-missing",
    };
    renderItem(item);

    expect(screen.getByText("Open questions")).toBeTruthy();
    expect(screen.getByText(/the design document is not there/i)).toBeTruthy();
    expect(screen.queryByText(/0 open/i)).toBeNull();
    expect(screen.queryByText(/no open questions/i)).toBeNull();
  });

  test("omits the open questions section when no design document is named", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      item: { ...dispatchedItemData.item, design_doc: "" },
    };
    renderItem(item);

    expect(screen.queryByText("Open questions")).toBeNull();
  });
});
