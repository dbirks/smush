/**
 * Ambient globals the *tests* may use (vitest runs on Node). `src/` deliberately sees none of these.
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
