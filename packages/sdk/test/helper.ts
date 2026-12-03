import { capabilityRegistry } from "@smush/protocol";
import { createMockHost, type MockHost, type MockHostOptions } from "./mockHost.js";

/** Install the mock host (which installs the real runtime guest) for one test. */
export function setup(options: MockHostOptions = {}): MockHost {
  return createMockHost(options);
}

/** Registry row for a method id. */
export function registryRow(id: string) {
  const row = capabilityRegistry.find((r) => r.id === id);
  if (!row) throw new Error("unknown capability " + id);
  return row;
}

/** repo-relative path helper (tests live in packages/sdk/test). */
export function repoPath(...parts: string[]): string {
  return new URL("../../../" + parts.join("/"), import.meta.url).pathname;
}

/** First registry example args for a method, as the wire args to post. */
export function exampleArgs(id: string): Record<string, unknown> {
  const row = capabilityRegistry.find((r) => r.id === id);
  if (!row) throw new Error("unknown capability " + id);
  const example = (row.examples ?? [])[0];
  return (example?.args ?? {}) as Record<string, unknown>;
}

/** Flush the microtask queue so an awaited invoke() has actually posted. */
export async function settled(times = 8): Promise<void> {
  for (let i = 0; i < times; i += 1) await Promise.resolve();
}
