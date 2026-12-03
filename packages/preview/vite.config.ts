import { defineConfig } from "vite";

export default defineConfig({
  base: "./",
  build: {
    outDir: "dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    target: "es2022",
  },
  worker: {
    format: "iife",
    rollupOptions: {
      output: {
        codeSplitting: false,
      },
    },
  },
  preview: {
    cors: true,
  },
});
