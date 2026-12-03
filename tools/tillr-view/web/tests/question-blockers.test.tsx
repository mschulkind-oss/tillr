import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";

import { DesignRollupView, RowQuestions } from "../src/components/DesignRollup";
import { Home } from "../src/components/Home";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { ItemsView } from "../src/components/ItemsPasses";
import { QuestionsView } from "../src/components/QuestionsView";
import type {
  ApiEnvelope,
  DependencyNotice,
  ItemData,
  QuestionsData,
  WaitingRow,
} from "../src/models/types";
import { dispatchedItemData, envelope, snapshotData } from "./fixtures";

afterEach(cleanup);

const baseUrl = "https://vantage.example";

const sampleNotice: DependencyNotice = {
  notice_id: "notice-1",
  dependent_doc: "docs/design/feature.md",
  dependency_doc: "docs/design/base.md",
  trunk_sha: "abc1234567890",
  old_blob: "1111",
  new_blob: "2222",
  summary: "Changed R-1 acceptance rule",
  created_at: "2026-12-03T00:00:00Z",
};

describe("QuestionsView structured blockers and notices", () => {
  test("renders clickable target links, external chips, legacy strings, and advisory notices", () => {
    const data: ApiEnvelope<QuestionsData> = envelope({
      state: "questions-ok",
      counts: { items: 1, questions: 3, holds: 1 },
      unknown: [],
      missing: [],
      items: [
        {
          item_id: "item-feature",
          title: "Feature item",
          state: "in-queue",
          design_doc: "docs/design/feature.md",
          questions_state: "questions-ok",
          hold: "question-blocked",
          dependency_notices: [sampleNotice],
          questions: [
            {
              question_id: "OQ-1",
              text: "Which mode?",
              state: "blocked",
              blocked_on: [
                {
                  kind: "target",
                  target: "docs/design/base.md",
                  fragment: "OQ-2",
                  display: "docs/design/base.md#OQ-2",
                },
                {
                  kind: "external",
                  name: "owner-ready-to-run-a-round",
                  display: "owner-ready-to-run-a-round",
                },
              ],
            },
            {
              question_id: "OQ-3",
              text: "Legacy string blocker?",
              state: "blocked",
              blocked_on: ["legacy-condition"],
            },
          ],
        },
      ],
    });

    const { container } = render(
      <QuestionsView
        data={data}
        error={null}
        pending={false}
        refreshing={false}
        onRetry={() => {}}
        onClose={() => {}}
        baseUrl={baseUrl}
        items={[]}
        onSelectItem={() => {}}
      />,
    );

    const targetLink = container.querySelector(
      'a[data-blocker-kind="target"][href="https://vantage.example/#/docs/design/base.md#OQ-2"]',
    );
    expect(targetLink).toBeTruthy();
    expect(targetLink?.textContent).toBe("docs/design/base.md#OQ-2");

    const externalChip = container.querySelector('[data-blocker-kind="external"]');
    expect(externalChip).toBeTruthy();
    expect(externalChip?.textContent).toBe("external: owner-ready-to-run-a-round");

    expect(screen.getByText("blocked on: legacy-condition")).toBeTruthy();
    expect(screen.getByText("advisory")).toBeTruthy();
    expect(container.textContent).toContain("docs/design/base.md");
    expect(container.textContent).toContain("abc1234");
    expect(container.textContent).toContain("Changed R-1 acceptance rule");
  });

  test("renders inert target badge when baseUrl is unconfigured", () => {
    const data: ApiEnvelope<QuestionsData> = envelope({
      state: "questions-ok",
      counts: { items: 1, questions: 1, holds: 1 },
      unknown: [],
      missing: [],
      items: [
        {
          item_id: "item-feature",
          title: "Feature item",
          state: "in-queue",
          design_doc: "docs/design/feature.md",
          questions_state: "questions-ok",
          questions: [
            {
              question_id: "OQ-1",
              text: "Which mode?",
              state: "blocked",
              blocked_on: [
                {
                  kind: "target",
                  target: "docs/design/base.md",
                  fragment: "OQ-2",
                  display: "docs/design/base.md#OQ-2",
                },
              ],
            },
          ],
        },
      ],
    });

    const { container } = render(
      <QuestionsView
        data={data}
        error={null}
        pending={false}
        refreshing={false}
        onRetry={() => {}}
        onClose={() => {}}
        baseUrl=""
        items={[]}
        onSelectItem={() => {}}
      />,
    );

    const inert = container.querySelector(
      'span[data-blocker-kind="target"][aria-disabled="true"]',
    );
    expect(inert).toBeTruthy();
    expect(inert?.getAttribute("data-href")).toBe("/#/docs/design/base.md#OQ-2");
  });
});

describe("ItemDetailPane structured blockers", () => {
  test("renders structured target links and external chips instead of raw joined strings", () => {
    const item: ItemData = {
      ...dispatchedItemData,
      questions_source: "docs/design/feature.md",
      questions_state: "questions-ok",
      questions: [
        {
          question_id: "OQ-1",
          text: "Which mode?",
          state: "blocked",
          blocked_on: [
            {
              kind: "target",
              target: "docs/design/base.md",
              fragment: "OQ-9",
              display: "docs/design/base.md#OQ-9",
            },
            {
              kind: "external",
              name: "owner-approval",
              display: "owner-approval",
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

    const link = container.querySelector(
      'a[data-blocker-kind="target"][href="https://vantage.example/#/docs/design/base.md#OQ-9"]',
    );
    expect(link).toBeTruthy();
    const external = container.querySelector('[data-blocker-kind="external"]');
    expect(external?.textContent).toBe("external: owner-approval");
    expect(container.textContent).not.toContain("[object Object]");
  });
});

describe("Home, ItemsView, and DesignRollup structured blockers and diagnostics", () => {
  const waitingRows: WaitingRow[] = [
    {
      place: 1,
      item_id: "item-chain",
      class: "needs you",
      where: "queue",
      why: "question-blocked",
      mover: "owner; answer docs/design/b.md#OQ-2",
      since: "1h",
      class_source: "rule",
      question_refs: [
        {
          ref: "docs/design/a.md#OQ-1",
          title: "Upstream choice",
          reason: "waits on target",
          blocked_on: [
            {
              kind: "target",
              target: "docs/design/b.md",
              fragment: "OQ-2",
              display: "docs/design/b.md#OQ-2",
            },
            {
              kind: "external",
              name: "owner-ready-to-run-a-round",
              display: "owner-ready-to-run-a-round",
            },
          ],
        },
      ],
      blocked_on: [
        {
          kind: "target",
          target: "docs/design/b.md",
          fragment: "OQ-2",
          display: "docs/design/b.md#OQ-2",
        },
        {
          kind: "external",
          name: "owner-ready-to-run-a-round",
          display: "owner-ready-to-run-a-round",
        },
      ],
      dependency_notices: [sampleNotice],
    },
    {
      place: 2,
      item_id: "item-cycle",
      class: "needs you",
      where: "queue",
      why: "dependency-cycle",
      mover: "owner; break question dependency cycle",
      since: "1h",
      class_source: "rule",
      cycle_path: [
        "docs/design/a.md#OQ-1",
        "docs/design/b.md#OQ-2",
        "docs/design/a.md#OQ-1",
      ],
    },
    {
      place: 3,
      item_id: "item-missing",
      class: "needs a cause",
      where: "queue",
      why: "dependency-target-missing",
      mover: "designer; fix broken reference in docs/design/a.md",
      since: "1h",
      class_source: "rule",
      missing_target: "docs/design/deleted.md#OQ-9",
    },
  ];

  test("Home renders target chains, external blockers, cycle paths, missing targets, and advisory notices", () => {
    const { container } = render(
      <Home snapshot={snapshotData} waiting={waitingRows} vantageBaseUrl={baseUrl} />,
    );

    expect(
      container.querySelector(
        'a[data-blocker-kind="target"][href="https://vantage.example/#/docs/design/b.md#OQ-2"]',
      ),
    ).toBeTruthy();
    expect(
      container.querySelector('[data-blocker-kind="external"]')?.textContent,
    ).toBe("external: owner-ready-to-run-a-round");
    expect(container.textContent).toContain(
      "docs/design/a.md#OQ-1 -> docs/design/b.md#OQ-2 -> docs/design/a.md#OQ-1",
    );
    expect(container.textContent).toContain("missing target");
    expect(container.textContent).toContain("docs/design/deleted.md#OQ-9");
    expect(container.textContent).toContain("advisory");
    expect(container.textContent).toContain("Changed R-1 acceptance rule");
  });

  test("ItemsView renders target chains, external blockers, cycle paths, missing targets, and advisory notices", () => {
    const { container } = render(
      <ItemsView snapshot={snapshotData} waiting={waitingRows} vantageBaseUrl={baseUrl} />,
    );

    expect(
      container.querySelector(
        'a[data-blocker-kind="target"][href="https://vantage.example/#/docs/design/b.md#OQ-2"]',
      ),
    ).toBeTruthy();
    expect(
      container.querySelector('[data-blocker-kind="external"]')?.textContent,
    ).toBe("external: owner-ready-to-run-a-round");
    expect(container.textContent).toContain(
      "docs/design/a.md#OQ-1 -> docs/design/b.md#OQ-2 -> docs/design/a.md#OQ-1",
    );
    expect(container.textContent).toContain("docs/design/deleted.md#OQ-9");
    expect(container.textContent).toContain("advisory");
    expect(container.textContent).toContain("abc1234");
  });

  test("DesignRollupView and RowQuestions render structured blockers and notices on rollup and non-rollup rows", () => {
    const { container } = render(
      <>
        <RowQuestions row={waitingRows[0]} baseUrl={baseUrl} />
        <DesignRollupView
          baseUrl={baseUrl}
          rollup={{
            design: "docs/design/a.md",
            total: 1,
            landed: 0,
            draining: 0,
            waiting: 1,
            tasks: [
              {
                item_id: "item-chain",
                state: "in-queue",
                questions: waitingRows[0].question_refs,
              },
            ],
          }}
        />
      </>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Show tasks" }));

    const links = container.querySelectorAll(
      'a[data-blocker-kind="target"][href="https://vantage.example/#/docs/design/b.md#OQ-2"]',
    );
    expect(links.length).toBeGreaterThanOrEqual(2);
    expect(container.textContent).toContain("advisory");
  });
});
