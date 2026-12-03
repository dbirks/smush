import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./e2e",
  timeout: 30_000,
  use: {
    browserName: "chromium",
    headless: true,
    baseURL: "http://127.0.0.1:9642",
  },
  webServer: [
    {
      command: "pnpm exec vite preview --host 127.0.0.1 --port 9641 --strictPort",
      url: "http://127.0.0.1:9641/index.html",
      reuseExistingServer: false,
    },
    {
      command: "node e2e/host-server.mjs",
      url: "http://127.0.0.1:9642/host.html",
      reuseExistingServer: false,
    },
  ],
});
