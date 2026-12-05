import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";
import {
  createNotificationsMethods,
  createNotificationStore,
  MAX_BODY_BYTES,
  MAX_NOTIFICATIONS_PER_HOUR,
  MAX_STORED_NOTIFICATIONS,
  MAX_TITLE_BYTES,
  UTC_RFC3339_RE,
} from "../src/providers/notifications.js";
import type { ProviderContext } from "../src/providers/types.js";

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const T0 = 1_700_000_000_000; // 2023-11-14T22:13:20.000Z

function makeHost(grants: string[] = [], startMs = T0) {
  let nowMs = startMs;
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    now: () => nowMs,
  });
  host.configure({ profile: "watch", manifest: { appId: "com.example.inbox", grants } });
  return {
    host,
    advanceMs: (ms: number) => {
      nowMs += ms;
    },
  };
}

describe("notifications.* preview provider", () => {
  it("registers notifications.request and notifications.permission with notifications grant", () => {
    const byId = new Map(createProviderRegistry().listMethods().map((m) => [m.id, m] as const));
    for (const id of ["notifications.request", "notifications.permission"]) {
      const meta = byId.get(id);
      expect(meta, id).toBeDefined();
      expect(meta?.version).toBe(1);
      expect(meta?.grant).toBe("notifications");
      expect(meta?.location).toBe("device");
      expect(meta?.offline).toBe("works");
    }
  });

  it("denies notifications.permission and notifications.request unless granted, and respects sim.permissions", () => {
    const { host } = makeHost([]);

    // Default-deny when manifest lacks notifications grant
    expect(host.invokeProvider("notifications.permission", {})).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
    expect(
      host.invokeProvider("notifications.request", { title: "Hi", body: "Need grant" }),
    ).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
    expect(host.invokeProvider("capabilities.status", { method: "notifications.request" })).toMatchObject({
      ok: true,
      result: { supported: true, granted: false, available: false, reason: "not_granted" },
    });

    // permissions.request cannot elevate a denied capability
    expect(host.invokeProvider("permissions.request", { capability: "notifications" })).toEqual({
      ok: true,
      result: { capability: "notifications", state: "denied" },
    });

    // sim.permissions "prompt" blocks request & permission; "granted" allows both
    host.updateSim({ permissions: { notifications: "prompt" } });
    expect(host.invokeProvider("permissions.status", { capability: "notifications" })).toEqual({
      ok: true,
      result: { capability: "notifications", state: "prompt" },
    });
    expect(host.invokeProvider("notifications.request", { title: "Hi", body: "Prompted" })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });

    host.updateSim({ permissions: { notifications: "granted" } });
    expect(host.invokeProvider("notifications.permission", {})).toEqual({
      ok: true,
      result: { status: "granted" },
    });

    // Denying via sim.permissions revokes access even when manifest grants notifications
    const { host: grantedHost } = makeHost(["notifications"]);
    expect(grantedHost.invokeProvider("notifications.permission", {})).toEqual({
      ok: true,
      result: { status: "granted" },
    });
    grantedHost.updateSim({ permissions: { "notifications.request": "denied" } });
    expect(
      grantedHost.invokeProvider("notifications.request", { title: "Hi", body: "Blocked" }),
    ).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
  });

  it("validates arguments for notifications.permission and notifications.request", () => {
    const { host } = makeHost(["notifications"]);

    expect(host.invokeProvider("notifications.permission", { extra: true })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    for (const bad of [
      {},
      { title: "", body: "ok" },
      { title: "ok", body: "" },
      { title: "ok", body: "ok", extra: true },
      { title: "é".repeat(97), body: "ok" }, // > 192 UTF-8 bytes
      { title: "ok", body: "a".repeat(MAX_BODY_BYTES + 1) },
      { title: "a".repeat(MAX_TITLE_BYTES + 1), body: "ok" },
      { title: "ok", body: "ok", at: "2023-11-14T22:13:20+00:00" }, // offset instead of Z
      { title: "ok", body: "ok", at: "2020-01-01T00:00:00Z" }, // in the past
      { title: "ok", body: "ok", at: "2023-11-14T22:13:20Z" }, // equal to now (not future)
      { title: "ok", body: "ok", at: "2026-02-30T12:00:00Z" }, // invalid calendar date
      { title: "ok", body: "ok", at: 12345 },
    ]) {
      expect(host.invokeProvider("notifications.request", bad), JSON.stringify(bad)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }
  });

  it("records scheduled notifications in the session store with UUID id and RFC3339 scheduledAt", () => {
    const store = createNotificationStore();
    const methods = new Map(createNotificationsMethods(store).map((m) => [m.id, m] as const));
    const request = methods.get("notifications.request")!;
    const permission = methods.get("notifications.permission")!;

    let nowMs = T0;
    const ctx: ProviderContext = {
      profile: "watch",
      manifest: { appId: "com.example.inbox", grants: ["notifications"] },
      fixtures: {},
      sim: {},
      now: () => nowMs,
      addLog: () => {},
      getPermissionState: () => "granted",
      setPermissionState: () => {},
    };

    expect(permission.handler({}, ctx)).toEqual({ ok: true, result: { status: "granted" } });

    const immediate = request.handler({ title: "Idea inbox", body: "1 entry needs a decision" }, ctx);
    expect(immediate.ok).toBe(true);
    const r1 = (immediate as { ok: true; result: { id: string; scheduledAt: string } }).result;
    expect(r1.id).toMatch(UUID_RE);
    expect(r1.scheduledAt).toMatch(UTC_RFC3339_RE);
    expect(r1.scheduledAt).toBe(new Date(T0).toISOString());

    const futureAt = "2026-02-03T18:00:00Z";
    const scheduled = request.handler({ title: "Reminder", body: "Review notes", at: futureAt }, ctx);
    expect(scheduled.ok).toBe(true);
    const r2 = (scheduled as { ok: true; result: { id: string; scheduledAt: string } }).result;
    expect(r2.id).toMatch(UUID_RE);
    expect(r2.id).not.toBe(r1.id);
    expect(r2.scheduledAt).toBe(futureAt);

    expect(store.list()).toEqual([
      {
        id: r1.id,
        title: "Idea inbox",
        body: "1 entry needs a decision",
        scheduledAt: new Date(T0).toISOString(),
        requestedAt: new Date(T0).toISOString(),
      },
      {
        id: r2.id,
        title: "Reminder",
        body: "Review notes",
        scheduledAt: futureAt,
        requestedAt: new Date(T0).toISOString(),
      },
    ]);

    nowMs += 1000;
    store.reset();
    expect(store.list()).toEqual([]);
  });

  it("enforces maxPerHour (10) with QUOTA and resets on new session", () => {
    const { host, advanceMs } = makeHost(["notifications"]);

    for (let i = 0; i < MAX_NOTIFICATIONS_PER_HOUR; i++) {
      const res = host.invokeProvider("notifications.request", {
        title: `N${i}`,
        body: `Body ${i}`,
      });
      expect(res.ok).toBe(true);
      const result = (res as { ok: true; result: { id: string; scheduledAt: string } }).result;
      expect(result.id).toMatch(UUID_RE);
      expect(result.scheduledAt).toMatch(UTC_RFC3339_RE);
    }

    expect(
      host.invokeProvider("notifications.request", { title: "N10", body: "Over limit" }),
    ).toMatchObject({
      ok: false,
      error: { code: "QUOTA" },
    });

    // Advancing 1 hour opens the sliding window again
    advanceMs(3_600_000);
    expect(
      host.invokeProvider("notifications.request", { title: "N11", body: "Allowed again" }).ok,
    ).toBe(true);

    // Exhaust again, then confirm resetSession clears rate limit
    for (let i = 1; i < MAX_NOTIFICATIONS_PER_HOUR; i++) {
      expect(host.invokeProvider("notifications.request", { title: `B${i}`, body: "x" }).ok).toBe(true);
    }
    expect(
      host.invokeProvider("notifications.request", { title: "Blocked", body: "x" }),
    ).toMatchObject({ ok: false, error: { code: "QUOTA" } });

    host.resetSession();
    expect(host.invokeProvider("notifications.request", { title: "Fresh", body: "y" }).ok).toBe(true);
  });

  it("bounds stored notifications to 64 independent of the hourly limiter, dropping delivered/expired entries first (RR13-003)", () => {
    expect(MAX_STORED_NOTIFICATIONS).toBe(64);

    // 1) Over 8 simulated hours (80 accepted notifications at 10/hour), the store stays bounded at 64
    // while the hourly rate limiter continues accepting 10/hour independently.
    const store = createNotificationStore();
    let nowMs = T0;
    for (let i = 0; i < 80; i++) {
      if (i > 0 && i % MAX_NOTIFICATIONS_PER_HOUR === 0) {
        nowMs += 3_600_000;
      }
      const scheduledAt = new Date(nowMs).toISOString();
      const rec = store.schedule(`Title ${i}`, `Body ${i}`, scheduledAt, nowMs);
      expect(rec, `notification ${i}`).not.toBeNull();
    }
    const itemsAfter80 = store.list();
    expect(itemsAfter80).toHaveLength(MAX_STORED_NOTIFICATIONS);
    expect(itemsAfter80[0]?.title).toBe("Title 16");
    expect(itemsAfter80[MAX_STORED_NOTIFICATIONS - 1]?.title).toBe("Title 79");

    // 2) Eviction drops already delivered/expired entries before still-pending future entries.
    const mixedStore = createNotificationStore(100, 4);
    const t = T0;
    const futureFar = new Date(t + 10_000_000).toISOString();
    const dueSoon = new Date(t + 1_000).toISOString();
    mixedStore.schedule("Future 1", "keep", futureFar, t);
    mixedStore.schedule("Due 1", "drop first", dueSoon, t);
    mixedStore.schedule("Future 2", "keep", futureFar, t);
    mixedStore.schedule("Immediate", "drop second", new Date(t).toISOString(), t);
    expect(mixedStore.list()).toHaveLength(4);

    // Advance past dueSoon (and Immediate), still before futureFar
    const later = t + 5_000;
    mixedStore.schedule("New 1", "arrives", futureFar, later);
    expect(mixedStore.list().map((n) => n.title)).toEqual(["Future 1", "Future 2", "Immediate", "New 1"]);

    mixedStore.schedule("New 2", "arrives", futureFar, later);
    expect(mixedStore.list().map((n) => n.title)).toEqual(["Future 1", "Future 2", "New 1", "New 2"]);

    // 3) When all stored entries are still future pending, oldest pending is dropped to stay bounded.
    mixedStore.schedule("New 3", "evicts oldest pending", futureFar, later);
    expect(mixedStore.list().map((n) => n.title)).toEqual(["Future 2", "New 1", "New 2", "New 3"]);
  });
});
