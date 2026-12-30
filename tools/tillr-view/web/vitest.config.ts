import { defineConfig } from "vitest/config";

// The unit suite runs in jsdom over the components, with no server: every fixture is a
// partial drain, so a component that invents a value fails here rather than on screen.
export default defineConfig({
  test: {
    environment: "jsdom",
    setupFiles: ["./tests/setup.ts"],
    maxWorkers: 4,
    testTimeout: 30_000,
    css: { include: /tokens\.css/ },
    include: ["tests/**/*.test.ts", "tests/**/*.test.tsx"],
  },
});
