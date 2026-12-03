import { defineConfig } from "vitest/config";

// The SDK runs against the real @smush/protocol and @smush/runtime workspace
// packages; test/mockHost.ts installs globalThis.__smushHost and answers
// through the runtime's own installGuest/receive (docs/ARCHITECTURE.md §6.1).
export default defineConfig({
  test: {
    include: ["test/**/*.test.ts"],
    environment: "node",
  },
});
