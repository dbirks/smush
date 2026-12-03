/**
 * @smush/testing — mock host and capability fakes for Smush apps (SDK-07).
 *
 * Everything here answers from memory. Results are `mock` evidence and are never evidence for
 * native hardware, a simulator or the server: the native conformance runners report their own level.
 */

import { createMockHost } from "./host.js";
import { dbFakes } from "./db.js";
import { jobsFakes, outboxFakes, storageFakes, voiceFakes } from "./fakes.js";
import type { DictationEntry, JobRecord, OutboxRecord, Recording, VoiceOptions } from "./fakes.js";
import type { MockCollection } from "./db.js";

export { createMockHost, EVIDENCE_LEVEL, __smushTestingMarker } from "./host.js";
export type { Fake, MockHost, MockOptions, IgnoredEvent, RecordedLog } from "./host.js";
export { FakeError, fail, capabilityRow, allCapabilityRows, capabilityLimit, validateInput, validateOutput } from "./registry.js";
export type { CapabilityRow } from "./registry.js";
export { dbFakes, describe as describeCollection, jsonBytes } from "./db.js";
export type { MockCollection, FieldDecl, DbState } from "./db.js";
export { storageFakes, jobsFakes, outboxFakes, voiceFakes, fakeUuid } from "./fakes.js";
export type {
  DictationEntry,
  JobRecord,
  JobState,
  OutboxRecord,
  OutboxStatus,
  Recording,
  StorageState,
  VoiceState,
} from "./fakes.js";
export { runConformance, formatConformance } from "./conformance.js";
export { validateEnvelope } from "./envelope.js";
export type { EnvelopeVerdict } from "./envelope.js";
export type { ConformanceResult } from "./conformance.js";

export interface MemoryFakesOptions extends VoiceOptions {
  /** Total app storage quota in bytes (default 1 MiB). */
  storageQuotaBytes?: number;
  /** Override the registry `maxPerHour` budget for `jobs.submit` (tests only). */
  jobsMaxPerHour?: number;
  /** Override the registry `maxItems` capacity of the outbox (tests only). */
  outboxMaxItems?: number;
}

/** Live state of the in-memory capability fakes, for assertions in tests. */
export interface MemoryFakes {
  storage: Map<string, unknown>;
  db: Map<string, MockCollection>;
  jobs: JobRecord[];
  outbox: OutboxRecord[];
  recordings: Recording[];
  /** Remaining scripted dictation entries (consumed by `voice.dictate`). */
  dictation: DictationEntry[];
  storageQuotaBytes: number;
  usedBytes(): number;
}

/**
 * Install the offline memory fakes for `storage.*`, `db.*`, `jobs.*`, `outbox.*` and `voice.*` on a mock
 * host and hand back their live state. `dictation` (a plain array, for compatibility) scripts `voice.dictate`.
 */
export function memoryFakes(
  host: ReturnType<typeof createMockHost>,
  scriptOrOptions: DictationEntry[] | MemoryFakesOptions = {},
): MemoryFakes {
  const options: MemoryFakesOptions = Array.isArray(scriptOrOptions) ? { dictation: scriptOrOptions } : scriptOrOptions;
  const storage = storageFakes({ quotaBytes: options.storageQuotaBytes });
  const db = dbFakes();
  const jobs = jobsFakes(() => host.now(), { maxPerHour: options.jobsMaxPerHour });
  const outbox = outboxFakes(() => host.now(), { maxItems: options.outboxMaxItems });
  const voice = voiceFakes({ dictation: options.dictation, recordings: options.recordings });
  for (const group of [storage, db, jobs, outbox, voice]) {
    for (const [method, fn] of Object.entries(group.fakes)) host.fake(method, fn);
  }
  return {
    storage: storage.state.values,
    db: db.state.collections,
    jobs: jobs.state.jobs,
    outbox: outbox.state.items,
    recordings: voice.state.recordings,
    dictation: voice.state.dictationScript,
    storageQuotaBytes: storage.state.quotaBytes,
    usedBytes: () => storage.state.usedBytes(),
  };
}
