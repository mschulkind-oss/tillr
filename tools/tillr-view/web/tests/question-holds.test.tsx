// Slice 4 of the per-step question holds design: a partly built design's bar and tasks,
// each task's question links, the Roadmap tab, and the --write override controls (absent
// in read-only mode; each posts a reason, as tools/tillr-view/testdata/question-wait-bodies.json
// records and question_wait_http_test.go proves the server accepts).

import { readFileSync } from "node:fs";
import { join } from "node:path";

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { App } from "../src/App";
import { envelope, snapshotData } from "./fixtures";
import { Home } from "../src/components/Home";
import { ItemsView } from "../src/components/ItemsPasses";
import { RoadmapView } from "../src/components/RoadmapView";
import type { WaitingRow } from "../src/models/types";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });

const q = (id: string, title = `title of ${id}`) => ({ ref: `docs/design/gaps.md#${id}`, title, reason: `needs ${id}` });
const base = { where: "queue", mover: "owner", since: "today", class_source: "planner" };
const rollup = {
  design: "docs/design/gaps.md", total: 5, landed: 2, draining: 1, waiting: 2,
  tasks: [
    { item_id: "item-gaps-t1", state: "landed" },
    { item_id: "item-gaps-t3", state: "running" },
    { item_id: "item-gaps-t4", state: "blocked", questions: [q("OQ-2")] },
    { item_id: "item-gaps-t5", state: "blocked", questions: [q("OQ-1"), q("OQ-3")] },
  ],
};
const rows: WaitingRow[] = [
  { ...base, item_id: "item-design-gaps", place: 1, class: "waits on work", why: "waits-on-pieces", rollup },
  { ...base, item_id: "item-gaps-t4", place: 2, class: "needs you", why: "question-open", question_refs: [q("OQ-2")] },
];
const vantage = "http://vantage.test";

test("a design row shows the segmented bar and expands its tasks inline", () => {
  window.history.replaceState(null, "", "/items?state=unlanded");
  render(<ItemsView waiting={rows} vantageBaseUrl={vantage} />);
  expect(screen.getByLabelText("Design progress").textContent).toBe("2 landed · 1 running · 2 waiting on you");
  expect(document.querySelector('[data-task="item-gaps-t4"]')).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Show tasks" }));
  expect(document.querySelector('[data-task="item-gaps-t4"]')).not.toBeNull();
  expect(document.querySelector('[data-task="item-gaps-t1"]')).not.toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Hide tasks" }));
  expect(document.querySelector('[data-task="item-gaps-t4"]')).toBeNull();
});

test("each question is a Vantage link with its title and reason", () => {
  window.history.replaceState(null, "", "/items?state=unlanded");
  render(<ItemsView waiting={rows} vantageBaseUrl={vantage} />);
  const link = document.querySelector<HTMLAnchorElement>('tr[data-row-id="item-gaps-t4"] a.question__link')!;
  expect(link.getAttribute("href")).toBe("http://vantage.test/#/docs/design/gaps.md#OQ-2");
  expect(link.textContent).toBe("OQ-2");
  expect(document.querySelector('tr[data-row-id="item-gaps-t4"]')!.textContent).toContain("title of OQ-2");
  expect(document.querySelector('tr[data-row-id="item-gaps-t4"]')!.textContent).toContain("needs OQ-2");
});

test("Home shows the same bar and, without a Vantage base, inert question chips", () => {
  render(<Home waiting={rows} />);
  expect(screen.getByLabelText("Design progress").textContent).toBe("2 landed · 1 running · 2 waiting on you");
  expect(document.querySelector("a.question__link")).toBeNull();
  expect(document.querySelector(".question__link--inert")).not.toBeNull();
});

test("the read-only views carry no Release or Hold control", () => {
  window.history.replaceState(null, "", "/items?state=unlanded");
  render(<ItemsView waiting={rows} vantageBaseUrl={vantage} />);
  fireEvent.click(screen.getByRole("button", { name: "Show tasks" }));
  expect(screen.queryByRole("button", { name: /^Release/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Hold item/ })).toBeNull();
});

test("the Roadmap tab lists each entry with its summary and waiting tasks", () => {
  render(<RoadmapView baseUrl={vantage} data={{ entries: [
    { position: 24, design: "docs/design/gaps.md", status: "partly built", summary: "4/6 landed, 2 waiting", rollup, waiting: [rollup.tasks[2]] },
    { position: 25, design: "docs/design/other.md", status: "not planned", summary: "", rollup: null },
  ] }} />);
  const entry = document.querySelector('li[data-design="docs/design/gaps.md"]')!;
  expect(entry.textContent).toContain("[partly built: 4/6 landed, 2 waiting]");
  expect(entry.querySelector("a.question__link")!.getAttribute("href")).toBe("http://vantage.test/#/docs/design/gaps.md#OQ-2");
  expect(document.querySelector('li[data-design="docs/design/other.md"]')!.textContent).toContain("[not planned]");
});

test("the Roadmap nav link opens the tab, which reads /api/v1/roadmap", async () => {
  window.history.replaceState(null, "", "/roadmap");
  vi.stubGlobal("WebSocket", class { close() {} });
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    switch (new URL(String(input), "http://localhost").pathname) {
      case "/api/v1/snapshot": return new Response(JSON.stringify(envelope(snapshotData)));
      case "/api/v1/passes": return new Response(JSON.stringify(envelope([])));
      case "/api/v1/roadmap": return new Response(JSON.stringify(envelope({ entries: [{ position: 1, design: "docs/design/gaps.md", status: "partly built", summary: "1/2 landed", rollup: null }] })));
      default: throw new Error(`Unexpected route: ${input}`);
    }
  });
  vi.stubGlobal("fetch", fetch);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><App /></QueryClientProvider>);
  await screen.findByText("[partly built: 1/2 landed]");
  expect(screen.getByRole("link", { name: "Roadmap" }).getAttribute("href")).toBe("/roadmap");
});

test("Home and Items show the drain why's question_holds as Vantage chips", () => {
  const whyRow: WaitingRow = { ...base, item_id: "item-gaps-t5", place: 3, class: "needs you", why: "question-open", question_holds: [q("OQ-3")] };
  render(<Home waiting={[whyRow]} vantageBaseUrl={vantage} />);
  expect(document.querySelector<HTMLAnchorElement>("a.question__link")!.getAttribute("href")).toBe("http://vantage.test/#/docs/design/gaps.md#OQ-3");
  cleanup();
  window.history.replaceState(null, "", "/items?state=unlanded");
  render(<ItemsView waiting={[whyRow]} vantageBaseUrl={vantage} />);
  expect(document.querySelector('tr[data-row-id="item-gaps-t5"]')!.textContent).toContain("title of OQ-3");
});

// The bodies the server's own test feeds through parseQuestionWaitRequest and the live handler.
const serverBodies = JSON.parse(readFileSync(join(__dirname, "../../testdata/question-wait-bodies.json"), "utf8")) as Record<"drop" | "none" | "add", { op: string; ref?: string; reason: string }>;

function stubQuestionWait() {
  const posted: unknown[] = [];
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    expect(String(input)).toMatch(/^\/api\/v1\/items\/[^/]+\/question-wait$/);
    expect(init?.method).toBe("POST");
    posted.push(JSON.parse(String(init?.body)));
    return new Response(JSON.stringify(envelope({ item_id: "x", op: "drop", ref: "", reason: "", actor: "owner" })));
  });
  vi.stubGlobal("fetch", fetch);
  return { fetch, posted };
}

test("in write mode Release, Release all and Hold post the reason the server requires", async () => {
  const { fetch, posted } = stubQuestionWait();
  const changed = vi.fn();
  window.history.replaceState(null, "", "/items?state=unlanded");
  render(<ItemsView waiting={rows} vantageBaseUrl={vantage} writesEnabled onQuestionsChanged={changed} />);
  fireEvent.click(screen.getByRole("button", { name: "Show tasks" }));
  // The design row's expanded tasks (each task also has its own row with the same controls).
  const task = (id: string) => within(document.querySelector<HTMLElement>(`[data-task="${id}"]`)!);
  const reasonFor = (id: string) => task(id).getByLabelText(`Reason for changing ${id}'s question waits`);
  expect(task("item-gaps-t1").queryByRole("button", { name: /^Hold/ })).toBeNull();

  const release = task("item-gaps-t4").getByRole("button", { name: "Release item-gaps-t4 from docs/design/gaps.md#OQ-2" }) as HTMLButtonElement;
  expect(release.disabled).toBe(true);
  fireEvent.click(release);
  expect(fetch).not.toHaveBeenCalled();
  fireEvent.change(reasonFor("item-gaps-t4"), { target: { value: `  ${serverBodies.drop.reason} ` } });
  fireEvent.click(release);
  await waitFor(() => expect(posted).toEqual([serverBodies.drop]));
  expect(fetch.mock.calls[0][0]).toBe("/api/v1/items/item-gaps-t4/question-wait");

  const all = task("item-gaps-t5").getByRole("button", { name: "Release item-gaps-t5 from every question" }) as HTMLButtonElement;
  expect(all.disabled).toBe(true);
  fireEvent.change(reasonFor("item-gaps-t5"), { target: { value: serverBodies.none.reason } });
  fireEvent.click(all);
  await waitFor(() => expect(posted).toEqual([serverBodies.drop, serverBodies.none]));

  const hold = task("item-gaps-t4").getByRole("button", { name: "Hold item-gaps-t4" }) as HTMLButtonElement;
  fireEvent.change(task("item-gaps-t4").getByLabelText("Question to hold item-gaps-t4 on"), { target: { value: serverBodies.add.ref } });
  expect(hold.disabled).toBe(true);
  fireEvent.change(reasonFor("item-gaps-t4"), { target: { value: serverBodies.add.reason } });
  fireEvent.click(hold);
  await waitFor(() => expect(posted).toEqual([serverBodies.drop, serverBodies.none, serverBodies.add]));
  for (const body of posted) expect(String((body as { reason?: string }).reason ?? "").trim()).not.toBe("");
  expect(changed).toHaveBeenCalledTimes(3);
});

test("a refused override shows the server's message and the task row carries controls too", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: { code: "bad-request", message: "reason is required" } }), { status: 400 })));
  render(<Home waiting={[rows[1]]} vantageBaseUrl={vantage} writesEnabled />);
  fireEvent.change(screen.getByLabelText("Reason for changing item-gaps-t4's question waits"), { target: { value: "x" } });
  fireEvent.click(screen.getByRole("button", { name: "Release item-gaps-t4 from docs/design/gaps.md#OQ-2" }));
  expect((await screen.findByRole("alert")).textContent).toContain("reason is required");
});

test("read-only Home carries no override control either", () => {
  render(<Home waiting={rows} vantageBaseUrl={vantage} />);
  fireEvent.click(screen.getByRole("button", { name: "Show tasks" }));
  expect(screen.queryByRole("button", { name: /^Release/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Hold/ })).toBeNull();
  expect(screen.queryByLabelText(/^Reason for changing/)).toBeNull();
});
