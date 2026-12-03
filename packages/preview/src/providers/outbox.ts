import { fail, ok, type MethodMetadata, type ProviderContext } from "./types.js";
import type { JobQueue } from "./jobs.js";

/**
 * In-memory `outbox.*` fake (J-02, AC-11 preview half). Entries mirror the registry:
 * offline the entry stays `queued`, online it is replayed immediately through the same
 * jobs store `jobs.*` uses, so an app can observe `Saved; submitted` in preview.
 */

const ID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const OPERATION_RE = /^[a-z][a-zA-Z]*(\.[a-zA-Z][a-zA-Z]*){1,2}$/;
const KEY_RE = /^[A-Za-z0-9_-]{8,64}$/;
const MAX_PAYLOAD_BYTES = 262144;
const MAX_ITEMS = 512;
const RETRY_DELAY_MS = 30_000;
const encoder = new TextEncoder();

export type OutboxStatus =
  | "queued_local"
  | "queued"
  | "sending"
  | "delivered"
  | "failed"
  | "cancelled"
  | "blocked";

/** Terminal statuses are never retried or counted as pending. */
const SETTLED: readonly OutboxStatus[] = ["delivered", "cancelled"];

export interface OutboxRecord {
  id: string;
  operation: string;
  payload: unknown;
  idempotencyKey: string;
  target?: string;
  status: OutboxStatus;
  attempts: number;
  capturedAt: string;
  nextAttemptAt?: string;
  error?: string;
  jobId?: string;
}

export interface OutboxStore {
  list(): OutboxRecord[];
  get(id: string): OutboxRecord | undefined;
  byKey(idempotencyKey: string): OutboxRecord | undefined;
  add(record: OutboxRecord): void;
  reset(): void;
}

export function createOutboxStore(): OutboxStore {
  const items: OutboxRecord[] = [];
  const byKey = new Map<string, string>();

  return {
    list() {
      return items.slice();
    },
    get(id) {
      return items.find((item) => item.id === id);
    },
    byKey(idempotencyKey) {
      const id = byKey.get(idempotencyKey);
      return id === undefined ? undefined : items.find((item) => item.id === id);
    },
    add(record) {
      items.push(record);
      byKey.set(record.idempotencyKey, record.id);
    },
    reset() {
      items.length = 0;
      byKey.clear();
    },
  };
}

/** Deterministic, registry-shaped ids (same scheme as the fake jobs store). */
function makeId(seq: number): string {
  return `3f2a1b6c-0d0e-4a5b-8c9d-${seq.toString(16).padStart(12, "0")}`;
}

function projection(rec: OutboxRecord): Record<string, unknown> {
  const item: Record<string, unknown> = {
    id: rec.id,
    operation: rec.operation,
    status: rec.status,
    attempts: rec.attempts,
    capturedAt: rec.capturedAt,
  };
  if (rec.target !== undefined) item["target"] = rec.target;
  if (rec.nextAttemptAt !== undefined) item["nextAttemptAt"] = rec.nextAttemptAt;
  if (rec.error !== undefined) item["error"] = rec.error;
  return item;
}

function pendingCount(items: readonly OutboxRecord[]): number {
  return items.filter((item) => !SETTLED.includes(item.status)).length;
}

export function createOutboxMethods(store: OutboxStore, jobs: JobQueue): MethodMetadata[] {
  let seq = 1;

  /**
   * Replay one entry through the jobs provider. `jobs.submit` carries its own
   * type/input payload; anything else has no delivery path in the preview.
   */
  function deliver(rec: OutboxRecord, ctx: ProviderContext): void {
    rec.attempts += 1;
    rec.status = "sending";
    delete rec["error"];
    if (rec.operation !== "jobs.submit") {
      rec.status = "failed";
      rec.error = `Preview outbox has no delivery path for operation '${rec.operation}'`;
      rec.nextAttemptAt = new Date(ctx.now() + RETRY_DELAY_MS).toISOString();
      return;
    }
    const payload = rec.payload as { type?: unknown; input?: unknown } | null;
    const type = payload !== null && typeof payload === "object" && typeof payload.type === "string" ? payload.type : "";
    if (type === "") {
      rec.status = "failed";
      rec.error = "Preview outbox needs a jobs.submit payload of { type, input }";
      rec.nextAttemptAt = new Date(ctx.now() + RETRY_DELAY_MS).toISOString();
      return;
    }
    const input = payload !== null && typeof payload === "object" && "input" in payload ? payload.input ?? null : null;
    // Same idempotency key as the outbox entry: a replay never duplicates the job (AC-11).
    const submitted = jobs.submit(type, input, rec.idempotencyKey, ctx.now(), ctx.sim.jobOutcome);
    rec.jobId = submitted.id;
    const job = jobs.get(submitted.id);
    if (job !== undefined && job.state === "failed") {
      rec.status = "failed";
      rec.error = job.error?.message ?? "Simulated job failure";
      rec.nextAttemptAt = new Date(ctx.now() + RETRY_DELAY_MS).toISOString();
      return;
    }
    rec.status = "delivered";
    delete rec["nextAttemptAt"];
  }

  /** Deliver everything an offline window left behind, oldest first. Entries that were
   *  never handed to the network (`queued_local`) belong to the enqueue that carries them. */
  function flush(ctx: ProviderContext): void {
    for (const rec of store.list()) {
      if (rec.status === "queued") deliver(rec, ctx);
    }
  }

  return [
    {
      id: "outbox.enqueue",
      version: 1,
      grant: "outbox",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const operation = args["operation"];
        const idempotencyKey = args["idempotencyKey"];
        const target = args["target"];
        if (typeof operation !== "string" || !OPERATION_RE.test(operation) || operation.length > 64) {
          return fail("INVALID_ARGUMENT", "operation must be a dotted operation id");
        }
        if (typeof idempotencyKey !== "string" || !KEY_RE.test(idempotencyKey)) {
          return fail("INVALID_ARGUMENT", "idempotencyKey must match [A-Za-z0-9_-]{8,64}");
        }
        if (!("payload" in args)) {
          return fail("INVALID_ARGUMENT", "payload is required");
        }
        if (target !== undefined && (typeof target !== "string" || target.length > 128)) {
          return fail("INVALID_ARGUMENT", "target must be a string of at most 128 characters");
        }
        const serialized = JSON.stringify(args["payload"] ?? null) ?? "null";
        if (encoder.encode(serialized).byteLength > MAX_PAYLOAD_BYTES) {
          return fail("QUOTA", `payload exceeds ${MAX_PAYLOAD_BYTES} bytes`);
        }

        const existing = store.byKey(idempotencyKey);
        if (existing !== undefined) {
          if (existing.operation !== operation) {
            return fail("CONFLICT", `idempotencyKey '${idempotencyKey}' already used for '${existing.operation}'`);
          }
          return ok({ id: existing.id, status: existing.status });
        }
        if (store.list().length >= MAX_ITEMS) {
          return fail("QUOTA", `outbox holds at most ${MAX_ITEMS} items`);
        }

        const rec: OutboxRecord = {
          id: makeId(seq++),
          operation,
          payload: args["payload"],
          idempotencyKey,
          ...(target !== undefined ? { target } : {}),
          status: "queued_local",
          attempts: 0,
          capturedAt: new Date(ctx.now()).toISOString(),
        };
        store.add(rec);

        if (ctx.sim.offline) {
          rec.status = "queued";
          rec.nextAttemptAt = new Date(ctx.now() + RETRY_DELAY_MS).toISOString();
        } else {
          // Coming back online: replay what the offline window left behind, FIFO, then this entry.
          flush(ctx);
          deliver(rec, ctx);
        }
        return ok({ id: rec.id, status: rec.status });
      },
    },
    {
      id: "outbox.status",
      version: 1,
      grant: "outbox",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        void ctx;
        const id = args["id"];
        if (id !== undefined && (typeof id !== "string" || !ID_RE.test(id))) {
          return fail("INVALID_ARGUMENT", "id must be a canonical UUID");
        }
        const items = id === undefined ? store.list() : [store.get(id as string)];
        if (id !== undefined && items[0] === undefined) {
          return fail("NOT_FOUND", `outbox item '${id}' not found`);
        }
        const visible = (items as OutboxRecord[]).filter((item) => item !== undefined);
        return ok({ items: visible.map(projection), pending: pendingCount(visible) });
      },
    },
    {
      id: "outbox.retry",
      version: 1,
      grant: "outbox",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const id = args["id"];
        if (typeof id !== "string" || !ID_RE.test(id)) {
          return fail("INVALID_ARGUMENT", "id must be a canonical UUID");
        }
        const rec = store.get(id);
        if (rec === undefined) return fail("NOT_FOUND", `outbox item '${id}' not found`);
        if (SETTLED.includes(rec.status)) {
          return fail("CONFLICT", `outbox item '${id}' is ${rec.status} and cannot be retried`);
        }
        if (ctx.sim.offline) {
          return fail("OFFLINE", `Cannot retry '${id}' while offline is simulated`, true);
        }
        deliver(rec, ctx);
        return ok({ id: rec.id, status: rec.status });
      },
    },
    {
      id: "outbox.cancel",
      version: 1,
      grant: "outbox",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        void ctx;
        const id = args["id"];
        if (typeof id !== "string" || !ID_RE.test(id)) {
          return fail("INVALID_ARGUMENT", "id must be a canonical UUID");
        }
        const rec = store.get(id);
        if (rec === undefined) return fail("NOT_FOUND", `outbox item '${id}' not found`);
        if (rec.status === "delivered") {
          return fail("CONFLICT", `outbox item '${id}' is delivered and cannot be recalled`);
        }
        if (rec.status !== "cancelled") {
          rec.status = "cancelled";
          delete rec["nextAttemptAt"];
        }
        return ok({ id: rec.id, status: rec.status });
      },
    },
  ];
}
