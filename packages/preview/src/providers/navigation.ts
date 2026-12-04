import { isPlainObject, rejectUnexpectedKeys, validateJsonValue } from "./log.js";
import { fail, ok, type MethodMetadata, type ProviderResult } from "./types.js";

export const SCREEN_RE = /^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)*$/;
export const APP_ID_RE = /^[a-z0-9]+(\.[a-z0-9-]+)+$/;
export const MAX_SCREEN_LEN = 128;
export const MAX_APP_ID_LEN = 128;
export const MAX_STACK_DEPTH = 16;
export const MAX_PARAMS_KEYS = 64;
export const MAX_PARAM_KEY_LEN = 64;

const PUSH_REPLACE_KEYS = new Set(["screen", "params"]);
const POP_KEYS = new Set<string>();
const OPEN_APP_KEYS = new Set(["appId", "screen", "params"]);

export interface NavigationRoute {
  screen: string;
  params?: Record<string, unknown>;
}

export interface NavigationStack {
  routes(): NavigationRoute[];
  current(): NavigationRoute | undefined;
  push(screen: string, params?: Record<string, unknown>): ProviderResult;
  replace(screen: string, params?: Record<string, unknown>): ProviderResult;
  pop(): ProviderResult;
  reset(): void;
}

export function createNavigationStack(): NavigationStack {
  const stack: NavigationRoute[] = [];

  return {
    routes() {
      return stack.map((route) => ({ ...route }));
    },
    current() {
      const top = stack[stack.length - 1];
      return top ? { ...top } : undefined;
    },
    push(screen, params) {
      if (stack.length >= MAX_STACK_DEPTH) {
        return fail("INVALID_ARGUMENT", `navigation stack depth cannot exceed ${MAX_STACK_DEPTH}`);
      }
      stack.push(params !== undefined ? { screen, params } : { screen });
      return ok({ screen, depth: stack.length });
    },
    replace(screen, params) {
      const entry: NavigationRoute = params !== undefined ? { screen, params } : { screen };
      if (stack.length === 0) {
        stack.push(entry);
      } else {
        stack[stack.length - 1] = entry;
      }
      return ok({ screen, depth: stack.length });
    },
    pop() {
      if (stack.length === 0) {
        return fail("CONFLICT", "cannot pop an empty navigation stack");
      }
      stack.pop();
      const top = stack[stack.length - 1];
      if (!top) {
        return ok({ canPop: false });
      }
      return ok({ canPop: true, screen: top.screen });
    },
    reset() {
      stack.length = 0;
    },
  };
}

type ValidationResult<T> =
  | { kind: "value"; value: T }
  | { kind: "error"; result: ProviderResult };

function validateScreen(raw: unknown): ValidationResult<string> {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_SCREEN_LEN || !SCREEN_RE.test(raw)) {
    return {
      kind: "error",
      result: fail("INVALID_ARGUMENT", "navigation screen must match ^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$ (<= 128 chars)"),
    };
  }
  return { kind: "value", value: raw };
}

function validateParams(raw: unknown): ValidationResult<Record<string, unknown> | undefined> {
  if (raw === undefined) return { kind: "value", value: undefined };
  if (!isPlainObject(raw)) {
    return {
      kind: "error",
      result: fail("INVALID_ARGUMENT", "navigation params must be a plain object"),
    };
  }
  const keys = Object.keys(raw);
  if (keys.length > MAX_PARAMS_KEYS) {
    return {
      kind: "error",
      result: fail("INVALID_ARGUMENT", `navigation params cannot exceed ${MAX_PARAMS_KEYS} properties`),
    };
  }
  for (const key of keys) {
    if (key.length > MAX_PARAM_KEY_LEN) {
      return {
        kind: "error",
        result: fail("INVALID_ARGUMENT", `navigation param key '${key.slice(0, 32)}...' exceeds ${MAX_PARAM_KEY_LEN} chars`),
      };
    }
    const err = validateJsonValue(raw[key], `params.${key}`);
    if (err) {
      return { kind: "error", result: fail("INVALID_ARGUMENT", err) };
    }
  }
  return { kind: "value", value: raw };
}

export function createNavigationMethods(stack: NavigationStack = createNavigationStack()): MethodMetadata[] {
  return [
    {
      id: "navigation.push",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args) {
        const badKey = rejectUnexpectedKeys(args, PUSH_REPLACE_KEYS, "navigation.push");
        if (badKey) return badKey;
        const screen = validateScreen(args["screen"]);
        if (screen.kind === "error") return screen.result;
        const params = validateParams(args["params"]);
        if (params.kind === "error") return params.result;
        return stack.push(screen.value, params.value);
      },
    },
    {
      id: "navigation.pop",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args) {
        const badKey = rejectUnexpectedKeys(args, POP_KEYS, "navigation.pop");
        if (badKey) return badKey;
        return stack.pop();
      },
    },
    {
      id: "navigation.replace",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args) {
        const badKey = rejectUnexpectedKeys(args, PUSH_REPLACE_KEYS, "navigation.replace");
        if (badKey) return badKey;
        const screen = validateScreen(args["screen"]);
        if (screen.kind === "error") return screen.result;
        const params = validateParams(args["params"]);
        if (params.kind === "error") return params.result;
        return stack.replace(screen.value, params.value);
      },
    },
    {
      id: "navigation.openApp",
      version: 1,
      grant: "launcher",
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const badKey = rejectUnexpectedKeys(args, OPEN_APP_KEYS, "navigation.openApp");
        if (badKey) return badKey;
        const appId = args["appId"];
        if (typeof appId !== "string" || appId.length === 0 || appId.length > MAX_APP_ID_LEN || !APP_ID_RE.test(appId)) {
          return fail("INVALID_ARGUMENT", "navigation.openApp appId must match ^[a-z0-9]+(\\.[a-z0-9-]+)+$ (<= 128 chars)");
        }
        let screen: string | undefined;
        if (args["screen"] !== undefined) {
          const checked = validateScreen(args["screen"]);
          if (checked.kind === "error") return checked.result;
          screen = checked.value;
        }
        const params = validateParams(args["params"]);
        if (params.kind === "error") return params.result;

        const isCurrentApp = typeof ctx.manifest.appId === "string" && ctx.manifest.appId === appId;
        const isInstalledFixture = Array.isArray(ctx.fixtures.apps) && ctx.fixtures.apps.some((a) => a.id === appId);
        if (!isCurrentApp && !isInstalledFixture) {
          return fail("NOT_FOUND", `Target app '${appId}' is not installed in preview`);
        }

        ctx.addLog("info", `[navigation.openApp] ${appId}${screen ? `/${screen}` : ""}`);
        return ok({ opened: true });
      },
    },
  ];
}
