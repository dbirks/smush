import { rejectUnexpectedKeys } from "./log.js";
import { fail, ok, type MethodMetadata } from "./types.js";

export const MAX_TITLE_BYTES = 192;
export const MAX_BODY_BYTES = 1024;
export const MAX_AT_LEN = 40;
export const MAX_NOTIFICATIONS_PER_HOUR = 10;
export const MAX_STORED_NOTIFICATIONS = 64;
const HOUR_MS = 3_600_000;

export const UTC_RFC3339_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,6})?Z$/;
const REQUEST_KEYS = new Set(["title", "body", "at"]);
const PERMISSION_KEYS = new Set<string>();
const encoder = new TextEncoder();

export interface ScheduledNotification {
  id: string;
  title: string;
  body: string;
  scheduledAt: string;
  requestedAt: string;
}

export interface NotificationStore {
  list(): ScheduledNotification[];
  schedule(title: string, body: string, scheduledAt: string, nowMs: number): ScheduledNotification | null;
  reset(): void;
}

function makeNotificationId(seq: number): string {
  return `3f2a1b6c-0d0e-4a5b-8c9d-${seq.toString(16).padStart(12, "0")}`;
}

export function createNotificationStore(
  maxPerHour = MAX_NOTIFICATIONS_PER_HOUR,
  maxItems = MAX_STORED_NOTIFICATIONS,
): NotificationStore {
  const items: Array<{ entry: ScheduledNotification; scheduledAtMs: number }> = [];
  const timestamps: number[] = [];
  let seq = 1;

  return {
    list() {
      return items.map(({ entry }) => ({ ...entry }));
    },
    schedule(title, body, scheduledAt, nowMs) {
      while (timestamps.length > 0 && nowMs - timestamps[0]! >= HOUR_MS) {
        timestamps.shift();
      }
      if (timestamps.length >= maxPerHour) {
        return null;
      }
      timestamps.push(nowMs);
      const entry: ScheduledNotification = {
        id: makeNotificationId(seq++),
        title,
        body,
        scheduledAt,
        requestedAt: new Date(nowMs).toISOString(),
      };
      if (maxItems > 0) {
        // Bound stored notifications independently of the hourly rate limiter,
        // evicting already delivered/expired entries before still-pending ones.
        while (items.length >= maxItems) {
          const dueIndex = items.findIndex(
            (item) => !Number.isFinite(item.scheduledAtMs) || item.scheduledAtMs <= nowMs,
          );
          if (dueIndex !== -1) {
            items.splice(dueIndex, 1);
          } else {
            items.shift();
          }
        }
        items.push({ entry, scheduledAtMs: Date.parse(scheduledAt) });
      }
      return { ...entry };
    },
    reset() {
      items.length = 0;
      timestamps.length = 0;
      seq = 1;
    },
  };
}

function parseUtcRfc3339(raw: string): number | null {
  if (raw.length > MAX_AT_LEN) return null;
  const match = UTC_RFC3339_RE.exec(raw);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) {
    return null;
  }
  const ms = Date.parse(raw);
  if (!Number.isFinite(ms)) return null;
  const check = new Date(ms);
  if (
    check.getUTCFullYear() !== year ||
    check.getUTCMonth() + 1 !== month ||
    check.getUTCDate() !== day ||
    check.getUTCHours() !== hour ||
    check.getUTCMinutes() !== minute ||
    check.getUTCSeconds() !== second
  ) {
    return null;
  }
  return ms;
}

export function createNotificationsMethods(
  store: NotificationStore = createNotificationStore(),
): MethodMetadata[] {
  return [
    {
      id: "notifications.request",
      version: 1,
      grant: "notifications",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const badKey = rejectUnexpectedKeys(args, REQUEST_KEYS, "notifications.request");
        if (badKey) return badKey;

        const title = args["title"];
        if (typeof title !== "string" || title.length === 0 || title.length > MAX_TITLE_BYTES) {
          return fail("INVALID_ARGUMENT", "notification title must be a non-empty string <= 192 chars");
        }
        if (encoder.encode(title).byteLength > MAX_TITLE_BYTES) {
          return fail("INVALID_ARGUMENT", `notification title exceeds ${MAX_TITLE_BYTES} UTF-8 bytes`);
        }

        const body = args["body"];
        if (typeof body !== "string" || body.length === 0 || body.length > MAX_BODY_BYTES) {
          return fail("INVALID_ARGUMENT", "notification body must be a non-empty string <= 1024 chars");
        }
        if (encoder.encode(body).byteLength > MAX_BODY_BYTES) {
          return fail("INVALID_ARGUMENT", `notification body exceeds ${MAX_BODY_BYTES} UTF-8 bytes`);
        }

        const nowMs = ctx.now();
        let scheduledAt: string;
        if (args["at"] !== undefined) {
          const at = args["at"];
          if (typeof at !== "string") {
            return fail("INVALID_ARGUMENT", "notification 'at' must be a UTC RFC 3339 timestamp string");
          }
          const parsedMs = parseUtcRfc3339(at);
          if (parsedMs === null) {
            return fail("INVALID_ARGUMENT", "notification 'at' must be a valid UTC RFC 3339 timestamp");
          }
          if (parsedMs <= nowMs) {
            return fail("INVALID_ARGUMENT", "notification 'at' must be in the future");
          }
          scheduledAt = at;
        } else {
          scheduledAt = new Date(nowMs).toISOString();
        }

        const simPerms = ctx.sim.permissions;
        if (simPerms !== null && typeof simPerms === "object" && simPerms["notifications.request"] === "prompt") {
          return fail("DENIED", "Permission 'notifications' denied for 'notifications.request'");
        }

        const recorded = store.schedule(title, body, scheduledAt, nowMs);
        if (!recorded) {
          return fail("QUOTA", `notification rate limit of ${MAX_NOTIFICATIONS_PER_HOUR} per hour exceeded`);
        }

        ctx.addLog("info", `[notifications] ${title}: ${body} (${scheduledAt})`);
        return ok({ id: recorded.id, scheduledAt: recorded.scheduledAt });
      },
    },
    {
      id: "notifications.permission",
      version: 1,
      grant: "notifications",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const badKey = rejectUnexpectedKeys(args, PERMISSION_KEYS, "notifications.permission");
        if (badKey) return badKey;

        const simPerms = ctx.sim.permissions;
        if (simPerms !== null && typeof simPerms === "object" && simPerms["notifications.permission"] === "prompt") {
          return ok({ status: "prompt" });
        }

        const current = ctx.getPermissionState("notifications");
        return ok({ status: current });
      },
    },
  ];
}
