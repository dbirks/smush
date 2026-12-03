import { defineConfig } from "vitest/config";

// Tests drive the app through the real guest bridge with @smush/testing's mock host, and call the
// translator directly for the rejection cases (docs/ARCHITECTURE.md §6.1, §7). The mock host is
// never bundled into apps.
export default defineConfig({
  test: {
    include: ["tests/**/*.test.ts", "tests/**/*.test.tsx"],
    environment: "node",
  },
});
