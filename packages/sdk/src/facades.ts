import * as device from "./namespaces/device.js";
import * as capabilities from "./namespaces/capabilities.js";
import * as config from "./namespaces/config.js";
import * as ui from "./namespaces/ui.js";
import * as navigation from "./namespaces/navigation.js";
import * as apps from "./namespaces/apps.js";
import * as storage from "./namespaces/storage.js";
import * as db from "./namespaces/db.js";
import * as files from "./namespaces/files.js";
import * as voice from "./namespaces/voice.js";
import * as connections from "./namespaces/connections.js";
import * as backend from "./namespaces/backend.js";
import * as jobs from "./namespaces/jobs.js";
import * as ai from "./namespaces/ai.js";
import * as outbox from "./namespaces/outbox.js";
import * as haptics from "./namespaces/haptics.js";
import * as notifications from "./namespaces/notifications.js";
import * as permissions from "./namespaces/permissions.js";
import * as log from "./namespaces/log.js";

/** All capability namespaces, keyed like the registry (K-01). */
export const namespaces = {
  device,
  capabilities,
  config,
  ui,
  navigation,
  apps,
  storage,
  db,
  files,
  voice,
  connections,
  backend,
  jobs,
  ai,
  outbox,
  haptics,
  notifications,
  permissions,
  log,
} as const;

/** How the raw registry args become the facade's positional parameters. */
export type FacadeCall =
  | "none"
  | "args"
  | "key"
  | "id"
  | "key+value"
  | "path"
  | "path+data"
  | "dir+limit"
  | "prefix+limit"
  | "method"
  | "capability"
  | "message"
  | "pattern"
  | "title"
  | "message+kind"
  | "screen"
  | "app+screen"
  | "collection+id"
  | "collection+id+patch"
  | "collection+record"
  | "collection+opts"
  | "alias+req"
  | "ops"
  | "handle+provider";

/** Which facade function answers one canonical capability id. */
export interface FacadeTarget {
  namespace: keyof typeof namespaces;
  /** Export name on the namespace module (`remove` for the `delete` ids). */
  fn: string;
  /** Argument shape the facade takes instead of the raw registry arg object. */
  call: FacadeCall;
}

/**
 * Registry method id → facade function (SDK-03, AC-27). Every registry method
 * must appear here: `test/coverage.test.ts` iterates the generated registry and
 * fails if a method has no facade entry, and fails if an entry has no
 * function. `delete` ids map to `remove` because `delete` is a reserved word;
 * the namespace objects still expose them as `delete`.
 */
export const facadeForMethod: Readonly<Record<string, FacadeTarget>> = {
  "ai.chat": { namespace: "ai", fn: "chat", call: "args" },
  "ai.models": { namespace: "ai", fn: "models", call: "none" },
  "apps.listInstalled": { namespace: "apps", fn: "listInstalled", call: "none" },
  "backend.request": { namespace: "backend", fn: "request", call: "args" },
  "capabilities.describe": { namespace: "capabilities", fn: "describe", call: "method" },
  "capabilities.status": { namespace: "capabilities", fn: "status", call: "method" },
  "config.get": { namespace: "config", fn: "get", call: "none" },
  "connections.list": { namespace: "connections", fn: "list", call: "none" },
  "connections.request": { namespace: "connections", fn: "request", call: "alias+req" },
  "db.collections": { namespace: "db", fn: "collections", call: "none" },
  "db.createCollection": { namespace: "db", fn: "createCollection", call: "args" },
  "db.delete": { namespace: "db", fn: "remove", call: "collection+id" },
  "db.insert": { namespace: "db", fn: "insert", call: "collection+record" },
  "db.query": { namespace: "db", fn: "query", call: "collection+opts" },
  "db.transaction": { namespace: "db", fn: "transaction", call: "ops" },
  "db.update": { namespace: "db", fn: "update", call: "collection+id+patch" },
  "device.capabilities": { namespace: "device", fn: "capabilities", call: "none" },
  "device.info": { namespace: "device", fn: "info", call: "none" },
  "files.list": { namespace: "files", fn: "list", call: "dir+limit" },
  "files.read": { namespace: "files", fn: "read", call: "path" },
  "files.remove": { namespace: "files", fn: "remove", call: "path" },
  "files.write": { namespace: "files", fn: "write", call: "path+data" },
  "haptics.play": { namespace: "haptics", fn: "play", call: "pattern" },
  "jobs.cancel": { namespace: "jobs", fn: "cancel", call: "id" },
  "jobs.get": { namespace: "jobs", fn: "get", call: "id" },
  "jobs.list": { namespace: "jobs", fn: "list", call: "args" },
  "jobs.submit": { namespace: "jobs", fn: "submit", call: "args" },
  "log.debug": { namespace: "log", fn: "debug", call: "message" },
  "log.error": { namespace: "log", fn: "error", call: "message" },
  "log.info": { namespace: "log", fn: "info", call: "message" },
  "log.warn": { namespace: "log", fn: "warn", call: "message" },
  "navigation.openApp": { namespace: "navigation", fn: "openApp", call: "app+screen" },
  "navigation.pop": { namespace: "navigation", fn: "pop", call: "none" },
  "navigation.push": { namespace: "navigation", fn: "push", call: "screen" },
  "navigation.replace": { namespace: "navigation", fn: "replace", call: "screen" },
  "notifications.permission": { namespace: "notifications", fn: "permission", call: "none" },
  "notifications.request": { namespace: "notifications", fn: "request", call: "args" },
  "outbox.cancel": { namespace: "outbox", fn: "cancel", call: "id" },
  "outbox.enqueue": { namespace: "outbox", fn: "enqueue", call: "args" },
  "outbox.retry": { namespace: "outbox", fn: "retry", call: "id" },
  "outbox.status": { namespace: "outbox", fn: "status", call: "none" },
  "permissions.request": { namespace: "permissions", fn: "request", call: "capability" },
  "permissions.status": { namespace: "permissions", fn: "status", call: "capability" },
  "storage.delete": { namespace: "storage", fn: "remove", call: "key" },
  "storage.get": { namespace: "storage", fn: "get", call: "key" },
  "storage.keys": { namespace: "storage", fn: "keys", call: "prefix+limit" },
  "storage.set": { namespace: "storage", fn: "set", call: "key+value" },
  "storage.transaction": { namespace: "storage", fn: "transaction", call: "ops" },
  "ui.alert": { namespace: "ui", fn: "alert", call: "title" },
  "ui.toast": { namespace: "ui", fn: "toast", call: "message+kind" },
  "voice.dictate": { namespace: "voice", fn: "dictate", call: "args" },
  "voice.record": { namespace: "voice", fn: "record", call: "args" },
  "voice.transcribe": { namespace: "voice", fn: "transcribe", call: "handle+provider" },
};

/**
 * Call a registry method through the facade, driven purely by the registry row
 * (used by the table-driven tests and by generic debug tooling).
 *
 * @param id canonical capability id
 * @param args raw registry args for that method
 */
export async function callFacade(id: string, args: Record<string, unknown> = {}): Promise<unknown> {
  const target = facadeForMethod[id];
  if (!target) throw new Error(`@smush/sdk: no facade entry for capability ${id}`);
  const ns = namespaces[target.namespace] as unknown as Record<string, (...rest: unknown[]) => unknown>;
  const fn = ns[target.fn];
  if (typeof fn !== "function") throw new Error(`@smush/sdk: facade ${target.namespace}.${target.fn} is missing`);
  const call = target.call;
  const one = (key: string): unknown => args[key];
  if (call === "none") return fn();
  if (call === "args") return fn(args);
  if (call === "ops") return fn(args.ops);
  if (call === "message") return fn(args.message, args.data);
  if (call === "pattern" || call === "method" || call === "capability" || call === "key" || call === "path") {
    const key = { pattern: "pattern", method: "method", capability: "capability", key: "key", path: "path" }[call]!;
    return call === "path" && args.encoding !== undefined ? fn(one(key), args.encoding) : fn(one(key));
  }
  if (call === "id") return fn(args.id);
  if (call === "key+value") return fn(args.key, args.value);
  if (call === "prefix+limit") return fn(args.prefix, args.limit);
  if (call === "title") return fn(args.title, args.message, args.buttons);
  if (call === "message+kind") return fn(args.message, args.kind);
  if (call === "path+data") return fn(args.path, args.data, args.encoding);
  if (call === "dir+limit") return fn(args.dir, args.limit);
  if (call === "screen") return fn(args.screen, args.params);
  if (call === "app+screen") return fn(args.appId, args.screen, args.params);
  if (call === "collection+id") return fn(args.collection, args.id);
  if (call === "collection+id+patch") return fn(args.collection, args.id, args.patch);
  if (call === "collection+record") return fn(args.collection, args.record);
  if (call === "collection+opts") return fn(args.collection, omit(args, ["collection"]));
  if (call === "alias+req") return fn(args.alias, omit(args, ["alias"]));
  if (call === "handle+provider") return fn(args.handle, args.provider);
  throw new Error(`@smush/sdk: unhandled facade call shape ${String(call)}`);
}

function omit(value: Record<string, unknown>, keys: readonly string[]): Record<string, unknown> {
  const rest: Record<string, unknown> = {};
  for (const key of Object.keys(value)) if (!keys.includes(key)) rest[key] = value[key];
  return rest;
}
