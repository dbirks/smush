/**
 * Ambient globals the *tests* may use (vitest runs on Node). `src/` deliberately sees none of these:
 * the guest build has `types: []` and `lib: ["ES2022"]` only, so it cannot accidentally reach for a
 * DOM/Node API. `console` and `setTimeout` exist in QuickJS-NG too, which is why the tests may use them.
 */

interface TestConsole {
  log(...args: unknown[]): void;
  info(...args: unknown[]): void;
  warn(...args: unknown[]): void;
  error(...args: unknown[]): void;
  debug(...args: unknown[]): void;
}

declare const console: TestConsole;
declare function setTimeout(fn: () => void, ms?: number): unknown;
declare function clearTimeout(handle: unknown): void;
