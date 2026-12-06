import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { invalidationKey } from "../src/models/socket";
import { queryKeys } from "../src/models/queries";
import { envelope, snapshotData } from "./fixtures";
import type { DisabledTestEntry } from "../src/models/types";

const rows = [
  { kind: "landing", landing_id: "landing-a", item_id: "item-a", item_title: "Add queue burn-down strip", category: "feature", run_id: "run-a", pass_id: "pass-a", result: "squash-conflict", fix_run_id: "run-fix", trunk_before: "aaa", trunk_after: "aaa", at_ms: 1234, event_seq: 1, epistemic_state: "observed" },
  { kind: "acquittal", item_id: "item-b", run_id: "run-b", result: "trunk-already-red", fixer_item: "fix-red", red_sha: "red-commit", at_ms: 1500, event_seq: 2, epistemic_state: "observed" },
  { kind: "gap", trunk_before: "aaa", trunk_after: "ccc", at_ms: null, event_seq: 0, epistemic_state: "unobserved_seam" },
];
interface SetupOptions {
  disabledEntries?: DisabledTestEntry[];
  disabledFail?: boolean;
  controlRoom?: Record<string, unknown>;
}
function setup(hash: string, fail = false, options: SetupOptions = {}) {
 window.history.replaceState(null, "", hash);
 vi.stubGlobal("WebSocket", undefined);
 const fetch = vi.fn(async (path: string) => {
  if (path === "/api/v1/passes") return new Response(JSON.stringify(envelope([])));
  if (path === "/api/v1/snapshot") return new Response(JSON.stringify(envelope(snapshotData)));
  if (path === "/api/v1/control-room") {
   return new Response(JSON.stringify(envelope(options.controlRoom ?? {
    trunk: { state: "green", failing_checks: [] },
    hosted_ci: [],
   })));
  }
  if (path === "/api/v1/disabled-tests") {
   if (options.disabledFail) return new Response(JSON.stringify({error:{code:"git-unreadable",message:"disabled list unreadable"}}), {status:503});
   return new Response(JSON.stringify(envelope({ entries: options.disabledEntries ?? [] })));
  }
  if (path.startsWith("/api/v1/landings")) {
   if (fail) return new Response(JSON.stringify({error:{code:"table-absent",message:"landings table is missing"}}), {status:503});
   return new Response(JSON.stringify(envelope(path === "/api/v1/landings" ? {rows} : rows[0])));
  }
  throw new Error(`unexpected read: ${path}`);
 });
 vi.stubGlobal("fetch", fetch);
 const client = new QueryClient({defaultOptions:{queries:{retry:false}}});
 const view = render(<QueryClientProvider client={client}><App /></QueryClientProvider>);
 return { ...view, fetch, client };
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null,"","/"); });

test("landing invalidation reaches both the ledger and detail queries", () => {
 expect(invalidationKey("landings")).toEqual(queryKeys.landings());
 expect(queryKeys.landing("landing-a").slice(0,1)).toEqual(queryKeys.landings());
});

test("Trunk opens from its URL with repair links and an explicit untimed gap", async () => {
 const view = setup("/trunk");
 await view.findByRole("heading", {name:"Trunk & Releases"});
 await view.findByRole("link", {name:"Add queue burn-down strip"});
 expect(view.getByText("Feature")).toBeTruthy();
 expect(view.getByText("Squash conflict")).toBeTruthy();
 expect(view.getByRole("link", {name:"landing-a"}).getAttribute("href")).toBe("/landing/landing-a");
 expect(view.getByRole("link", {name:"Fix run run-fix"}).getAttribute("href")).toBe("/run/run-fix");
 expect(view.getByRole("link", {name:"Fixer item fix-red"}).getAttribute("href")).toBe("/item/fix-red");
 expect(view.getByRole("link", {name:"Red commit red-commit"}).getAttribute("href")).toContain("red-commit");
 expect(view.getByText(/Unrecorded trunk move/)).toBeTruthy();
 expect(view.queryByText(/CI:/)).toBeNull();
 fireEvent.keyDown(window, {key:"j"});
 expect((window.location.pathname + window.location.search)).toBe("/trunk");
 expect(view.fetch.mock.calls.every(([path]) => !String(path).includes("/items/"))).toBe(true);
 fireEvent.click(view.getByRole("link", {name:"landing-a"}));
 await waitFor(() => expect((window.location.pathname + window.location.search)).toBe("/landing/landing-a"));
 await view.findByRole("heading", {name:"Landing landing-a"});
 view.client.clear();
});

test("a red commit link opens its recorded relationships", async () => {
 const view = setup("/trunk?sha=red-commit");
 await view.findByRole("link", {name:"Fixer item fix-red"});
 expect(view.getByRole("heading", {name:"Trunk commit red-commit"})).toBeTruthy();
 expect(view.queryByRole("link", {name:"landing-a"})).toBeNull();
 expect(view.getByText("git show red-commit")).toBeTruthy();
 view.client.clear();
});

test("a bookmarked landing links its item, run and pass without a default queue selection", async () => {
 const view=setup("/landing/landing-a");
 await view.findByRole("heading", {name:"Landing landing-a"});
 expect((await view.findByRole("link", {name:"Item item-a"})).getAttribute("href")).toBe("/item/item-a");
 expect(view.getByRole("link", {name:"Run run-a"}).getAttribute("href")).toBe("/run/run-a");
 expect(view.getByRole("link", {name:"Pass pass-a"}).getAttribute("href")).toBe("/pass/pass-a");
 view.client.clear();
});

test("an unread ledger is not an empty trunk", async () => {
 const view=setup("/trunk",true);
 await view.findByText(/landings table is missing/);
 expect(view.queryByText("No landings recorded.")).toBeNull();
 expect(view.getByRole("button",{name:"Read it again"})).toBeTruthy();
 view.client.clear();
});

test("Trunk renders disabled tests with covering item link, uncovered state, and age", async () => {
 const view = setup("/trunk", false, {
  disabledEntries: [
   {
    selector: "go-test:tools/m:example.com/m:TestAlpha",
    source: "trunk-proof",
    failed_on: "def5678",
    first_line: "a_test.go:9: boom",
    listed_at: "2026-11-29T12:00:00Z",
    age_ms: 3600000,
    covering_item: "item-fix-alpha",
   },
   {
    selector: "go-test:tools/m:example.com/m:TestBeta",
    source: "hand",
    listed_at: null,
    age_ms: null,
    covering_item: null,
   },
  ],
 });
 await view.findByRole("heading", { name: "Disabled tests (2)" });
 const alpha = await view.findByText("go-test:tools/m:example.com/m:TestAlpha");
 expect(alpha.closest("li")?.textContent).toContain("trunk-proof");
 expect(alpha.closest("li")?.textContent).toContain("failed on def5678");
 expect(alpha.closest("li")?.textContent).toContain("listed 2026-11-29T12:00:00Z");
 expect(alpha.closest("li")?.textContent).toContain("a_test.go:9: boom");
 const link = view.getByRole("link", { name: "item-fix-alpha" });
 expect(link.getAttribute("href")).toBe("/item/item-fix-alpha");

 const beta = view.getByText("go-test:tools/m:example.com/m:TestBeta");
 expect(beta.closest("li")?.textContent).toContain("hand");
 expect(beta.closest("li")?.textContent).toContain("age unrecorded");
 expect(beta.closest("li")?.textContent).toContain("uncovered");
 view.client.clear();
});

test("Trunk renders disabled tests empty state", async () => {
 const view = setup("/trunk", false, { disabledEntries: [] });
 await view.findByRole("heading", { name: "Disabled tests (0)" });
 await view.findByText("No disabled tests.");
 view.client.clear();
});

test("Trunk renders disabled tests error state", async () => {
 const view = setup("/trunk", false, { disabledFail: true });
 await view.findByRole("heading", { name: "Disabled tests (0)" });
 await view.findByText(/Could not read disabled tests: disabled list unreadable/);
 view.client.clear();
});

test("Trunk & Proof Banner shows red status, heavy proof elapsed vs median, failing tests, active fixer, push lag, and CI chip", async () => {
 const view = setup("/trunk", false, {
  controlRoom: {
   trunk: {
    state: "red",
    red_sha: "deadbeef1234",
    failing_checks: ["go-test-tillr", "observatory-web"],
    heavy_proof_sha: "cafebabe5678",
    heavy_proof_elapsed_ms: 90000,
    heavy_proof_median_ms: 150000,
    active_fixer_item_id: "fixer-main-deadbeef",
    active_fixer_title: "Repair failing trunk check",
    active_fixer_run_id: "run-fixer-1",
   },
   hosted_ci: [
    { target: "origin/main", configured: true, conclusion: "failure", workflow: "ci-main", in_flight_commits: 1 },
   ],
  },
 });
 await view.findByText(/Local trunk red/);
 const banner = view.getByRole("region", { name: "Trunk and Proof Banner" });
 expect(banner.textContent).toContain("Local trunk red");
 expect(banner.textContent).toContain("cafebabe");
 expect(banner.textContent).toContain("1m 30s elapsed");
 expect(banner.textContent).toContain("median 2m 30s");
 expect(banner.textContent).toContain("go-test-tillr, observatory-web");
 expect(banner.textContent).toContain("CI: failing (ci-main)");
 const fixerLink = view.getByRole("link", { name: "Repair failing trunk check" });
 expect(fixerLink.getAttribute("href")).toBe("/item/fixer-main-deadbeef");
 view.client.clear();
});
