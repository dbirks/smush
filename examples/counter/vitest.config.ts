import { defineConfig } from "vitest/config";

// Tests drive the app through the real guest bridge using @smush/testing's mock
// host (docs/ARCHITECTURE.md §6.1, §7); the mock host is never bundled into apps.
export default defineConfig({
  test: {
    include: ["tests/**/*.test.ts", "tests/**/*.test.tsx"],
    environment: "node",
  },
});
