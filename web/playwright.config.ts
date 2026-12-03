import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './e2e',
  use: {
    baseURL: 'http://127.0.0.1:9437',
    browserName: 'chromium',
    screenshot: 'on',
  },
  webServer: {
    command: 'pnpm build && pnpm vite preview --host 127.0.0.1 --port 9437 --strictPort',
    port: 9437,
    reuseExistingServer: false,
  },
});
