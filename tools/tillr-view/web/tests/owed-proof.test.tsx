import { cleanup, fireEvent, render } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";

import { FinishedBand } from "../src/components/FinishedBand";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { OwedProofBand } from "../src/components/OwedProofBand";
import { QueueRail } from "../src/components/QueueRail";
import { EMPTY_FILTER } from "../src/models/board";
import type { ItemData, ItemView, SnapshotData } from "../src/models/types";
import { liveSnapshotData, snapshotData } from "./fixtures";

afterEach(() => {
  cleanup();
});

const owedItem: ItemView = {
  item_id: "item-protocol-step",
  title: "Protocol step",
  projected_state: { state: "landed", raw_state: "landed" },
  updated_at_ms: 1762979400000,
  cost_usd: null,
  latest_decision: null,
  latest_run: null,
  owed_proofs: [
    {
      criterion_id: "c2",
      text: "Live staging product accepts request",
      live_check: "product-live-smoke",
      environment: "staging-product",
      landed_sha: "1111111111111111111111111111111111111111",
      live_state: "queued",
      mover: "drain; live runner",
      since: "2026-12-02T12:00:00Z",
    },
  ],
};

const flaggedDependent: ItemView = {
  item_id: "item-consumer-call",
  title: "Consumer call",
  place: 1,
  projected_state: { state: "in_queue", raw_state: "in-queue" },
  updated_at_ms: 1762979410000,
  cost_usd: null,
  latest_decision: null,
  latest_run: null,
  live_proof_flags: [
    {
      blocker_id: "item-protocol-step",
      criterion_id: "c2",
      live_check: "product-live-smoke",
      landed_sha: "1111111111111111111111111111111111111111",
      status: "owed",
    },
  ],
};

const heldDependent: ItemView = {
  item_id: "item-held-call",
  title: "Held call",
  place: 2,
  projected_state: { state: "blocked", raw_state: "in-queue", hold: "live-proof-owed" },
  updated_at_ms: 1762979415000,
  cost_usd: null,
  latest_decision: null,
  latest_run: null,
  live_proof_flags: [
    {
      blocker_id: "item-protocol-step",
      criterion_id: "c2",
      live_check: "product-live-smoke",
      landed_sha: "1111111111111111111111111111111111111111",
      status: "owed",
    },
  ],
};

const failedLandedDependent: ItemView = {
  item_id: "item-landed-dep",
  title: "Landed dependent",
  projected_state: { state: "landed", raw_state: "landed" },
  updated_at_ms: 1762979420000,
  cost_usd: null,
  latest_decision: null,
  latest_run: null,
  live_proof_flags: [
    {
      blocker_id: "item-broken-upstream",
      criterion_id: "c2",
      live_check: "product-live-smoke",
      landed_sha: "2222222222222222222222222222222222222222",
      status: "failed",
    },
  ],
};

const owedSnapshot: SnapshotData = {
  ...liveSnapshotData,
  owed_proofs: [
    {
      item_id: "item-protocol-step",
      title: "Protocol step",
      landed_sha: "1111111111111111111111111111111111111111",
      landed_seq: 10,
      criterion_ids: ["c2"],
      criterion_id: "c2",
      live_check: "product-live-smoke",
      environment: "staging-product",
      live_state: "queued",
      mover: "drain; live runner",
      since: "2026-12-02T12:00:00Z",
      dependent_count: 2,
    },
  ],
  items: [owedItem, flaggedDependent, heldDependent, failedLandedDependent],
};

describe("OwedProofBand, dependent chips, FinishedBand badges, and ItemDetailPane live-run details", () => {
  test("OwedProofBand is omitted when snapshot.owed_proofs is empty", () => {
    const { container } = render(<OwedProofBand snapshot={snapshotData} />);
    expect(container.querySelector(".owed-proof-band")).toBeNull();
  });

  test("QueueRail renders OwedProofBand between NowBand and FinishedBand and renders dependent chips", () => {
    const onSelect = vi.fn();
    const { container } = render(
      <QueueRail
        items={[flaggedDependent, heldDependent]}
        total={2}
        selectedItem={null}
        onSelectItem={onSelect}
        filter={EMPTY_FILTER}
        onFilterChange={() => {}}
        onClearFilter={() => {}}
        hidden={0}
        filterRef={{ current: null }}
        storeAbsent={false}
        snapshot={owedSnapshot}
        recent={[owedItem, failedLandedDependent]}
        now={1762979465000}
      />,
    );

    const rail = container.querySelector(".pane--rail")!;
    const nowBand = rail.querySelector(".now-band");
    const owedBand = rail.querySelector(".owed-proof-band");
    const finishedBand = rail.querySelector(".finished-band");
    expect(nowBand).not.toBeNull();
    expect(owedBand).not.toBeNull();
    expect(finishedBand).not.toBeNull();

    // DOM order: NowBand -> OwedProofBand -> FinishedBand
    expect(nowBand!.compareDocumentPosition(owedBand!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(owedBand!.compareDocumentPosition(finishedBand!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    expect(owedBand!.textContent).toContain("Owed live proof · 1");
    expect(owedBand!.textContent).toContain("Protocol step");
    expect(owedBand!.textContent).toContain("1111111");
    expect(owedBand!.textContent).toContain("c2 · product-live-smoke @ staging-product");
    expect(owedBand!.textContent).toContain("2 dependents");

    fireEvent.click(owedBand!.querySelector(".owed-proof-band__row")!);
    expect(onSelect).toHaveBeenCalledWith("item-protocol-step");

    // Dependent QueueRow chips
    const queueText = rail.querySelector(".queue")!.textContent ?? "";
    expect(queueText).toContain("flagged: item-protocol-step owes live proof");
    expect(queueText).toContain("held: live proof owed (item-protocol-step)");
  });

  test("FinishedBand renders unsettled badges for owed live proof and upstream live failed", () => {
    const { container } = render(
      <FinishedBand
        items={[owedItem, failedLandedDependent]}
        now={1762979465000}
        onSelectItem={() => {}}
        onOpenArchive={() => {}}
      />,
    );
    const states = Array.from(container.querySelectorAll(".finished-band__state")).map((el) => el.textContent);
    expect(states).toEqual(["landed · owes live proof (1)", "landed · upstream live failed"]);
  });

  test("ItemDetailPane renders live-run criterion details, log path, and upstream live_proof_flags", () => {
    const detailData: ItemData = {
      item: {
        item_id: "item-protocol-step",
        title: "Protocol step",
        body_ref: "docs/design/test.md",
        design_doc: "",
        allowed_paths: [],
        projected_state: { state: "landed", raw_state: "landed" },
      },
      criteria: [
        {
          criterion_id: "c2",
          text: "Live staging product accepts request",
          state: "not-done",
          claim_class: "live-run",
          live_check: "product-live-smoke",
        },
      ],
      owed_proofs: owedItem.owed_proofs,
      live_runs: [
        {
          live_run_id: "live-run-1",
          check_id: "product-live-smoke",
          environment: "staging-product",
          result: "pass",
          evaluated_commit: "1111111111111111111111111111111111111111",
          log_path: ".tillr/loop/live-logs/staging-product/1111111-product-live-smoke.log",
        },
      ],
      live_proof_flags: flaggedDependent.live_proof_flags,
      verdicts: [],
      closed_blockers: [],
      blocked_by: [],
      decisions: [],
      attempts: [],
      runs: [],
      owner_decisions: [],
      state_moves: [],
      linked_alerts: [],
      work_summary: "",
    };

    const { container } = render(
      <ItemDetailPane
        itemId="item-protocol-step"
        item={detailData}
        loading={false}
        itemError={null}
        latestRun={null}
        updatedAtMs={1762979400000}
        selectedRunId={null}
        onSelectRun={() => {}}
        onRetry={() => {}}
        doc={{
          doc: undefined,
          pending: false,
          error: null,
          onRetry: () => {},
          baseUrl: "",
        }}
      />,
    );
    expect(container.textContent).toContain("live-run (product-live-smoke)");
    expect(container.textContent).toContain("owed on 1111111 (queued, drain; live runner)");
    expect(container.textContent).toContain("live-run-1 (pass)");
    expect(container.textContent).toContain(".tillr/loop/live-logs/staging-product/1111111-product-live-smoke.log");
    expect(container.textContent).toContain("Upstream live proof owed: item-protocol-step (c2 · product-live-smoke @ 1111111)");
  });
});
