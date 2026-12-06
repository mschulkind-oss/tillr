import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { HomeAlertsPanel, isAlertsPromoted } from "../src/components/AlertsPage";
import type {
  AlertDetailData,
  AlertsData,
  AlertEpisodeView,
  ControlRoomAlerts,
} from "../src/models/types";
import { blockedItemData, envelope, snapshotData } from "./fixtures";

class SilentSocket {
  close() {}
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

const ep1: AlertEpisodeView = {
  alert_id: "alert-ep1",
  rule_id: "fast-gate-run-slow",
  subject_key: "go-build",
  episode_num: 2,
  state: "open",
  settlement_state: "uninvestigated",
  severity: "high",
  condition_fingerprint: "fp-1",
  opened_seq: 10,
  opened_at: Date.parse("2026-11-26T01:00:00Z"),
  last_observed_seq: 14,
  last_observed_at: Date.parse("2026-11-26T01:05:00Z"),
  observation_count: 3,
  unsettled_for_ms: 840_000,
  variables: { slowest_check: "go-build" },
  variables_json: '{"slowest_check":"go-build"}',
  bundle_json: '{"duration_ms":42000}',
  linked_items: [
    {
      alert_id: "alert-ep1",
      item_id: "item-fix-1",
      item_title: "Speed up go-build",
      item_state: "working",
      relation: "fix-fault",
      linked_at: Date.parse("2026-11-26T01:06:00Z"),
      linked_by: "operator-session",
      event_seq: 15,
      active_silence: false,
    },
  ],
  latest_transition: {
    seq: 15,
    timestamp: Date.parse("2026-11-26T01:06:00Z"),
    state_change: "item-linked",
    kind: "watch.alert.item-linked",
    actor: "operator-session",
    detail: "item-fix-1",
  },
};

const ep2: AlertEpisodeView = {
  alert_id: "alert-ep2",
  rule_id: "package-frequent-red",
  subject_key: "tools/flaky",
  episode_num: 1,
  state: "resolved",
  settlement_state: "settled",
  severity: "warning",
  condition_fingerprint: "fp-2",
  opened_seq: 5,
  opened_at: Date.parse("2026-11-25T20:00:00Z"),
  last_observed_seq: 6,
  last_observed_at: Date.parse("2026-11-25T20:05:00Z"),
  observation_count: 1,
  resolved_seq: 7,
  resolved_at: Date.parse("2026-11-25T20:10:00Z"),
  resolved_reason: "condition-cleared",
  variables: { package: "tools/flaky" },
  variables_json: '{"package":"tools/flaky"}',
  outcome: "fix-rule",
  linked_items: [],
};

function makeAlertsData(episodes: AlertEpisodeView[] = [ep1, ep2], absent = false): AlertsData {
  return {
    absent,
    counts: {
      total: episodes.length,
      active: episodes.filter((e) => e.state !== "resolved").length,
      open: episodes.filter((e) => e.state === "open").length,
      acknowledged: episodes.filter((e) => e.state === "acknowledged").length,
      silenced: episodes.filter((e) => e.state === "silenced").length,
      resolved: episodes.filter((e) => e.state === "resolved").length,
      unsettled: episodes.filter((e) => e.settlement_state !== "settled").length,
      uninvestigated: episodes.filter((e) => e.settlement_state === "uninvestigated").length,
      investigating: episodes.filter((e) => e.settlement_state === "investigating").length,
      investigated: episodes.filter((e) => e.settlement_state === "investigated").length,
      settled: episodes.filter((e) => e.settlement_state === "settled").length,
      active_silences: absent ? 0 : 1,
    },
    episodes,
    active_silences: absent
      ? []
      : [
          {
            silence_id: "sil-1",
            rule_id: "package-frequent-red",
            vars: { package: "tools/flaky" },
            vars_json: '{"package":"tools/flaky"}',
            tracking_item_id: "item-fix-1",
            tracking_item_title: "Speed up go-build",
            tracking_item_state: "working",
            created_by: "operator-session",
            created_at: Date.parse("2026-11-26T00:30:00Z"),
            reason: "known flake",
            investigation_cause: "race in test",
            investigation_evidence: "run-123",
            source_alert_id: "alert-ep2",
            silence_until_ms: Date.parse("2026-11-26T06:00:00Z"),
          },
        ],
  };
}

function makeAlertDetail(ep: AlertEpisodeView = ep1, withTransitions = true): AlertDetailData {
  return {
    absent: false,
    episode: ep,
    transitions: withTransitions
      ? [
          {
            seq: 10,
            timestamp: Date.parse("2026-11-26T01:00:00Z"),
            state_change: "fired",
            kind: "watch.alert.opened",
            actor: "watch-evaluator",
            detail: "threshold exceeded",
          },
          {
            seq: 12,
            timestamp: Date.parse("2026-11-26T01:02:00Z"),
            state_change: "tracked",
            kind: "watch.alert.tracked",
            actor: "not recorded",
          },
        ]
      : [],
    linked_items: ep.linked_items,
    related_episodes: [
      {
        ...ep,
        alert_id: "alert-ep0",
        episode_num: 1,
        state: "resolved",
        settlement_state: "settled",
      },
    ],
  };
}

function mountRoute(
  initialRoute: string,
  options: {
    alertsData?: AlertsData;
    alertDetail?: AlertDetailData;
    linkedAlertsOnItem?: boolean;
    controlRoomAlerts?: ControlRoomAlerts;
    controlRoomError?: boolean;
  } = {},
) {
  window.history.replaceState(null, "", initialRoute);
  vi.stubGlobal("WebSocket", SilentSocket);
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    switch (url.pathname) {
      case "/api/v1/snapshot":
        return new Response(JSON.stringify(envelope(snapshotData)));
      case "/api/v1/passes":
        return new Response(JSON.stringify(envelope([])));
      case "/api/v1/why":
        return new Response(
          JSON.stringify(
            envelope({
              rows: [],
              summary: { lanes_busy: 0, lanes_offered: 0, running: 0, could_run: 0, held: {} },
            }),
          ),
        );
      case "/api/v1/lanes":
        return new Response(JSON.stringify(envelope([])));
      case "/api/v1/control-room":
        if (options.controlRoomError) {
          return new Response(
            JSON.stringify({
              error: { code: "store-unreadable", message: "control room alerts unavailable" },
            }),
            { status: 503 },
          );
        }
        return new Response(
          JSON.stringify(
            envelope({
              generated_at: "2026-12-06T12:00:00Z",
              empty: false,
              trunk: { state: "green", failing_checks: [] },
              capacity: {
                available: true,
                partial: false,
                lane_cap: 2,
                active_ordinary: 0,
                active_express: 0,
                idle_reasons: {},
              },
              alerts: options.controlRoomAlerts ?? {
                absent: false,
                active: 0,
                being_fixed: 0,
                fix_queued: 0,
                triaging: 0,
                unhandled: 0,
                rows: [],
              },
              oq_runway: {
                before_first_skip: 0,
                current_milestone_ready: 0,
                total_queue_ready: 0,
                held_on_open_rulings: 0,
                vantage_unavailable: false,
              },
              active_work: { active_runs: 0, by_milestone: {}, by_category: {} },
              throughput: [],
              queue_trends: {},
              efficiency: [],
              hosted_ci: [],
              anomalies: [],
            }),
          ),
        );
      case "/api/v1/alerts": {
        const base = options.alertsData ?? makeAlertsData();
        const state = url.searchParams.get("state") ?? "";
        const rule = url.searchParams.get("rule") ?? "";
        const severity = url.searchParams.get("severity") ?? "";
        const settlement = url.searchParams.get("settlement") ?? "";
        const triage = url.searchParams.get("triage") ?? "";
        const filtered = base.episodes.filter(
          (e) =>
            (!state || e.state === state) &&
            (!rule || e.rule_id === rule) &&
            (!severity || e.severity === severity) &&
            (!settlement || e.settlement_state === settlement) &&
            (!triage || (e.triage?.state ?? "untriaged") === triage),
        );
        return new Response(
          JSON.stringify(envelope({ ...base, episodes: filtered })),
        );
      }
      case "/api/v1/alerts/alert-ep1":
        return new Response(
          JSON.stringify(envelope(options.alertDetail ?? makeAlertDetail())),
        );
      case "/api/v1/items/item-fix-1":
      case "/api/v1/items/item-1":
        return new Response(
          JSON.stringify(
            envelope({
              ...blockedItemData,
              item: { ...blockedItemData.item, item_id: url.pathname.split("/").pop()! },
              linked_alerts:
                options.linkedAlertsOnItem === false
                  ? []
                  : [
                      {
                        alert_id: "alert-ep1",
                        rule_id: "fast-gate-run-slow",
                        subject_key: "go-build",
                        state: "open",
                        settlement_state: "uninvestigated",
                        severity: "high",
                        relation: "fix-fault",
                        linked_at: Date.parse("2026-11-26T01:06:00Z"),
                        linked_by: "operator-session",
                        event_seq: 15,
                      },
                    ],
            }),
          ),
        );
      case "/api/v1/items/item-fix-1/doc":
      case "/api/v1/items/item-1/doc":
        return new Response(
          JSON.stringify(
            envelope({
              item_id: url.pathname.split("/")[4],
              path: "docs/design/test.md",
              frontmatter: null,
              anchor: "",
              open_questions: 0,
              questions_state: "questions-ok",
              bytes: 10,
            }),
          ),
        );
      default:
        throw new Error(`Unexpected route: ${input}`);
    }
  });
  vi.stubGlobal("fetch", fetch);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <App />
    </QueryClientProvider>,
  );
  return { ...view, fetch, client };
}

describe("Observatory alerts UI (Slice 8)", () => {
  test("Alerts ledger renders episodes, silences, and filters via URL", async () => {
    const { fetch } = mountRoute("/internals/alerts");
    const episodesRegion = await screen.findByRole("region", { name: "Alert episodes" });
    expect(within(episodesRegion).getByText("alert-ep1")).toBeTruthy();
    expect(within(episodesRegion).getByText("alert-ep2")).toBeTruthy();
    expect(within(episodesRegion).getByText("slowest_check=go-build")).toBeTruthy();
    expect(within(episodesRegion).getByText("uninvestigated · unsettled 14m")).toBeTruthy();
    expect(screen.getByText("sil-1")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("State filter"), { target: { value: "open" } });
    await waitFor(() => expect(window.location.search).toBe("?state=open"));
    await waitFor(() => expect(within(episodesRegion).queryByText("alert-ep2")).toBeNull());
    expect(screen.getByRole("link", { name: "Clear filters" }).getAttribute("href")).toBe(
      "/internals/alerts",
    );
    expect(within(episodesRegion).getByText("alert-ep1")).toBeTruthy();
    expect(
      fetch.mock.calls.some(([u]) => String(u) === "/api/v1/alerts?state=open"),
    ).toBe(true);

    fireEvent.change(screen.getByLabelText("State filter"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Severity filter"), { target: { value: "warning" } });
    await waitFor(() => expect(window.location.search).toBe("?severity=warning"));
    await waitFor(() => expect(within(episodesRegion).queryByText("alert-ep1")).toBeNull());
    expect(within(episodesRegion).getByText("alert-ep2")).toBeTruthy();
    expect(
      fetch.mock.calls.some(([u]) => String(u) === "/api/v1/alerts?severity=warning"),
    ).toBe(true);
  });

  test("Alerts ledger handles absent alert table without error", async () => {
    mountRoute("/internals/alerts", { alertsData: makeAlertsData([], true) });
    await screen.findByText("No watch alert table in this store yet.");
  });

  test("AlertPage shows transition history with not recorded actor, bundle, related episodes, and navigates to ItemPage", async () => {
    mountRoute("/alert/alert-ep1");
    await screen.findByText("threshold exceeded");
    expect(screen.getByText("watch-evaluator")).toBeTruthy();
    expect(screen.getByText("not recorded")).toBeTruthy();
    expect(screen.getByText(/"duration_ms": 42000/)).toBeTruthy();
    expect(screen.getByText("alert-ep0")).toBeTruthy();

    // Navigate from AlertPage linked item to ItemPage
    const itemLink = screen.getByRole("link", { name: /item-fix-1/ });
    fireEvent.click(itemLink);
    await screen.findByRole("region", { name: "Linked alerts" });
    expect(window.location.pathname).toBe("/item/item-fix-1");
    expect(screen.getByRole("link", { name: "alert-ep1" })).toBeTruthy();

    // Navigate back from ItemPage linked alert to AlertPage
    fireEvent.click(screen.getByRole("link", { name: "alert-ep1" }));
    await waitFor(() => expect(window.location.pathname).toBe("/alert/alert-ep1"));
  });

  test("AlertPage shows explicit message when no transition events are recorded", async () => {
    mountRoute("/alert/alert-ep1", { alertDetail: makeAlertDetail(ep1, false) });
    await screen.findByText(/No transition events are recorded for this episode/);
  });

  test("HomeAlertsPanel promotes Watch alerts card when a high-severity or unsettled alert is active", async () => {
    const data = makeAlertsData([ep1, ep2]);
    render(<HomeAlertsPanel data={data} promoted={isAlertsPromoted(data)} />);
    expect(screen.getByText("alert-ep1")).toBeTruthy();
    const region = screen.getByRole("region", { name: "Watch alerts" });
    expect(region.getAttribute("data-promoted")).toBe("true");
  });

  test("HomeAlertsPanel places Watch alerts card unpromoted when no high/unsettled/owner-escalated alert is active", async () => {
    const data = makeAlertsData([ep2]);
    render(<HomeAlertsPanel data={data} promoted={isAlertsPromoted(data)} />);
    expect(screen.getByText("No active or unsettled watch alerts.")).toBeTruthy();
    const region = screen.getByRole("region", { name: "Watch alerts" });
    expect(region.getAttribute("data-promoted")).toBe("false");
  });

  test("ItemPage shows explicit empty state when no alerts are linked", async () => {
    mountRoute("/item/item-1", { linkedAlertsOnItem: false });
    await screen.findByText("No alerts linked to this item.");
    expect(screen.queryByLabelText("Linked alert badges")).toBeNull();
  });
});

describe("Observatory triage outcomes, panels, and item alert badges (Slice 7)", () => {
  const epEscalated: AlertEpisodeView = {
    alert_id: "alert-esc-1",
    rule_id: "drain-lane-refused",
    subject_key: "lane-1",
    episode_num: 1,
    state: "open",
    settlement_state: "settled",
    severity: "warning",
    condition_fingerprint: "fp-esc",
    opened_seq: 20,
    opened_at: Date.parse("2026-11-26T02:00:00Z"),
    last_observed_seq: 21,
    last_observed_at: Date.parse("2026-11-26T02:01:00Z"),
    observation_count: 1,
    variables: { lane_id: "lane-1" },
    variables_json: '{"lane_id":"lane-1"}',
    outcome: "fix-fault",
    item_link_kind: "linked",
    tracking_item_id: "item-fix-1",
    escalated_to: "operator-session",
    triage: {
      state: "escalated",
      outcome: "escalated",
      outcome_kind: "fix-fault",
      run_id: "run-triage-esc",
      item_id: "item-fix-1",
      finding: "leftover files require manual cleanup",
      triaged_at: Date.parse("2026-11-26T02:02:00Z"),
    },
    linked_items: [
      {
        alert_id: "alert-esc-1",
        item_id: "item-fix-1",
        item_title: "Speed up go-build",
        item_state: "working",
        relation: "fix-fault",
        linked_at: Date.parse("2026-11-26T02:02:00Z"),
        linked_by: "tillr-triage",
        event_seq: 22,
        active_silence: false,
      },
    ],
  };

  const epTriageSettled: AlertEpisodeView = {
    alert_id: "alert-triaged-1",
    rule_id: "fast-gate-run-slow",
    subject_key: "go-test",
    episode_num: 1,
    state: "open",
    settlement_state: "settled",
    severity: "warning",
    condition_fingerprint: "fp-tri",
    opened_seq: 30,
    opened_at: Date.parse("2026-11-26T03:00:00Z"),
    last_observed_seq: 30,
    last_observed_at: Date.parse("2026-11-26T03:00:00Z"),
    observation_count: 1,
    variables: { slowest_check: "go-test" },
    variables_json: '{"slowest_check":"go-test"}',
    outcome: "fix-fault",
    item_link_kind: "filed",
    tracking_item_id: "item-fix-1",
    triage: {
      state: "settled",
      outcome: "filed",
      outcome_kind: "fix-fault",
      run_id: "run-triage-filed",
      item_id: "item-fix-1",
      finding: "go-test exceeded 60s threshold",
      triaged_at: Date.parse("2026-11-26T03:01:00Z"),
    },
    linked_items: [
      {
        alert_id: "alert-triaged-1",
        item_id: "item-fix-1",
        item_title: "Speed up go-build",
        item_state: "working",
        relation: "fix-fault",
        linked_at: Date.parse("2026-11-26T03:01:00Z"),
        linked_by: "tillr-triage",
        event_seq: 31,
        active_silence: false,
      },
    ],
  };

  function makeTriageAlertsData(): AlertsData {
    const base = makeAlertsData([ep1, epEscalated, epTriageSettled]);
    return {
      ...base,
      counts: {
        ...base.counts,
        escalated: 1,
        triage: {
          untriaged: 1,
          triaging: 0,
          settled: 1,
          escalated: 1,
        },
      },
    };
  }

  test("Alerts ledger renders unsettled/escalated leading, settled inside tillr with run and item links, and active silences", async () => {
    const { fetch } = mountRoute("/internals/alerts", { alertsData: makeTriageAlertsData() });

    const unsettledPanel = await screen.findByRole("region", {
      name: "Unsettled and escalated alerts",
    });
    const settledPanel = screen.getByRole("region", { name: "Settled inside tillr" });
    const silencesPanel = screen.getByRole("region", { name: "Active silences" });

    // Unsettled and escalated panel leads and contains both unsettled ep1 and escalated epEscalated.
    expect(within(unsettledPanel).getByText("alert-ep1")).toBeTruthy();
    expect(within(unsettledPanel).getByText("alert-esc-1")).toBeTruthy();
    expect(within(unsettledPanel).getByRole("link", { name: "run-triage-esc" })).toBeTruthy();
    expect(within(unsettledPanel).queryByText("alert-triaged-1")).toBeNull();

    // Settled inside tillr panel shows triage-settled episode linking to triage run and tracking item.
    expect(within(settledPanel).getByText("alert-triaged-1")).toBeTruthy();
    expect(
      within(settledPanel).getByRole("link", { name: "run-triage-filed" }).getAttribute("href"),
    ).toBe("/run/run-triage-filed");
    expect(
      within(settledPanel).getByRole("link", { name: /item-fix-1/ }).getAttribute("href"),
    ).toBe("/item/item-fix-1");
    expect(within(settledPanel).getByText("go-test exceeded 60s threshold")).toBeTruthy();

    // Active silences panel follows.
    expect(within(silencesPanel).getByText("sil-1")).toBeTruthy();

    // Verify DOM order: unsettled/escalated -> settled inside tillr -> active silences.
    expect(
      unsettledPanel.compareDocumentPosition(settledPanel) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(
      settledPanel.compareDocumentPosition(silencesPanel) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();

    // Filter by triage state via URL.
    fireEvent.change(screen.getByLabelText("Triage filter"), { target: { value: "settled" } });
    await waitFor(() => expect(window.location.search).toBe("?triage=settled"));
    await waitFor(() =>
      expect(
        fetch.mock.calls.some(([u]) => String(u) === "/api/v1/alerts?triage=settled"),
      ).toBe(true),
    );
  });

  test("HomeAlertsPanel promotes escalated alerts and reports triage counts", async () => {
    const escalatedOnly = makeAlertsData([epEscalated]);
    escalatedOnly.counts.escalated = 1;
    escalatedOnly.counts.triage = { untriaged: 0, triaging: 0, settled: 0, escalated: 1 };

    render(<HomeAlertsPanel data={escalatedOnly} promoted={isAlertsPromoted(escalatedOnly)} />);
    expect(screen.getByText("alert-esc-1")).toBeTruthy();
    const region = screen.getByRole("region", { name: "Watch alerts" });
    expect(region.getAttribute("data-promoted")).toBe("true");
    expect(within(region).getByRole("link", { name: "run-triage-esc" })).toBeTruthy();
    expect(region.textContent).toContain("1 escalated");
  });

  test("AlertPage renders triage metadata, triage run link, and triage transitions", async () => {
    const detail: AlertDetailData = {
      absent: false,
      episode: epEscalated,
      transitions: [
        {
          seq: 20,
          timestamp: Date.parse("2026-11-26T02:00:00Z"),
          state_change: "triage-started",
          kind: "watch.alert.triage-started",
          actor: "tillr-triage",
          detail: "run-triage-esc",
        },
        {
          seq: 21,
          timestamp: Date.parse("2026-11-26T02:02:00Z"),
          state_change: "triaged",
          kind: "watch.alert.triaged",
          actor: "tillr-triage",
          detail: "escalated fix-fault · (item-fix-1) · run run-triage-esc",
        },
        {
          seq: 22,
          timestamp: Date.parse("2026-11-26T02:02:01Z"),
          state_change: "escalated",
          kind: "watch.alert.escalated",
          actor: "tillr-triage",
          detail: "to operator-session · escalated",
        },
      ],
      linked_items: epEscalated.linked_items,
      related_episodes: [],
    };
    mountRoute("/alert/alert-ep1", { alertDetail: detail });

    await screen.findByText("leftover files require manual cleanup");
    expect(screen.getByRole("link", { name: "run-triage-esc" }).getAttribute("href")).toBe(
      "/run/run-triage-esc",
    );
    const transitions = screen.getByRole("region", { name: "Transition history" });
    expect(within(transitions).getByText("triage-started")).toBeTruthy();
    expect(within(transitions).getByText("triaged")).toBeTruthy();
    expect(within(transitions).getByText("escalated")).toBeTruthy();
  });

  test("ItemPage renders linked-alert badges in the item header that navigate to AlertPage", async () => {
    mountRoute("/item/item-fix-1");
    const badges = await screen.findByLabelText("Linked alert badges");
    const badgeLink = within(badges).getByRole("link", {
      name: /alert alert-ep1 · fast-gate-run-slow \(fix-fault\)/,
    });
    expect(badgeLink.getAttribute("href")).toBe("/alert/alert-ep1");

    fireEvent.click(badgeLink);
    await waitFor(() => expect(window.location.pathname).toBe("/alert/alert-ep1"));
  });
});

describe("Tier 1 Alerts & Handling (/alerts)", () => {
  test("renders handling states, plain-English summaries with muted rule IDs, and fix item click-throughs", async () => {
    mountRoute("/alerts", {
      controlRoomAlerts: {
        absent: false,
        active: 4,
        being_fixed: 1,
        fix_queued: 1,
        triaging: 1,
        unhandled: 1,
        rows: [
          {
            alert_id: "a-unhandled",
            rule_id: "fast-gate-run-slow",
            severity: "high",
            handling_status: "Unhandled",
            summary: "Fast gate checks are taking longer than normal on go-build",
            age_ms: 840_000,
          },
          {
            alert_id: "a-fixing",
            rule_id: "package-frequent-red",
            severity: "warning",
            handling_status: "Being fixed",
            summary: "tools/flaky has failed repeatedly across recent runs",
            age_ms: 3_600_000,
            linked_item_id: "item-fix-1",
            linked_item_title: "Speed up go-build",
            linked_item_state: "working",
          },
          {
            alert_id: "a-queued",
            rule_id: "lane-stalled",
            severity: "warning",
            handling_status: "Fix queued",
            summary: "A build lane has stopped making progress",
            age_ms: 600_000,
            linked_item_id: "item-fix-2",
            linked_item_title: "Unblock stalled build lane",
            linked_item_state: "ready",
          },
          {
            alert_id: "a-triaging",
            rule_id: "disk-pressure",
            severity: "high",
            handling_status: "Triaging",
            summary: "Workspace scratch disk usage is above threshold",
            age_ms: 120_000,
          },
        ],
      },
    });

    const main = await screen.findByRole("main", { name: "Alerts & Handling" });
    await within(main).findByText("Unhandled · 14m");
    expect(within(main).getByText("Being fixed")).toBeTruthy();
    expect(within(main).getByText("Fix queued")).toBeTruthy();
    expect(within(main).getByText("Triaging")).toBeTruthy();

    expect(
      within(main).getByRole("link", { name: "Raw alert ledger →" }).getAttribute("href"),
    ).toBe("/internals/alerts");

    const unhandledCard = main.querySelector('[data-alert-id="a-unhandled"]') as HTMLElement;
    expect(unhandledCard.className).toContain("alerts-handling__card--unhandled");
    expect(within(unhandledCard).getByText("fast-gate-run-slow").className).toContain("muted");
    expect(
      within(unhandledCard).getByText(
        "Fast gate checks are taking longer than normal on go-build",
      ),
    ).toBeTruthy();
    expect(within(unhandledCard).getByText("No fix item linked")).toBeTruthy();

    const fixingCard = main.querySelector('[data-alert-id="a-fixing"]') as HTMLElement;
    expect(fixingCard.className).toContain("alerts-handling__card--fixing");
    expect(within(fixingCard).getByText("package-frequent-red").className).toContain("muted");
    const fixLink = within(fixingCard).getByRole("link", { name: "Speed up go-build" });
    expect(fixLink.getAttribute("href")).toBe("/item/item-fix-1");

    fireEvent.click(fixLink);
    await waitFor(() => expect(window.location.pathname).toBe("/item/item-fix-1"));
  });

  test("renders explicit healthy empty copy when no alerts are active", async () => {
    mountRoute("/alerts", {
      controlRoomAlerts: {
        absent: false,
        active: 0,
        being_fixed: 0,
        fix_queued: 0,
        triaging: 0,
        unhandled: 0,
        rows: [],
      },
    });

    const empty = await screen.findByText("No active alerts — all watch checks are clear.");
    const banner = empty.closest("[role='status']") as HTMLElement;
    expect(banner.className).toContain("alerts-handling__empty--clear");
    expect(banner.querySelector(".state-glyph")).toBeTruthy();
  });

  test("renders explicit unavailable copy when alert store is absent", async () => {
    mountRoute("/alerts", {
      controlRoomAlerts: {
        absent: true,
        active: 0,
        being_fixed: 0,
        fix_queued: 0,
        triaging: 0,
        unhandled: 0,
        rows: [],
      },
    });

    const absent = await screen.findByText(
      "Alerts unavailable — the alert store could not be read.",
    );
    const banner = absent.closest("[role='alert']") as HTMLElement;
    expect(banner.className).toContain("alerts-handling__empty--absent");
    expect(banner.querySelector(".state-glyph")).toBeTruthy();
  });

  test("renders refusal state when /api/v1/control-room fails", async () => {
    mountRoute("/alerts", { controlRoomError: true });
    await screen.findByText(/control room alerts unavailable/);
  });
});
