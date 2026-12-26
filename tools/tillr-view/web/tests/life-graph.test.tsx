import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { LifeGraph } from "../src/components/LifeGraph";
import type { ItemLife, LifeNode } from "../src/models/types";

afterEach(cleanup);
const n = (id: string, extra: Partial<LifeNode> = {}): LifeNode => ({ id, kind: "work", state: "done", fog: false, layer: 0, chain: -1, sources: [], segments: 1, exceptions: [], ...extra });
const life: ItemLife = {
  source: "graphstore", revision: 2, edges: [], exception_count: 1, open_questions: ["q"],
  nodes: [n("w1", { chain: 0, claim: { by: "drain", backend: "claude" } }), n("w1b", { kind: "resume", chain: 0, state: "fixed" }), n("w2", { exceptions: ["lease lost"], children: [{ id: "c1", kind: "hoisted-child", origin: "dispatched", state: "done" }] }), n("j", { kind: "join", layer: 2, sources: ["w1b", "w2"] }), n("g", { kind: "gate-run", fog: true, state: "fog", rule: "row-8", layer: 3 })],
  layers: [["w1", "w2"], ["w1b"], ["j"], ["g"]], chains: [["w1", "w1b"]], joins: [{ id: "j", branches: ["w1b", "w2"] }],
  waits: [{ after: ["q"], reason: "owner question q is unanswered", mover: "owner" }],
  revisions: [{ revision: 1, seq: 1, nodes: 1, added: ["w1"], removed: [] }, { revision: 2, seq: 5, nodes: 5, added: ["g"], removed: [], rules: { g: "row-8" } }],
  definition: { title: "branch", by: "plan", trunk: { title: "trunk", differs: false }, differs: true },
};

test("draws chains, join, fog rule, wait mover, exceptions, children, revisions and definition diff", () => {
  render(<LifeGraph life={life} />);
  expect(within(screen.getByRole("article", { name: "Life node w1" })).getByText("continues one session: w1 → w1b")).toBeTruthy();
  expect(within(screen.getByRole("article", { name: "Life node j" })).getByText(/joins 2 parallel branches/)).toBeTruthy();
  expect(within(screen.getByRole("article", { name: "Life node g" })).getByText("added by rule row-8")).toBeTruthy();
  expect(within(screen.getByRole("article", { name: "Life node w2" })).getByText("lease lost")).toBeTruthy();
  expect(screen.getByRole("article", { name: "Hoisted child c1" }).textContent).toContain("dispatched");
  expect(screen.getByRole("status").textContent).toContain("mover: owner");
  expect(screen.getByText("exceptions: 1")).toBeTruthy();
  expect(screen.getByText(/added g \(rule row-8\)/)).toBeTruthy();
  expect(screen.getByText("trunk: trunk")).toBeTruthy();
  expect(screen.getByText(/revised by plan/)).toBeTruthy();
  const layers = screen.getAllByLabelText(/^Layer/);
  expect(layers[0].contains(screen.getByRole("article", { name: "Life node w2" }))).toBe(true);
});

test("renders unknown child reporting separately from observed within children", () => {
  const graph = { ...life, nodes: [n("unknown", { children_unknown: true }), n("observed", { children: [{ id: "child", kind: "hoisted-child", origin: "observed", state: "done" }] })], layers: [["unknown", "observed"]] };
  render(<LifeGraph life={graph} />);
  expect(within(screen.getByRole("article", { name: "Life node unknown" })).getByText("children: cannot be known")).toBeTruthy();
  const observed = within(screen.getByRole("article", { name: "Life node observed" }));
  expect(observed.getByRole("article", { name: "Hoisted child child" })).toBeTruthy();
  expect(observed.queryByText("children: cannot be known")).toBeNull();
});

test("a single-node item is one node, never an empty graph", () => {
  render(<LifeGraph life={{ ...life, source: "single-node", nodes: [n("item")], layers: [["item"]], chains: [], joins: [], waits: [], exception_count: 0, revisions: [], open_questions: [], definition: { title: "t", differs: false } }} />);
  expect(screen.getAllByRole("article", { name: /Life node/ })).toHaveLength(1);
  expect(screen.getByText(/ran as one node/)).toBeTruthy();
});
