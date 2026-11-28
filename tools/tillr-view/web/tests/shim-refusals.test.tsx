import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ShimRefusalsPanel } from "../src/components/ShimRefusalsPanel";

describe("ShimRefusalsPanel", () => {
  it("renders nothing when the run has no shim records", () => {
    const { container } = render(<ShimRefusalsPanel refusals={[]} bypasses={[]} />);
    expect(container.firstChild).toBeNull();
  });

  it("shows the summary and one row per refusal and bypass", () => {
    render(
      <ShimRefusalsPanel
        refusals={[{ kind: "shim.refusal", ts: 1, tool: "git", rule: "shared-ref-write" }]}
        bypasses={[{ kind: "shim.bypass", ts: 2, tool: "git", rule: "shared-ref-write", reason: "scratch ref", argv: ["git", "pack-refs"] }]}
      />,
    );
    expect(screen.getByRole("heading", { name: "Shim refusals & bypasses" })).toBeTruthy();
    expect(screen.getByText(/1 refusal · 1 bypass/)).toBeTruthy();
    expect(screen.getByText("scratch ref")).toBeTruthy();
    expect(screen.getByText("git pack-refs")).toBeTruthy();
  });
});
