/**
 * @smush/testing — mock host and capability fakes for Smush apps (SDK-07).
 *
 * Everything here answers from memory. Results are `mock` evidence and are never evidence for
 * native hardware, a simulator or the server: the native conformance runners report their own level.
 */

import { createMockHost } from "./host.js";
import { dbFakes } from "./db.js";
import { filesFakes } from "./files.js";
import { jobsFakes, logFakes, outboxFakes, storageFakes, voiceFakes } from "./fakes.js";
import type { DictationEntry, JobRecord, LogLine, OutboxRecord, Recording, VoiceOptions } from "./fakes.js";
import type { MockCollection } from "./db.js";
import type { MockFileEntry } from "./files.js";

export { createMockHost, EVIDENCE_LEVEL, __smushTestingMarker } from "./host.js";
export type { Fake, MockHost, MockOptions, IgnoredEvent, RecordedLog } from "./host.js";
export { FakeError, fail, capabilityRow, allCapabilityRows, capabilityLimit, validateInput, validateOutput } from "./registry.js";
export type { CapabilityRow } from "./registry.js";
export { dbFakes, describe as describeCollection, jsonBytes } from "./db.js";
export type { MockCollection, FieldDecl, DbState } from "./db.js";
export { storageFakes, jobsFakes, outboxFakes, voiceFakes, logFakes, fakeUuid } from "./fakes.js";
export { filesFakes } from "./files.js";
export type { FileEncoding, FilesFakesOptions, FilesState, MockFileEntry } from "./files.js";
export type {
  DictationEntry,
  JobRecord,
  JobState,
  LogLine,
  LogLevel,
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
  /** Override the registry 1 MiB per-file ceiling for `files.*` (tests only). */
  filesMaxFileBytes?: number;
  /** Override the registry 20 MiB per-app file budget for `files.*` (tests only). */
  filesMaxAppBytes?: number;
  /** Grants this mock app holds for `files.*`; omit it to keep `storage.files` (AC-27). */
  filesGrants?: readonly string[];
  /** Override the registry `maxPerMinute` budget for `log.*` (tests only). */
  logMaxPerMinute?: number;
}

/** Live state of the in-memory capability fakes, for assertions in tests. */
export interface MemoryFakes {
  storage: Map<string, unknown>;
  db: Map<string, MockCollection>;
  jobs: JobRecord[];
  outbox: OutboxRecord[];
  recordings: Recording[];
  /** Files in the mock app sandbox, keyed by app-relative path. */
  files: Map<string, MockFileEntry>;
  /** Registry limits the files fake budgets against. */
  filesLimits: { maxFileBytes: number; maxAppBytes: number };
  /** Lines the app logged through `log.*`, oldest first (the mock host's log ring). */
  logs: LogLine[];
  /** Remaining scripted dictation entries (consumed by `voice.dictate`). */
  dictation: DictationEntry[];
  storageQuotaBytes: number;
  usedBytes(): number;
  filesUsedBytes(): number;
}

/**
 * Install the offline memory fakes for `storage.*`, `db.*`, `files.*`, `jobs.*`, `outbox.*`, `voice.*` and
 * `log.*` on a mock host and hand back their live state. `dictation` (a plain array, for compatibility)
 * scripts `voice.dictate`. File and log timestamps come from the mock host clock, so a test controls them
 * with `host.advance()`.
 */
export function memoryFakes(
  host: ReturnType<typeof createMockHost>,
  scriptOrOptions: DictationEntry[] | MemoryFakesOptions = {},
): MemoryFakes {
  const options: MemoryFakesOptions = Array.isArray(scriptOrOptions) ? { dictation: scriptOrOptions } : scriptOrOptions;
  const storage = storageFakes({ quotaBytes: options.storageQuotaBytes });
  const db = dbFakes();
  const files = filesFakes({
    maxFileBytes: options.filesMaxFileBytes,
    maxAppBytes: options.filesMaxAppBytes,
    grants: options.filesGrants,
    now: () => host.now(),
  });
  const jobs = jobsFakes(() => host.now(), { maxPerHour: options.jobsMaxPerHour });
  const outbox = outboxFakes(() => host.now(), { maxItems: options.outboxMaxItems });
  const voice = voiceFakes({ dictation: options.dictation, recordings: options.recordings });
  const logs = logFakes(() => host.now(), { maxPerMinute: options.logMaxPerMinute });
  for (const group of [storage, db, files, jobs, outbox, voice, logs]) {
    for (const [method, fn] of Object.entries(group.fakes)) host.fake(method, fn);
  }
  return {
    storage: storage.state.values,
    db: db.state.collections,
    jobs: jobs.state.jobs,
    outbox: outbox.state.items,
    files: files.state.files,
    filesLimits: { maxFileBytes: files.state.maxFileBytes, maxAppBytes: files.state.maxAppBytes },
    logs: logs.state.lines,
    recordings: voice.state.recordings,
    dictation: voice.state.dictationScript,
    storageQuotaBytes: storage.state.quotaBytes,
    usedBytes: () => storage.state.usedBytes(),
    filesUsedBytes: () => files.state.usedBytes(),
  };
}
