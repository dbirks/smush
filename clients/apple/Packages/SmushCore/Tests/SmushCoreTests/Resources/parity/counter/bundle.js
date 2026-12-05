(() => {
  var __defProp = Object.defineProperty;
  var __defNormalProp = (obj, key, value) => key in obj ? __defProp(obj, key, { enumerable: true, configurable: true, writable: true, value }) : obj[key] = value;
  var __publicField = (obj, key, value) => __defNormalProp(obj, typeof key !== "symbol" ? key + "" : key, value);

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/wire.js
  var ERROR_CODES = [
    "UNAVAILABLE",
    "DENIED",
    "OFFLINE",
    "QUOTA",
    "TIMEOUT",
    "INVALID_ARGUMENT",
    "CONFLICT",
    "STALE_REVISION",
    "INCOMPATIBLE",
    "INTERNAL",
    "UNAUTHENTICATED",
    "FORBIDDEN",
    "NOT_FOUND",
    "CANCELLED"
  ];

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/errors.js
  var PROTOCOL_VERSION = 1;
  var MAX_PENDING_CALLS = 256;
  var MAX_MESSAGE_BYTES = 1024 * 1024;
  var DEFAULT_CALL_TIMEOUT_MS = 3e4;
  var MAX_LOG_CHARS = 4096;
  var SmushError = class _SmushError extends Error {
    constructor(code, message, retryable = false, details) {
      super(message);
      __publicField(this, "code");
      __publicField(this, "retryable");
      __publicField(this, "details");
      this.name = "SmushError";
      this.code = code;
      this.retryable = retryable;
      if (details !== void 0)
        this.details = details;
    }
    static fromShape(shape) {
      const code = ERROR_CODES.includes(shape.code) ? shape.code : "INTERNAL";
      const message = typeof shape.message === "string" && shape.message !== "" ? shape.message : "bridge error";
      return new _SmushError(code, message.slice(0, 2048), shape.retryable === true, shape.details);
    }
    toShape() {
      const shape = { code: this.code, message: this.message, retryable: this.retryable };
      if (this.details !== void 0)
        shape.details = this.details;
      return shape;
    }
  };
  function errorMessage(err) {
    if (err instanceof Error)
      return err.message;
    if (typeof err === "string")
      return err;
    try {
      return JSON.stringify(err) ?? String(err);
    } catch {
      return String(err);
    }
  }
  function errorStack(err) {
    if (err instanceof Error && typeof err.stack === "string")
      return err.stack;
    return void 0;
  }

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/host.js
  function globals() {
    return globalThis;
  }
  function hostGlobals() {
    const host = globals().__smushHost;
    return host && typeof host.post === "function" && typeof host.now === "function" ? host : void 0;
  }
  function setHostTimer(fn, ms) {
    const impl = globals().setTimeout;
    if (typeof impl !== "function")
      return void 0;
    return impl.call(globalThis, fn, ms);
  }
  function clearHostTimer(handle) {
    const impl = globals().clearTimeout;
    if (handle === void 0 || typeof impl !== "function")
      return;
    impl.call(globalThis, handle);
  }
  var instanceCounter = 0;
  var cachedInstanceId;
  function getInstanceId() {
    if (cachedInstanceId !== void 0)
      return cachedInstanceId;
    const seed = hostGlobals()?.instanceId;
    const raw = typeof seed === "string" && seed !== "" ? `i${seed}` : `i${instanceCounter += 1}`;
    cachedInstanceId = raw.length <= 64 ? raw : raw.slice(0, 64);
    return cachedInstanceId;
  }

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/messaging.js
  var LOG_LEVELS = ["debug", "info", "warn", "error"];
  var committed = false;
  var readyPosted = false;
  var firstCommitListener;
  function setFirstCommitListener(fn) {
    firstCommitListener = fn;
  }
  function postMessage(msg) {
    const host = hostGlobals();
    if (host === void 0) {
      throw new Error("smush runtime: no host bridge installed (globalThis.__smushHost missing or malformed)");
    }
    const json = encode(msg);
    if (json.length > MAX_MESSAGE_BYTES) {
      throw new Error(`smush runtime: message of ${json.length} chars exceeds the 1 MiB limit`);
    }
    if (msg.type === "ui.commit") {
      committed = true;
      firstCommitListener?.(msg.tree);
    }
    host.post(json);
  }
  function encode(msg) {
    let json;
    try {
      json = JSON.stringify(msg, (_key, value) => {
        if (typeof value === "number" && !Number.isFinite(value)) {
          throw new Error(`non-finite number (NaN/Infinity) is not JSON-compatible`);
        }
        if (typeof value === "bigint") {
          throw new Error(`bigint is not JSON-compatible`);
        }
        return value;
      });
    } catch (err) {
      const reason = err instanceof Error ? err.message : String(err);
      throw new Error(`smush runtime: message not serializable: ${reason}`);
    }
    if (typeof json !== "string") {
      throw new Error("smush runtime: message serialized to undefined");
    }
    return json;
  }
  function log(level, message) {
    const lvl = LOG_LEVELS.includes(level) ? level : "info";
    const text = typeof message === "string" ? message : safeString(message);
    postMessage({ type: "log", level: lvl, message: text.slice(0, MAX_LOG_CHARS) });
  }
  function formatArgs(args) {
    const parts = [];
    for (const arg of args) {
      if (typeof arg === "string")
        parts.push(arg);
      else
        parts.push(safeString(arg));
    }
    return parts.join(" ");
  }
  function safeString(value) {
    if (value instanceof Error)
      return `${value.name}: ${value.message}`;
    if (typeof value === "symbol")
      return value.toString();
    if (typeof value === "function")
      return `[Function ${value.name || "anonymous"}]`;
    if (typeof value === "undefined")
      return "undefined";
    if (value === null)
      return "null";
    try {
      return JSON.stringify(value, cyclicSafeReplacer) ?? String(value);
    } catch {
      return String(value);
    }
  }
  function cyclicSafeReplacer(_key, value) {
    if (typeof value === "number" && !Number.isFinite(value))
      return String(value);
    if (typeof value === "bigint")
      return String(value);
    return value;
  }
  function postReady(entryKind) {
    if (readyPosted)
      return;
    readyPosted = true;
    postMessage({ type: "ready", entryKind });
  }
  function postFatal(error) {
    const message = error instanceof Error ? error.message : String(error);
    const stack = errorStack(error) ?? `instance=${getInstanceId()}`;
    try {
      postMessage({ type: "fatal", message: message.slice(0, 2048), stack: stack.slice(0, 8192) });
    } catch {
      const c = globals().console;
      c?.error?.(`smush fatal: ${message}`);
    }
  }

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/bridge.js
  var pending = /* @__PURE__ */ new Map();
  var byMethod = /* @__PURE__ */ new Map();
  var requestSeq = 0;
  var down = false;
  var METHOD_PATTERN = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;
  async function call(method, args = {}, opts = {}) {
    if (down)
      throw new SmushError("CANCELLED", "runtime shut down", false);
    if (typeof method !== "string" || !METHOD_PATTERN.test(method)) {
      throw new SmushError("INVALID_ARGUMENT", `invalid bridge method name: ${String(method)}`, false);
    }
    if (args === null || typeof args !== "object" || Array.isArray(args)) {
      throw new SmushError("INVALID_ARGUMENT", `${method}: args must be a plain object`, false);
    }
    if (pending.size >= MAX_PENDING_CALLS) {
      throw new SmushError("QUOTA", `too many pending bridge calls (max ${MAX_PENDING_CALLS})`, true);
    }
    const version = opts.version ?? 1;
    if (!Number.isInteger(version) || version < 1 || version > 1e3) {
      throw new SmushError("INVALID_ARGUMENT", `${method}: methodVersion must be an integer 1..1000`, false);
    }
    const timeoutMs = opts.timeoutMs ?? DEFAULT_CALL_TIMEOUT_MS;
    if (!Number.isFinite(timeoutMs) || timeoutMs < 0) {
      throw new SmushError("INVALID_ARGUMENT", `${method}: timeoutMs must be >= 0`, false);
    }
    const requestId = `r${requestSeq += 1}`;
    const request = { v: PROTOCOL_VERSION, requestId, method, methodVersion: version, args };
    return await new Promise((resolve, reject) => {
      const entry = { requestId, method, resolve, reject };
      pending.set(requestId, entry);
      byMethod.set(method, (byMethod.get(method) ?? 0) + 1);
      if (timeoutMs > 0) {
        const handle = setHostTimer(() => {
          settle(requestId, {
            reject: new SmushError("TIMEOUT", `${method}: timed out after ${timeoutMs}ms`, true, {
              timeoutMs
            })
          });
        }, timeoutMs);
        if (handle !== void 0)
          entry.timer = { handle };
      }
      try {
        postMessage({ type: "bridge.request", request });
      } catch (err) {
        const failure = err instanceof SmushError ? err : new SmushError("INVALID_ARGUMENT", `${method}: ${errorMessage(err)}`, false);
        settle(requestId, { reject: failure });
      }
    });
  }
  function settle(requestId, outcome) {
    const entry = pending.get(requestId);
    if (entry === void 0)
      return false;
    pending.delete(requestId);
    releaseMethod(entry.method);
    if (entry.timer !== void 0)
      clearHostTimer(entry.timer.handle);
    if (outcome.reject !== void 0)
      entry.reject(outcome.reject);
    else
      entry.resolve(outcome.value);
    return true;
  }
  function releaseMethod(method) {
    const count = byMethod.get(method);
    if (count === void 0)
      return;
    if (count > 1)
      byMethod.set(method, count - 1);
    else
      byMethod.delete(method);
  }
  function handleBridgeResponse(response) {
    if (response === null || typeof response !== "object")
      return;
    const requestId = typeof response.requestId === "string" ? response.requestId : "";
    if (!pending.has(requestId))
      return;
    if (response.ok === true) {
      settle(requestId, { value: response.result });
      return;
    }
    const error = response.error ?? { code: "INTERNAL", message: "bridge response missing error", retryable: false };
    settle(requestId, { reject: SmushError.fromShape(error) });
  }
  function shutdownBridge() {
    down = true;
    const ids = [...pending.keys()];
    for (const id of ids) {
      settle(id, {
        reject: new SmushError("CANCELLED", "runtime shut down before the response arrived", false)
      });
    }
    return ids.length;
  }

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/events.js
  var MAX_LISTENERS = 256;
  var PHASES = ["start", "resume", "suspend", "stop"];
  var eventListeners = /* @__PURE__ */ new Set();
  var lifecycleListeners = /* @__PURE__ */ new Set();
  var dispatchEnabled = true;
  function onEvent(listener) {
    if (typeof listener !== "function") {
      throw new SmushError("INVALID_ARGUMENT", "onEvent expects a listener function", false);
    }
    if (eventListeners.size >= MAX_LISTENERS && !eventListeners.has(listener)) {
      throw new SmushError("QUOTA", `too many event listeners (max ${MAX_LISTENERS})`, true);
    }
    eventListeners.add(listener);
    return () => {
      eventListeners.delete(listener);
    };
  }
  function emitEvent(event) {
    if (!dispatchEnabled)
      return;
    for (const listener of [...eventListeners]) {
      try {
        listener(event);
      } catch (err) {
        reportListenerError("ui.event", err);
      }
    }
  }
  function emitLifecycle(phase) {
    if (!PHASES.includes(phase) || !dispatchEnabled)
      return;
    for (const listener of [...lifecycleListeners]) {
      try {
        listener(phase);
      } catch (err) {
        reportListenerError(`lifecycle ${phase}`, err);
      }
    }
  }
  function reportListenerError(what, err) {
    const message = err instanceof Error ? err.message : String(err);
    try {
      log("error", `smush runtime: listener for ${what} threw: ${message}`);
    } catch {
    }
  }
  function setDispatchEnabled(enabled) {
    dispatchEnabled = enabled;
  }

  // node_modules/.pnpm/@smush+runtime@file+vendor+smush-sdk+runtime-0.1.0.tgz/node_modules/@smush/runtime/dist/guest.js
  var CONSOLE_METHODS = [
    ["debug", "debug"],
    ["log", "info"],
    ["info", "info"],
    ["warn", "warn"],
    ["error", "error"]
  ];
  var installed;
  var startPromise;
  var stopped = false;
  var entryKindRef = "script";
  var reactMounter;
  var savedConsole;
  function installGuest() {
    if (installed !== void 0)
      return installed;
    patchConsole();
    const g = globals();
    g.__smushGuest = { receive, start: () => installed?.start() };
    stopped = false;
    setFirstCommitListener(() => postReady(entryKindRef));
    const controller = {
      start: () => startPromise ?? (startPromise = runStart()),
      shutdown
    };
    installed = controller;
    return controller;
  }
  async function runStart() {
    const app = globals().__smushApp;
    const kind = app?.kind === "react" ? "react" : app?.kind === "script" ? "script" : void 0;
    if (kind === void 0) {
      postFatal(new Error('smush runtime: globalThis.__smushApp.kind must be "script" or "react"'));
      return;
    }
    entryKindRef = kind;
    try {
      if (kind === "script") {
        const main2 = app?.default;
        if (typeof main2 !== "function") {
          throw new Error("smush runtime: script entrypoint must export a default function");
        }
        await main2();
      } else {
        const mount = reactMounter;
        const component = app?.default;
        if (typeof mount !== "function") {
          throw new Error("smush runtime: react entrypoint requires setReactMounter() (@smush/react)");
        }
        mount(component);
      }
    } catch (err) {
      postFatal(err instanceof Error ? err : new Error(errorMessage(err)));
      return;
    }
    postReady(kind);
  }
  function shutdown() {
    if (stopped)
      return;
    stopped = true;
    setDispatchEnabled(false);
    setFirstCommitListener(void 0);
    shutdownBridge();
  }
  function receive(json) {
    let msg;
    try {
      if (typeof json !== "string")
        throw new Error("host message must be a JSON string");
      msg = JSON.parse(json);
    } catch (err) {
      postFatal(new Error(`smush runtime: undecodable host message: ${errorMessage(err)}`));
      return;
    }
    try {
      switch (msg?.type) {
        case "bridge.response":
          handleBridgeResponse(msg.response);
          break;
        case "ui.event":
          emitEvent(msg.event);
          break;
        case "lifecycle":
          emitLifecycle(msg.phase);
          break;
        default:
          break;
      }
    } catch (err) {
      postFatal(err instanceof Error ? err : new Error(errorMessage(err)));
    }
  }
  function patchConsole() {
    if (savedConsole !== void 0)
      return;
    const c = ensureConsole();
    const saved = {};
    for (const [name, level] of CONSOLE_METHODS) {
      const original = c[name];
      saved[name] = typeof original === "function" ? original.bind(c) : () => void 0;
      c[name] = (...args) => {
        try {
          log(level, formatArgs(args));
        } catch {
          saved[name]?.(...args);
        }
      };
    }
    savedConsole = saved;
  }
  function ensureConsole() {
    const g = globals();
    const existing = g.console;
    if (existing !== void 0)
      return existing;
    const noop = () => void 0;
    const created = { log: noop, info: noop, warn: noop, error: noop, debug: noop };
    g.console = created;
    return created;
  }

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/wire.js
  var NODE_TYPES2 = [
    "Screen",
    "VStack",
    "HStack",
    "ZStack",
    "ScrollView",
    "Text",
    "Button",
    "Icon",
    "Image",
    "List",
    "Divider",
    "Spacer",
    "TextInput",
    "Toggle",
    "Picker",
    "Slider",
    "Progress",
    "NavigationLink",
    "Modal",
    "EmptyState"
  ];
  var HANDLER_PROPS = ["onPress", "onChange", "onSubmit", "onToggle", "onDismiss", "onEndReached"];
  var EVENT_FOR_PROP = {
    onPress: "press",
    onChange: "change",
    onSubmit: "submit",
    onToggle: "toggle",
    onDismiss: "dismiss",
    onEndReached: "endReached"
  };
  function isHandlerProp(prop) {
    return HANDLER_PROPS.includes(prop);
  }
  function isNodeType(type) {
    return NODE_TYPES2.includes(type);
  }
  var MAX_DEPTH = 32;
  var MAX_NODES = 500;
  var MAX_ID_CHARS = 64;

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/ids.js
  var ROOT_ID = "n0";
  function childId(parentId, key, index2) {
    const segment = typeof key === "string" && key !== "" ? `k:${sanitize(key)}` : String(index2);
    return shrink(`${parentId}.${segment}`);
  }
  function sanitize(key) {
    const cleaned = key.replace(/[^A-Za-z0-9_.:-]/g, "_").slice(0, 48);
    return cleaned === "" ? "_" : cleaned;
  }
  function shrink(id) {
    if (id.length <= MAX_ID_CHARS)
      return id;
    return `${id.slice(0, MAX_ID_CHARS - 9)}.${digest(id)}`;
  }
  function digest(text) {
    let hash = 5381;
    for (let i = 0; i < text.length; i += 1) {
      hash = (hash << 5) + hash + text.charCodeAt(i) | 0;
    }
    return (hash >>> 0).toString(36);
  }
  function uniqueId(candidate, used) {
    if (!used.has(candidate)) {
      used.add(candidate);
      return candidate;
    }
    let n = 2;
    let id = `${candidate}.d${n}`;
    while (used.has(id)) {
      n += 1;
      id = `${candidate}.d${n}`;
    }
    used.add(id);
    return id;
  }

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/handlers.js
  var MAX_HANDLERS = 500;
  var HandlerTable = class _HandlerTable {
    constructor() {
      __publicField(this, "byToken", /* @__PURE__ */ new Map());
      __publicField(this, "byKey", /* @__PURE__ */ new Map());
      __publicField(this, "seq", 0);
    }
    static key(nodeId, prop) {
      return `${nodeId}|${prop}`;
    }
    register(nodeId, prop, fn, revision) {
      const key = _HandlerTable.key(nodeId, prop);
      const existing = this.byKey.get(key);
      if (existing !== void 0 && existing.fn === fn) {
        existing.revision = revision;
        return existing.token;
      }
      if (existing !== void 0) {
        this.byToken.delete(existing.token);
        this.byKey.delete(key);
      }
      if (this.byToken.size >= MAX_HANDLERS) {
        throw new Error(`smush ui: handler table full (max ${MAX_HANDLERS})`);
      }
      this.seq += 1;
      const entry = { token: `h${this.seq}`, nodeId, prop, fn, revision };
      this.byToken.set(entry.token, entry);
      this.byKey.set(key, entry);
      return entry.token;
    }
    lookUp(token) {
      return this.byToken.get(token);
    }
    expectedEvent(entry) {
      return EVENT_FOR_PROP[entry.prop];
    }
    /** Drop handlers that are not present in the latest commit (called after the commit is posted). */
    disposeExcept(alive) {
      let disposed = 0;
      for (const [key, entry] of [...this.byKey]) {
        if (alive.has(key))
          continue;
        this.byKey.delete(key);
        this.byToken.delete(entry.token);
        disposed += 1;
      }
      return disposed;
    }
    clear() {
      this.byToken.clear();
      this.byKey.clear();
    }
    get size() {
      return this.byToken.size;
    }
    matches(entry, event) {
      return entry.nodeId === event.nodeId && EVENT_FOR_PROP[entry.prop] === event.eventType;
    }
  };

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/root.js
  var SmushRoot = class {
    constructor() {
      __publicField(this, "table", new HandlerTable());
      __publicField(this, "revisionValue", 0);
      __publicField(this, "queue", Promise.resolve());
      __publicField(this, "unsubscribe");
      __publicField(this, "mounted", false);
      __publicField(this, "onUiEvent", (event) => {
        if (!this.mounted)
          return;
        if (event.instanceId !== getInstanceId()) {
          log("warn", `smush ui: stale handler (event addressed to instance ${String(event.instanceId)})`);
          return;
        }
        const entry = this.table.lookUp(String(event.handlerId));
        if (entry === void 0 || !this.table.matches(entry, event)) {
          log("warn", `smush ui: stale handler ${String(event.handlerId)}`);
          return;
        }
        if (event.revision !== this.revisionValue && event.revision !== this.revisionValue - 1) {
          log("warn", `smush ui: stale handler ${event.handlerId} at revision ${event.revision}`);
          return;
        }
        this.queue = this.queue.then(() => this.invoke(entry, event));
      });
    }
    get revision() {
      return this.revisionValue;
    }
    /** Test/introspection helper: live handler count (disposal is observable). */
    get handlerCount() {
      return this.table.size;
    }
    render(tree) {
      if (tree === null || typeof tree !== "object" || !Array.isArray(tree.children) || typeof tree.type !== "string") {
        throw new TypeError("smush ui: render expects a node() result");
      }
      const next = this.revisionValue + 1;
      const walk = { revision: next, used: /* @__PURE__ */ new Set([ROOT_ID]), alive: /* @__PURE__ */ new Set(), nodes: 0 };
      const root = this.convert(tree, ROOT_ID, 1, walk);
      const uiTree = { protocol: 1, instanceId: getInstanceId(), revision: next, root };
      if (!this.mounted) {
        this.mounted = true;
        this.ensureSubscribed();
      }
      postMessage({ type: "ui.commit", tree: uiTree });
      this.revisionValue = next;
      this.table.disposeExcept(walk.alive);
    }
    unmount() {
      this.mounted = false;
      this.queue = Promise.resolve();
      this.table.clear();
      this.unsubscribe?.();
      this.unsubscribe = void 0;
    }
    ensureSubscribed() {
      if (this.unsubscribe === void 0)
        this.unsubscribe = onEvent(this.onUiEvent);
    }
    async invoke(entry, event) {
      const current = this.table.lookUp(event.handlerId);
      if (!this.mounted || event.instanceId !== getInstanceId() || current !== entry || !this.table.matches(entry, event) || event.revision !== this.revisionValue && event.revision !== this.revisionValue - 1) {
        log("debug", `smush ui: stale handler ${event.handlerId}`);
        return;
      }
      try {
        await current.fn(event.payload);
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        log("error", `smush ui: handler ${entry.token} (${entry.prop}) threw: ${message}`);
      }
    }
    convert(vnode, id, depth, walk) {
      if (depth > MAX_DEPTH) {
        throw new Error(`smush ui: tree depth exceeds ${MAX_DEPTH} at ${id}`);
      }
      if (walk.nodes >= MAX_NODES) {
        throw new Error(`smush ui: tree exceeds ${MAX_NODES} nodes (at ${id})`);
      }
      walk.nodes += 1;
      const props = {};
      for (const [name, value] of Object.entries(vnode.props)) {
        if (value === void 0)
          continue;
        if (isHandlerProp(name) && typeof value === "function") {
          walk.alive.add(HandlerTable.key(id, name));
          props[name] = this.table.register(id, name, value, walk.revision);
          continue;
        }
        props[name] = value;
      }
      const children = [];
      let nestedText;
      vnode.children.forEach((child, index2) => {
        const wireChild = this.convert(child, uniqueId(childId(id, child.props.key, index2), walk.used), depth + 1, walk);
        if (vnode.type === "Text") {
          if (wireChild.type !== "Text") {
            log("warn", `smush ui: dropping non-Text child of ${id}`);
            return;
          }
          nestedText = (nestedText ?? "") + String(wireChild.props.text ?? "");
          return;
        }
        children.push(wireChild);
      });
      if (vnode.type === "Text") {
        const resolved = typeof props.text === "string" ? props.text : nestedText ?? "";
        props.text = clampText(resolved, 4096);
        return { id, type: "Text", props, children: [] };
      }
      return { id, type: vnode.type, props, children };
    }
  };
  function clampText(text, budget) {
    if (text.length <= budget)
      return text;
    let units = 0;
    for (const char of text) {
      const next = units + char.length;
      if (next > budget)
        break;
      units = next;
    }
    return text.slice(0, units);
  }
  function createRoot() {
    return new SmushRoot();
  }

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/node.js
  function node(type, props = {}, children) {
    if (!isNodeType(type)) {
      throw new TypeError(`smush ui: unknown node type ${String(type)} (expected one of ${NODE_TYPES2.join(", ")})`);
    }
    const kidList = [];
    if (children !== void 0) {
      for (const child of children) {
        if (Array.isArray(child)) {
          for (const nested of child)
            pushChild(kidList, nested, type);
        } else {
          pushChild(kidList, child, type);
        }
      }
    }
    return { type, props: { ...props }, children: kidList };
  }
  function pushChild(out, child, parent) {
    if (child === null || child === false || child === void 0)
      return;
    if (typeof child === "string") {
      if (child !== "")
        out.push(textNode(child));
      return;
    }
    if (typeof child === "number") {
      out.push(textNode(String(child)));
      return;
    }
    if (isVNode(child)) {
      out.push(child);
      return;
    }
    throw new TypeError(`smush ui: unsupported ${typeof child} child of ${parent}`);
  }
  function textNode(text) {
    return { type: "Text", props: { text }, children: [] };
  }
  function isVNode(value) {
    return typeof value === "object" && value !== null && "type" in value && typeof value.type === "string" && isNodeType(value.type) && Array.isArray(value.children);
  }

  // node_modules/.pnpm/@smush+ui@file+vendor+smush-sdk+ui-0.1.0.tgz/node_modules/@smush/ui/dist/index.js
  var ui = {
    createRoot() {
      return createRoot();
    }
  };

  // node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/generated/schemas.js
  var schemas = {
    "bridge-request.v1": {
      "$id": "https://smush.local/schemas/bridge-request.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "properties": {
        "args": {
          "type": "object"
        },
        "method": {
          "maxLength": 64,
          "pattern": "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$",
          "type": "string"
        },
        "methodVersion": {
          "maximum": 1e3,
          "minimum": 1,
          "type": "integer"
        },
        "requestId": {
          "pattern": "^r[0-9]{1,15}$",
          "type": "string"
        },
        "v": {
          "const": 1
        }
      },
      "required": [
        "v",
        "requestId",
        "method",
        "methodVersion",
        "args"
      ],
      "title": "BridgeRequest",
      "type": "object"
    },
    "bridge-response.v1": {
      "$id": "https://smush.local/schemas/bridge-response.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "oneOf": [
        {
          "additionalProperties": false,
          "properties": {
            "ok": {
              "const": true
            },
            "requestId": {
              "type": "string"
            },
            "result": {},
            "v": {
              "const": 1
            }
          },
          "required": [
            "v",
            "requestId",
            "ok",
            "result"
          ],
          "type": "object"
        },
        {
          "additionalProperties": false,
          "properties": {
            "error": {
              "$ref": "error.v1.json"
            },
            "ok": {
              "const": false
            },
            "requestId": {
              "type": "string"
            },
            "v": {
              "const": 1
            }
          },
          "required": [
            "v",
            "requestId",
            "ok",
            "error"
          ],
          "type": "object"
        }
      ],
      "title": "BridgeResponse"
    },
    "capability.v1": {
      "$defs": {
        "Method": {
          "additionalProperties": false,
          "properties": {
            "consent": {
              "description": "user consent required, e.g. 'os-microphone'",
              "type": "string"
            },
            "deprecated": {
              "type": "boolean"
            },
            "description": {
              "type": "string"
            },
            "errors": {
              "items": {
                "enum": [
                  "UNAVAILABLE",
                  "DENIED",
                  "OFFLINE",
                  "QUOTA",
                  "TIMEOUT",
                  "INVALID_ARGUMENT",
                  "CONFLICT",
                  "STALE_REVISION",
                  "INCOMPATIBLE",
                  "INTERNAL",
                  "NOT_FOUND",
                  "CANCELLED"
                ]
              },
              "type": "array",
              "uniqueItems": true
            },
            "examples": {
              "items": {
                "properties": {
                  "args": {},
                  "result": {}
                },
                "required": [
                  "args"
                ],
                "type": "object"
              },
              "type": "array"
            },
            "grant": {
              "description": "grant id required, or null when always allowed (e.g. log.info)",
              "type": [
                "string",
                "null"
              ]
            },
            "id": {
              "pattern": "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$",
              "type": "string"
            },
            "idempotent": {
              "type": "boolean"
            },
            "input": {
              "description": "inline JSON Schema for args",
              "type": "object"
            },
            "interaction": {
              "enum": [
                "query",
                "mutation",
                "user-initiated"
              ]
            },
            "limits": {
              "description": "e.g. {maxBytes, maxPerMinute}",
              "type": "object"
            },
            "location": {
              "enum": [
                "device",
                "server",
                "preview"
              ]
            },
            "offline": {
              "enum": [
                "works",
                "queued",
                "unavailable",
                "platform-dependent"
              ]
            },
            "output": {
              "description": "inline JSON Schema for result"
            },
            "sensitive": {
              "type": "boolean"
            },
            "targets": {
              "items": {
                "enum": [
                  "watchos",
                  "ios",
                  "android",
                  "preview"
                ]
              },
              "type": "array",
              "uniqueItems": true
            },
            "timeoutMs": {
              "maximum": 6e5,
              "minimum": 1,
              "type": "integer"
            },
            "version": {
              "minimum": 1,
              "type": "integer"
            }
          },
          "required": [
            "id",
            "version",
            "grant",
            "targets",
            "location",
            "interaction",
            "offline",
            "timeoutMs",
            "input",
            "output",
            "errors",
            "sensitive",
            "idempotent",
            "description"
          ],
          "type": "object"
        }
      },
      "$id": "https://smush.local/schemas/capability.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "One file per SDK namespace in protocol/capabilities/<namespace>.json (SDK-03).",
      "properties": {
        "description": {
          "type": "string"
        },
        "methods": {
          "items": {
            "$ref": "#/$defs/Method"
          },
          "minItems": 1,
          "type": "array"
        },
        "namespace": {
          "pattern": "^[a-z][a-zA-Z]*$",
          "type": "string"
        }
      },
      "required": [
        "namespace",
        "description",
        "methods"
      ],
      "title": "CapabilityNamespaceFile",
      "type": "object"
    },
    "device-ack.v1": {
      "$id": "https://smush.local/schemas/device-ack.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "Request body of POST /device/ack: one device reporting what it did about one deployment (B-04). The server never marks a deployment healthy on its own; only a healthy ack here does. sequence must be the device's current sequence for that app — an older one is answered STALE_REVISION (A-03).",
      "properties": {
        "appUuid": {
          "description": "appUuid exactly as it appeared in /device/sync",
          "format": "uuid",
          "type": "string"
        },
        "detail": {
          "description": "Short human-readable reason. Required with status rolled_back: it must explain the local fallback (G-02)",
          "maxLength": 512,
          "type": "string"
        },
        "observedGeneration": {
          "description": "Generation actually running. Required with status healthy, and must equal the staged generation; carried with failed/rolled_back so the server records what is live",
          "maximum": 9007199254740991,
          "minimum": 1,
          "type": "integer"
        },
        "sequence": {
          "description": "The deployment sequence being acknowledged",
          "maximum": 9007199254740991,
          "minimum": 1,
          "type": "integer"
        },
        "status": {
          "description": "Device-reported state; queued is server-owned and never accepted here",
          "enum": [
            "downloading",
            "blocked",
            "activating",
            "healthy",
            "failed",
            "rolled_back"
          ]
        }
      },
      "required": [
        "appUuid",
        "sequence",
        "status"
      ],
      "title": "DeviceAck",
      "type": "object"
    },
    "device-sync.v1": {
      "$defs": {
        "App": {
          "additionalProperties": false,
          "properties": {
            "appId": {
              "maxLength": 128,
              "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
              "type": "string"
            },
            "appUuid": {
              "format": "uuid",
              "type": "string"
            },
            "config": {
              "$ref": "#/$defs/AppConfig"
            },
            "deployment": {
              "$ref": "#/$defs/Deployment"
            },
            "isLauncher": {
              "type": "boolean"
            },
            "name": {
              "maxLength": 64,
              "type": "string"
            },
            "objects": {
              "description": "Exactly the objects GET /objects/{hash} will serve for this release (B-04)",
              "items": {
                "$ref": "#/$defs/Object"
              },
              "maxItems": 258,
              "minItems": 1,
              "type": "array"
            },
            "release": {
              "$ref": "#/$defs/Release"
            }
          },
          "required": [
            "appUuid",
            "appId",
            "name",
            "isLauncher",
            "deployment",
            "release",
            "objects"
          ],
          "type": "object"
        },
        "AppConfig": {
          "additionalProperties": false,
          "description": "Effective per-install configuration for this device (CFG-01): the exact `config.get` result, validated against the release manifest's configSchema. Optional: absent when the release declares no configSchema. Devices persist the last received value per app and serve `config.get` from it offline; a value that fails validation against the active release's schema is ignored and the previous compatible one stays in use.",
          "properties": {
            "aliases": {
              "additionalProperties": {
                "maxLength": 256,
                "type": "string"
              },
              "maxProperties": 32,
              "type": "object"
            },
            "values": {
              "maxProperties": 128,
              "type": "object"
            },
            "version": {
              "description": "appconfig version that produced these values; 0 = schema defaults only",
              "minimum": 0,
              "type": "integer"
            }
          },
          "required": [
            "version",
            "values",
            "aliases"
          ],
          "type": "object"
        },
        "Deployment": {
          "additionalProperties": false,
          "properties": {
            "desiredGeneration": {
              "minimum": 1,
              "type": "integer"
            },
            "isRollback": {
              "description": "True when this sequence deliberately re-publishes an older generation (G-01)",
              "type": "boolean"
            },
            "sequence": {
              "description": "Monotonic deployment sequence; ack this exact value (A-03)",
              "minimum": 1,
              "type": "integer"
            },
            "status": {
              "description": "Current server status of the offered deployment sequence.",
              "enum": [
                "queued",
                "downloading",
                "activating",
                "healthy",
                "failed",
                "rolled_back",
                "blocked"
              ],
              "type": "string"
            }
          },
          "required": [
            "sequence",
            "desiredGeneration",
            "isRollback"
          ],
          "type": "object"
        },
        "Hash": {
          "pattern": "^sha256:[0-9a-f]{64}$",
          "type": "string"
        },
        "Object": {
          "additionalProperties": false,
          "properties": {
            "bytes": {
              "maximum": 67108864,
              "minimum": 0,
              "type": "integer"
            },
            "hash": {
              "$ref": "#/$defs/Hash"
            },
            "kind": {
              "enum": [
                "entry",
                "asset",
                "backend"
              ]
            }
          },
          "required": [
            "hash",
            "bytes",
            "kind"
          ],
          "type": "object"
        },
        "Release": {
          "additionalProperties": false,
          "description": "SignedRelease envelope (protocol/schemas/signed-release.v1.json): verify over the manifest bytes before parsing",
          "properties": {
            "alg": {
              "const": "Ed25519"
            },
            "keyId": {
              "maxLength": 64,
              "minLength": 1,
              "type": "string"
            },
            "manifest": {
              "maxLength": 262144,
              "minLength": 1,
              "type": "string"
            },
            "signature": {
              "maxLength": 88,
              "minLength": 88,
              "type": "string"
            }
          },
          "required": [
            "manifest",
            "signature",
            "keyId",
            "alg"
          ],
          "type": "object"
        },
        "TrustKey": {
          "additionalProperties": false,
          "properties": {
            "keyId": {
              "maxLength": 64,
              "minLength": 1,
              "type": "string"
            },
            "publicKey": {
              "maxLength": 64,
              "minLength": 44,
              "type": "string"
            },
            "status": {
              "enum": [
                "active",
                "retired"
              ]
            }
          },
          "required": [
            "keyId",
            "publicKey",
            "status"
          ],
          "type": "object"
        }
      },
      "$id": "https://smush.local/schemas/device-sync.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "Response of GET /device/sync: everything an enrolled device needs in one round trip (B-04). apps lists the device's latest deployment per app; archived apps are absent. trustRoot is the pinned-key set (A-03). grants is filled by the permissions package through a SyncExtender and is always an array.",
      "properties": {
        "apps": {
          "items": {
            "$ref": "#/$defs/App"
          },
          "maxItems": 2e3,
          "type": "array"
        },
        "configVersion": {
          "const": 0,
          "description": "Deprecated: always 0. Per-app config travels in apps[].config (CFG-01)."
        },
        "grants": {
          "description": "Live capability grants for this device (P-01, SEC-03). Clients apply them as the only source of grants: absent = denied.",
          "items": {
            "additionalProperties": false,
            "properties": {
              "appId": {
                "description": "App UUID (apps.id), same value as apps[].appUuid",
                "maxLength": 64,
                "type": "string"
              },
              "capability": {
                "description": "Capability id, e.g. ai.chat",
                "maxLength": 128,
                "type": "string"
              },
              "decision": {
                "enum": [
                  "allow",
                  "deny"
                ]
              },
              "expiresAt": {
                "description": "Grant is denied at/after this UTC instant",
                "format": "date-time",
                "type": [
                  "string",
                  "null"
                ]
              }
            },
            "required": [
              "appId",
              "capability",
              "decision"
            ],
            "type": "object"
          },
          "maxItems": 512,
          "type": "array"
        },
        "protocol": {
          "const": 1,
          "description": "Wire protocol version of this response (API-01)"
        },
        "serverId": {
          "description": "Stable id of this server instance (opaque to devices); empty before the servers row exists",
          "maxLength": 64,
          "type": "string"
        },
        "serverTime": {
          "description": "Server clock, RFC 3339 UTC; devices use it to spot clock drift, never to authorise",
          "format": "date-time",
          "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}Z$",
          "type": "string"
        },
        "trustRoot": {
          "items": {
            "$ref": "#/$defs/TrustKey"
          },
          "maxItems": 32,
          "type": "array"
        },
        "trustRotations": {
          "description": "Signing-key rotation chain in chronological order (A-03). Each statement is signed by the previous key over the exact UTF-8 bytes of `statement`.",
          "items": {
            "additionalProperties": false,
            "properties": {
              "signature": {
                "description": "Base64 Ed25519 signature by previousKeyId",
                "maxLength": 128,
                "type": "string"
              },
              "statement": {
                "description": "Canonical JSON {type:'smush.key-rotation',newKeyId,newPublicKey,previousKeyId,notBefore}",
                "maxLength": 4096,
                "type": "string"
              }
            },
            "required": [
              "statement",
              "signature"
            ],
            "type": "object"
          },
          "maxItems": 32,
          "type": "array"
        }
      },
      "required": [
        "protocol",
        "serverId",
        "serverTime",
        "trustRoot",
        "apps",
        "grants",
        "configVersion"
      ],
      "title": "DeviceSync",
      "type": "object"
    },
    "error.v1": {
      "$id": "https://smush.local/schemas/error.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "properties": {
        "code": {
          "enum": [
            "UNAVAILABLE",
            "DENIED",
            "OFFLINE",
            "QUOTA",
            "TIMEOUT",
            "INVALID_ARGUMENT",
            "CONFLICT",
            "STALE_REVISION",
            "INCOMPATIBLE",
            "INTERNAL",
            "UNAUTHENTICATED",
            "FORBIDDEN",
            "NOT_FOUND",
            "CANCELLED"
          ],
          "type": "string"
        },
        "details": {
          "type": "object"
        },
        "message": {
          "maxLength": 2048,
          "type": "string"
        },
        "retryable": {
          "type": "boolean"
        }
      },
      "required": [
        "code",
        "message",
        "retryable"
      ],
      "title": "SmushError",
      "type": "object"
    },
    "manifest.v1": {
      "$defs": {
        "Hash": {
          "pattern": "^sha256:[0-9a-f]{64}$",
          "type": "string"
        }
      },
      "$id": "https://smush.local/schemas/manifest.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "Unsigned release manifest (B-03). Signed form = RFC 8785 canonical bytes of this object + detached Ed25519 signature.",
      "properties": {
        "appId": {
          "maxLength": 128,
          "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
          "type": "string"
        },
        "appUuid": {
          "format": "uuid",
          "type": "string"
        },
        "assets": {
          "items": {
            "additionalProperties": false,
            "properties": {
              "bytes": {
                "maximum": 10485760,
                "minimum": 0,
                "type": "integer"
              },
              "hash": {
                "$ref": "#/$defs/Hash"
              },
              "path": {
                "maxLength": 128,
                "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$",
                "type": "string"
              }
            },
            "required": [
              "path",
              "hash",
              "bytes"
            ],
            "type": "object"
          },
          "maxItems": 256,
          "type": "array"
        },
        "backend": {
          "additionalProperties": false,
          "properties": {
            "image": {
              "description": "OCI image pinned by digest",
              "maxLength": 256,
              "type": "string"
            },
            "jobs": {
              "description": "Durable job types this backend handles (J-01). The bundle exports a handler for each under `jobs`; the server rejects submissions of undeclared types.",
              "items": {
                "additionalProperties": false,
                "properties": {
                  "safeToRetry": {
                    "default": false,
                    "description": "May a started attempt whose outcome is unknown (crash, timeout, lease expiry) be re-run? false settles it as unknown_outcome (J-01: never replay ambiguous side effects).",
                    "type": "boolean"
                  },
                  "type": {
                    "pattern": "^[a-z][a-z0-9_.-]{0,63}$",
                    "type": "string"
                  }
                },
                "required": [
                  "type"
                ],
                "type": "object"
              },
              "maxItems": 32,
              "type": "array"
            },
            "kind": {
              "enum": [
                "none",
                "external",
                "wasm-js",
                "oci"
              ]
            },
            "object": {
              "$ref": "#/$defs/Hash"
            }
          },
          "required": [
            "kind"
          ],
          "type": [
            "object",
            "null"
          ]
        },
        "configSchema": {
          "description": "CFG-01 config schema (JSON Schema subset) or null",
          "type": [
            "object",
            "null"
          ]
        },
        "createdAt": {
          "format": "date-time",
          "type": "string"
        },
        "displayName": {
          "maxLength": 64,
          "type": "string"
        },
        "entryBytes": {
          "maximum": 10485760,
          "minimum": 1,
          "type": "integer"
        },
        "entryKind": {
          "enum": [
            "script",
            "react"
          ]
        },
        "entryObject": {
          "$ref": "#/$defs/Hash"
        },
        "generation": {
          "minimum": 1,
          "type": "integer"
        },
        "parentGeneration": {
          "minimum": 1,
          "type": [
            "integer",
            "null"
          ]
        },
        "requestedCapabilities": {
          "items": {
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          },
          "maxItems": 64,
          "type": "array",
          "uniqueItems": true
        },
        "runtimeRange": {
          "maxLength": 64,
          "type": "string"
        },
        "schemaVersion": {
          "const": 1
        },
        "sdkVersion": {
          "pattern": "^[0-9]+\\.[0-9]+\\.[0-9]+$",
          "type": "string"
        },
        "sourceObject": {
          "$ref": "#/$defs/Hash"
        },
        "storageSchemaVersion": {
          "minimum": 0,
          "type": "integer"
        },
        "targets": {
          "items": {
            "enum": [
              "watchos",
              "ios",
              "android",
              "preview"
            ]
          },
          "minItems": 1,
          "type": "array",
          "uniqueItems": true
        },
        "uiProtocolVersion": {
          "const": 1
        }
      },
      "required": [
        "schemaVersion",
        "appId",
        "appUuid",
        "generation",
        "runtimeRange",
        "sdkVersion",
        "uiProtocolVersion",
        "targets",
        "entryKind",
        "entryObject",
        "entryBytes",
        "assets",
        "requestedCapabilities",
        "storageSchemaVersion",
        "createdAt"
      ],
      "title": "ReleaseManifest",
      "type": "object"
    },
    "signed-release.v1": {
      "$id": "https://smush.local/schemas/signed-release.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "What devices receive in /device/sync: manifest JSON text exactly as signed, plus detached signature.",
      "properties": {
        "alg": {
          "const": "Ed25519"
        },
        "keyId": {
          "type": "string"
        },
        "manifest": {
          "description": "RFC 8785 canonical JSON text of manifest.v1; verify signature over its UTF-8 bytes BEFORE parsing",
          "type": "string"
        },
        "signature": {
          "description": "base64 (std, padded) Ed25519 signature",
          "type": "string"
        }
      },
      "required": [
        "manifest",
        "signature",
        "keyId",
        "alg"
      ],
      "title": "SignedRelease",
      "type": "object"
    },
    "smush-toml.v1": {
      "$id": "https://smush.local/schemas/smush-toml.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "smush.toml after TOML decoding (B-01).",
      "properties": {
        "assets": {
          "description": "assets directory, default 'assets'",
          "type": "string"
        },
        "backend": {
          "additionalProperties": false,
          "properties": {
            "connection": {
              "type": "string"
            },
            "entry": {
              "pattern": "^[A-Za-z0-9_./-]+\\.(ts|tsx|js|jsx)$",
              "type": "string"
            },
            "image": {
              "type": "string"
            },
            "jobs": {
              "description": "Durable job types this backend handles (J-01). The bundle exports a handler for each under `jobs`; the server rejects submissions of undeclared types.",
              "items": {
                "additionalProperties": false,
                "properties": {
                  "safe_to_retry": {
                    "default": false,
                    "description": "May a started attempt whose outcome is unknown (crash, timeout, lease expiry) be re-run? false settles it as unknown_outcome (J-01: never replay ambiguous side effects).",
                    "type": "boolean"
                  },
                  "type": {
                    "pattern": "^[a-z][a-z0-9_.-]{0,63}$",
                    "type": "string"
                  }
                },
                "required": [
                  "type"
                ],
                "type": "object"
              },
              "maxItems": 32,
              "type": "array"
            },
            "kind": {
              "enum": [
                "none",
                "external",
                "wasm-js",
                "oci"
              ]
            }
          },
          "required": [
            "kind"
          ],
          "type": "object"
        },
        "capabilities": {
          "items": {
            "type": "string"
          },
          "type": "array",
          "uniqueItems": true
        },
        "config_schema": {
          "description": "path to config.schema.json",
          "type": "string"
        },
        "entry": {
          "pattern": "^[A-Za-z0-9_./-]+\\.(ts|tsx|js|jsx)$",
          "type": "string"
        },
        "entry_kind": {
          "enum": [
            "script",
            "react"
          ]
        },
        "id": {
          "maxLength": 128,
          "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
          "type": "string"
        },
        "launcher": {
          "type": "boolean"
        },
        "minimum_runtime": {
          "pattern": "^[0-9]+\\.[0-9]+\\.[0-9]+$",
          "type": "string"
        },
        "name": {
          "maxLength": 64,
          "minLength": 1,
          "type": "string"
        },
        "schema": {
          "const": 1
        },
        "storage": {
          "additionalProperties": false,
          "properties": {
            "collections": {
              "description": "path to collections.json",
              "type": "string"
            },
            "schema_version": {
              "minimum": 0,
              "type": "integer"
            }
          },
          "type": "object"
        },
        "targets": {
          "items": {
            "enum": [
              "watchos",
              "ios",
              "android",
              "preview"
            ]
          },
          "minItems": 1,
          "type": "array",
          "uniqueItems": true
        }
      },
      "required": [
        "schema",
        "id",
        "name",
        "entry",
        "entry_kind",
        "targets"
      ],
      "title": "SmushToml",
      "type": "object"
    },
    "ui-event.v1": {
      "$id": "https://smush.local/schemas/ui-event.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "properties": {
        "eventType": {
          "enum": [
            "press",
            "change",
            "submit",
            "toggle",
            "dismiss",
            "endReached"
          ],
          "type": "string"
        },
        "handlerId": {
          "pattern": "^h[0-9]{1,15}$",
          "type": "string"
        },
        "instanceId": {
          "maxLength": 64,
          "type": "string"
        },
        "nodeId": {
          "maxLength": 64,
          "type": "string"
        },
        "payload": {
          "additionalProperties": false,
          "description": "change: {value:string|number}; toggle: {value:boolean}; submit: {value:string}; press/dismiss/endReached: none",
          "properties": {
            "value": {
              "maxLength": 4096,
              "type": [
                "string",
                "number",
                "boolean"
              ]
            }
          },
          "type": "object"
        },
        "revision": {
          "minimum": 0,
          "type": "integer"
        }
      },
      "required": [
        "instanceId",
        "revision",
        "nodeId",
        "eventType",
        "handlerId"
      ],
      "title": "UiEvent",
      "type": "object"
    },
    "ui-tree.v1": {
      "$defs": {
        "ButtonProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "disabled": {
              "type": "boolean"
            },
            "icon": {
              "maxLength": 64,
              "type": "string"
            },
            "label": {
              "$ref": "#/$defs/Text"
            },
            "onPress": {
              "$ref": "#/$defs/Handler"
            },
            "role": {
              "enum": [
                "default",
                "primary",
                "destructive",
                "cancel"
              ]
            }
          },
          "unevaluatedProperties": false
        },
        "Color": {
          "description": "Portable design token or #RRGGBB / #RRGGBBAA",
          "pattern": "^(primary|secondary|accent|danger|success|warning|muted|background|surface|text|textSecondary|#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?)$",
          "type": "string"
        },
        "Common": {
          "description": "Props allowed on every node",
          "properties": {
            "accessibilityHint": {
              "$ref": "#/$defs/Text"
            },
            "accessibilityLabel": {
              "$ref": "#/$defs/Text"
            },
            "hidden": {
              "type": "boolean"
            },
            "key": {
              "maxLength": 128,
              "type": "string"
            },
            "style": {
              "$ref": "#/$defs/Style"
            },
            "testId": {
              "maxLength": 64,
              "type": "string"
            }
          },
          "type": "object"
        },
        "EmptyStateProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "icon": {
              "maxLength": 64,
              "type": "string"
            },
            "message": {
              "$ref": "#/$defs/Text"
            },
            "title": {
              "$ref": "#/$defs/Text"
            }
          },
          "required": [
            "title"
          ],
          "unevaluatedProperties": false
        },
        "Handler": {
          "pattern": "^h[0-9]{1,15}$",
          "type": "string"
        },
        "IconProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "name": {
              "enum": [
                "mic",
                "check",
                "close",
                "plus",
                "minus",
                "trash",
                "gear",
                "back",
                "forward",
                "home",
                "list",
                "star",
                "heart",
                "info",
                "warning",
                "error",
                "refresh",
                "send",
                "search",
                "play",
                "pause",
                "stop",
                "cloud",
                "cloud-off",
                "lock",
                "unlock",
                "user",
                "bolt",
                "clock"
              ]
            },
            "size": {
              "maximum": 96,
              "minimum": 8,
              "type": "number"
            }
          },
          "required": [
            "name"
          ],
          "unevaluatedProperties": false
        },
        "Id": {
          "pattern": "^[A-Za-z0-9_.:-]{1,64}$",
          "type": "string"
        },
        "ImageProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "asset": {
              "description": "path in manifest assets",
              "pattern": "^[A-Za-z0-9_./-]{1,128}$",
              "type": "string"
            },
            "fit": {
              "enum": [
                "contain",
                "cover"
              ]
            },
            "height": {
              "maximum": 2048,
              "minimum": 1,
              "type": "number"
            },
            "width": {
              "maximum": 2048,
              "minimum": 1,
              "type": "number"
            }
          },
          "required": [
            "asset"
          ],
          "unevaluatedProperties": false
        },
        "ListProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "onEndReached": {
              "$ref": "#/$defs/Handler"
            }
          },
          "unevaluatedProperties": false
        },
        "ModalProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "onDismiss": {
              "$ref": "#/$defs/Handler"
            },
            "open": {
              "type": "boolean"
            },
            "title": {
              "$ref": "#/$defs/Text"
            }
          },
          "required": [
            "open"
          ],
          "unevaluatedProperties": false
        },
        "NavigationLinkProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "label": {
              "$ref": "#/$defs/Text"
            },
            "onPress": {
              "$ref": "#/$defs/Handler"
            }
          },
          "required": [
            "label"
          ],
          "unevaluatedProperties": false
        },
        "Node": {
          "additionalProperties": false,
          "allOf": [
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Screen"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/ScreenProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "enum": [
                      "VStack",
                      "HStack",
                      "ZStack"
                    ]
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/StackProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "ScrollView"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/ScrollProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Text"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/TextProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Button"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/ButtonProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Icon"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/IconProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Image"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/ImageProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "List"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/ListProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "enum": [
                      "Divider",
                      "Spacer"
                    ]
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/PlainProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "TextInput"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/TextInputProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Toggle"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/ToggleProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Picker"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/PickerProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Slider"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/SliderProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Progress"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/ProgressProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "NavigationLink"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/NavigationLinkProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "Modal"
                  }
                }
              },
              "then": {
                "properties": {
                  "props": {
                    "$ref": "#/$defs/ModalProps"
                  }
                }
              }
            },
            {
              "if": {
                "properties": {
                  "type": {
                    "const": "EmptyState"
                  }
                }
              },
              "then": {
                "properties": {
                  "children": {
                    "maxItems": 0
                  },
                  "props": {
                    "$ref": "#/$defs/EmptyStateProps"
                  }
                }
              }
            }
          ],
          "properties": {
            "children": {
              "items": {
                "$ref": "#/$defs/Node"
              },
              "maxItems": 500,
              "type": "array"
            },
            "id": {
              "$ref": "#/$defs/Id"
            },
            "props": {
              "type": "object"
            },
            "type": {
              "enum": [
                "Screen",
                "VStack",
                "HStack",
                "ZStack",
                "ScrollView",
                "Text",
                "Button",
                "Icon",
                "Image",
                "List",
                "Divider",
                "Spacer",
                "TextInput",
                "Toggle",
                "Picker",
                "Slider",
                "Progress",
                "NavigationLink",
                "Modal",
                "EmptyState"
              ]
            }
          },
          "required": [
            "id",
            "type",
            "props",
            "children"
          ],
          "type": "object"
        },
        "PickerProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "label": {
              "$ref": "#/$defs/Text"
            },
            "onChange": {
              "$ref": "#/$defs/Handler"
            },
            "options": {
              "items": {
                "additionalProperties": false,
                "properties": {
                  "label": {
                    "$ref": "#/$defs/Text"
                  },
                  "value": {
                    "maxLength": 256,
                    "type": "string"
                  }
                },
                "required": [
                  "value",
                  "label"
                ],
                "type": "object"
              },
              "maxItems": 100,
              "type": "array"
            },
            "value": {
              "maxLength": 256,
              "type": "string"
            }
          },
          "required": [
            "options"
          ],
          "unevaluatedProperties": false
        },
        "PlainProps": {
          "$ref": "#/$defs/Common",
          "unevaluatedProperties": false
        },
        "ProgressProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "label": {
              "$ref": "#/$defs/Text"
            },
            "value": {
              "description": "omit for indeterminate",
              "maximum": 1,
              "minimum": 0,
              "type": "number"
            }
          },
          "unevaluatedProperties": false
        },
        "ScreenProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "title": {
              "$ref": "#/$defs/Text"
            }
          },
          "unevaluatedProperties": false
        },
        "ScrollProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "axis": {
              "enum": [
                "vertical",
                "horizontal"
              ]
            }
          },
          "unevaluatedProperties": false
        },
        "SliderProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "label": {
              "$ref": "#/$defs/Text"
            },
            "max": {
              "type": "number"
            },
            "min": {
              "type": "number"
            },
            "onChange": {
              "$ref": "#/$defs/Handler"
            },
            "step": {
              "exclusiveMinimum": 0,
              "type": "number"
            },
            "value": {
              "type": "number"
            }
          },
          "required": [
            "value"
          ],
          "unevaluatedProperties": false
        },
        "Space": {
          "maximum": 64,
          "minimum": 0,
          "type": "number"
        },
        "StackProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "alignment": {
              "enum": [
                "leading",
                "center",
                "trailing",
                "top",
                "bottom",
                "stretch"
              ]
            },
            "spacing": {
              "$ref": "#/$defs/Space"
            }
          },
          "unevaluatedProperties": false
        },
        "Style": {
          "additionalProperties": false,
          "properties": {
            "align": {
              "enum": [
                "leading",
                "center",
                "trailing",
                "stretch"
              ]
            },
            "background": {
              "$ref": "#/$defs/Color"
            },
            "color": {
              "$ref": "#/$defs/Color"
            },
            "cornerRadius": {
              "maximum": 64,
              "minimum": 0,
              "type": "number"
            },
            "flex": {
              "maximum": 12,
              "minimum": 0,
              "type": "number"
            },
            "fontSize": {
              "enum": [
                "caption",
                "footnote",
                "body",
                "headline",
                "title",
                "largeTitle"
              ]
            },
            "fontWeight": {
              "enum": [
                "regular",
                "medium",
                "semibold",
                "bold"
              ]
            },
            "opacity": {
              "maximum": 1,
              "minimum": 0,
              "type": "number"
            },
            "padding": {
              "$ref": "#/$defs/Space"
            },
            "paddingH": {
              "$ref": "#/$defs/Space"
            },
            "paddingV": {
              "$ref": "#/$defs/Space"
            },
            "textAlign": {
              "enum": [
                "leading",
                "center",
                "trailing"
              ]
            }
          },
          "type": "object"
        },
        "Text": {
          "maxLength": 4096,
          "type": "string"
        },
        "TextInputProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "dictation": {
              "description": "prefer native dictation entry on watch",
              "type": "boolean"
            },
            "maxLength": {
              "maximum": 4096,
              "minimum": 1,
              "type": "integer"
            },
            "multiline": {
              "type": "boolean"
            },
            "onChange": {
              "$ref": "#/$defs/Handler"
            },
            "onSubmit": {
              "$ref": "#/$defs/Handler"
            },
            "placeholder": {
              "$ref": "#/$defs/Text"
            },
            "value": {
              "$ref": "#/$defs/Text"
            }
          },
          "unevaluatedProperties": false
        },
        "TextProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "lineLimit": {
              "maximum": 100,
              "minimum": 1,
              "type": "integer"
            },
            "text": {
              "$ref": "#/$defs/Text"
            }
          },
          "required": [
            "text"
          ],
          "unevaluatedProperties": false
        },
        "ToggleProps": {
          "$ref": "#/$defs/Common",
          "properties": {
            "disabled": {
              "type": "boolean"
            },
            "label": {
              "$ref": "#/$defs/Text"
            },
            "onToggle": {
              "$ref": "#/$defs/Handler"
            },
            "value": {
              "type": "boolean"
            }
          },
          "required": [
            "value"
          ],
          "unevaluatedProperties": false
        }
      },
      "$id": "https://smush.local/schemas/ui-tree.v1.json",
      "$schema": "https://json-schema.org/draft/2020-12/schema",
      "additionalProperties": false,
      "description": "Full-tree commit (R-02). Hosts additionally enforce: depth <= 32, node count <= 500 (watch) / 2000 (phone), serialized size <= 256 KiB (watch), unique node ids, handler tokens only in handler props.",
      "properties": {
        "instanceId": {
          "maxLength": 64,
          "type": "string"
        },
        "protocol": {
          "const": 1
        },
        "revision": {
          "minimum": 0,
          "type": "integer"
        },
        "root": {
          "$ref": "#/$defs/Node"
        }
      },
      "required": [
        "protocol",
        "instanceId",
        "revision",
        "root"
      ],
      "title": "UiTree",
      "type": "object"
    }
  };

  // node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/internal.js
  function isRecord(value) {
    return typeof value === "object" && value !== null && !Array.isArray(value);
  }
  function asRecord(value) {
    return isRecord(value) ? value : {};
  }
  function asArray(value) {
    return Array.isArray(value) ? value : [];
  }
  function readString(value) {
    return typeof value === "string" ? value : void 0;
  }
  function readStringArray(value) {
    return Array.isArray(value) && value.every((item) => typeof item === "string") ? value : [];
  }
  function schemaKey(ref) {
    const withoutFragment = ref.split("#")[0] ?? "";
    const base = (withoutFragment.split("/").pop() ?? "").replace(/\.json$/u, "");
    return base;
  }
  function patternToRegExp(pattern) {
    try {
      return new RegExp(pattern, "u");
    } catch {
      return new RegExp(pattern);
    }
  }

  // node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/schema.js
  var MAX_POINTER_DEPTH = 16;
  var MAX_SCHEMA_CHAIN = 64;
  var MAX_SCHEMA_DEPTH = 512;
  var DEPTH_MESSAGE = "schema nesting too deep";
  var FALSE_SCHEMA_MESSAGE = "nothing is valid against a false schema";
  var NO_CHAIN = [];
  function depthErrors(errors) {
    return errors.filter((error) => error.message === DEPTH_MESSAGE);
  }
  function pointerWalk(node2, segments) {
    let current = node2;
    for (const segment of segments) {
      if (current === void 0)
        return void 0;
      const next = current[segment];
      if (!isRecord(next))
        return void 0;
      current = next;
    }
    return current;
  }
  function resolveRef(ref, root, schemas2) {
    const hash = ref.indexOf("#");
    const filePart = hash === -1 ? ref : ref.slice(0, hash);
    const pointer = hash === -1 ? "" : ref.slice(hash + 1);
    let base;
    if (filePart === "" || filePart === root["$id"] || basename(filePart) === basename(String(root["$id"] ?? ""))) {
      base = root;
    } else {
      base = schemas2[schemaKey(filePart)];
    }
    if (base === void 0)
      return void 0;
    if (pointer === "")
      return base;
    const segments = pointer.split("/").slice(1).map(decodePointer);
    if (segments.length > MAX_POINTER_DEPTH)
      return void 0;
    return pointerWalk(base, segments);
  }
  function decodePointer(segment) {
    return segment.replace(/~1/gu, "/").replace(/~0/gu, "~");
  }
  function basename(path) {
    const parts = path.split("/");
    return parts[parts.length - 1] ?? "";
  }
  function matchesType(value, expected) {
    switch (expected) {
      case "object":
        return isRecord(value);
      case "array":
        return Array.isArray(value);
      case "string":
        return typeof value === "string";
      case "number":
        return typeof value === "number" && Number.isFinite(value);
      case "integer":
        return typeof value === "number" && Number.isInteger(value);
      case "boolean":
        return typeof value === "boolean";
      case "null":
        return value === null;
      default:
        return true;
    }
  }
  function validateSubschema(value, subschema, root, schemas2, path, depth, chain, viaValue) {
    if (subschema === true)
      return [];
    if (subschema === false)
      return [{ path, message: FALSE_SCHEMA_MESSAGE }];
    if (!isRecord(subschema))
      return [];
    const nextDepth = depth + 1;
    if (nextDepth > MAX_SCHEMA_DEPTH)
      return [{ path, message: DEPTH_MESSAGE }];
    if (viaValue)
      return validateAt(value, subschema, root, schemas2, path, nextDepth, NO_CHAIN);
    if (chain.length + 1 > MAX_SCHEMA_CHAIN || chain.includes(subschema)) {
      return [{ path, message: DEPTH_MESSAGE }];
    }
    return validateAt(value, subschema, root, schemas2, path, nextDepth, [...chain, subschema]);
  }
  function validateWithSchema(value, schema, root, schemas2, path) {
    if (typeof schema === "boolean") {
      return schema ? [] : [{ path, message: FALSE_SCHEMA_MESSAGE }];
    }
    return validateAt(value, schema, root, schemas2, path, 0, [schema]);
  }
  function validateAt(value, schema, root, schemas2, path, depth, chain) {
    const errors = [];
    const ref = schema["$ref"];
    if (typeof ref === "string") {
      const target = resolveRef(ref, root, schemas2);
      if (target === void 0) {
        errors.push({ path, message: `unresolvable $ref ${ref}` });
        return errors;
      }
      return validateSubschema(value, target, root, schemas2, path, depth, chain, false);
    }
    const type = schema["type"];
    if (type !== void 0) {
      const expected = Array.isArray(type) ? type : [type];
      if (!expected.some((t) => typeof t === "string" && matchesType(value, t))) {
        errors.push({ path, message: `expected type ${expected.join("|")}, got ${typeName(value)}` });
        return errors;
      }
    }
    if ("const" in schema && !deepEqual(value, schema["const"])) {
      errors.push({ path, message: `expected const ${JSON.stringify(schema["const"])}` });
    }
    if (Array.isArray(schema["enum"])) {
      const allowed = schema["enum"];
      if (!allowed.some((candidate) => deepEqual(value, candidate))) {
        errors.push({ path, message: `${JSON.stringify(value)} is not one of ${allowed.map((a) => JSON.stringify(a)).join(", ")}` });
      }
    }
    if (typeof value === "string") {
      const pattern = schema["pattern"];
      if (typeof pattern === "string" && !new RegExp(pattern, "u").test(value)) {
        errors.push({ path, message: `does not match pattern ${pattern}` });
      }
      if (typeof schema["minLength"] === "number" && value.length < schema["minLength"]) {
        errors.push({ path, message: `shorter than minLength ${String(schema["minLength"])}` });
      }
      if (typeof schema["maxLength"] === "number" && value.length > schema["maxLength"]) {
        errors.push({ path, message: `longer than maxLength ${String(schema["maxLength"])}` });
      }
    }
    if (typeof value === "number") {
      if (typeof schema["minimum"] === "number" && value < schema["minimum"]) {
        errors.push({ path, message: `below minimum ${String(schema["minimum"])}` });
      }
      if (typeof schema["maximum"] === "number" && value > schema["maximum"]) {
        errors.push({ path, message: `above maximum ${String(schema["maximum"])}` });
      }
      if (typeof schema["exclusiveMinimum"] === "number" && value <= schema["exclusiveMinimum"]) {
        errors.push({ path, message: `not above exclusiveMinimum ${String(schema["exclusiveMinimum"])}` });
      }
      if (typeof schema["exclusiveMaximum"] === "number" && value >= schema["exclusiveMaximum"]) {
        errors.push({ path, message: `not below exclusiveMaximum ${String(schema["exclusiveMaximum"])}` });
      }
    }
    if (isRecord(value)) {
      const required = schema["required"];
      if (Array.isArray(required)) {
        for (const key of required) {
          if (typeof key === "string" && !Object.prototype.hasOwnProperty.call(value, key)) {
            errors.push({ path: `${path}.${key}`, message: "required property is missing" });
          }
        }
      }
      const nameCount = Object.keys(value).length;
      if (typeof schema["minProperties"] === "number" && nameCount < schema["minProperties"]) {
        errors.push({ path, message: `fewer than minProperties ${String(schema["minProperties"])}` });
      }
      if (typeof schema["maxProperties"] === "number" && nameCount > schema["maxProperties"]) {
        errors.push({ path, message: `more than maxProperties ${String(schema["maxProperties"])}` });
      }
      const properties = schema["properties"];
      const known = /* @__PURE__ */ new Set();
      if (isRecord(properties)) {
        for (const key of Object.keys(properties)) {
          known.add(key);
          if (Object.prototype.hasOwnProperty.call(value, key)) {
            errors.push(...validateSubschema(value[key], properties[key], root, schemas2, `${path}.${key}`, depth, chain, true));
          }
        }
      }
      if ("propertyNames" in schema) {
        for (const key of Object.keys(value)) {
          for (const e of validateSubschema(key, schema["propertyNames"], root, schemas2, `${path}.${key}`, depth, chain, true)) {
            errors.push({ path: e.path, message: `property name "${key}": ${e.message}` });
          }
        }
      }
      const additional = schema["additionalProperties"];
      if (additional === false) {
        for (const key of Object.keys(value)) {
          if (!known.has(key))
            errors.push({ path: `${path}.${key}`, message: `unknown property "${key}"` });
        }
      } else if (additional !== true) {
        for (const key of Object.keys(value)) {
          if (!known.has(key))
            errors.push(...validateSubschema(value[key], additional, root, schemas2, `${path}.${key}`, depth, chain, true));
        }
      }
    }
    if (Array.isArray(value)) {
      if ("items" in schema) {
        const items = schema["items"];
        value.forEach((item, index2) => {
          errors.push(...validateSubschema(item, items, root, schemas2, `${path}[${String(index2)}]`, depth, chain, true));
        });
      }
      if (typeof schema["minItems"] === "number" && value.length < schema["minItems"]) {
        errors.push({ path, message: `fewer than minItems ${String(schema["minItems"])}` });
      }
      if (typeof schema["maxItems"] === "number" && value.length > schema["maxItems"]) {
        errors.push({ path, message: `more than maxItems ${String(schema["maxItems"])}` });
      }
      if (schema["uniqueItems"] === true) {
        const seen = [];
        for (const item of value) {
          const key = JSON.stringify(item) ?? "?";
          if (seen.includes(key)) {
            errors.push({ path, message: `duplicate item ${key}` });
            break;
          }
          seen.push(key);
        }
      }
    }
    if ("not" in schema) {
      const inner = validateSubschema(value, schema["not"], root, schemas2, path, depth, chain, false);
      const nested = depthErrors(inner);
      if (nested.length > 0) {
        errors.push(...nested);
      } else if (inner.length === 0) {
        errors.push({ path, message: "matches a schema it must not match (not)" });
      }
    }
    for (const keyword of ["allOf", "anyOf", "oneOf"]) {
      const branches = schema[keyword];
      if (!Array.isArray(branches))
        continue;
      const results = branches.map((branch) => validateSubschema(value, branch, root, schemas2, path, depth, chain, false));
      if (keyword === "allOf") {
        for (const result of results)
          errors.push(...result);
        continue;
      }
      const cutOff = results.flatMap(depthErrors);
      if (cutOff.length > 0) {
        errors.push(...cutOff);
      } else if (keyword === "anyOf") {
        if (!results.some((result) => result.length === 0)) {
          errors.push({ path, message: "does not match any anyOf branch" });
        }
      } else if (results.filter((result) => result.length === 0).length !== 1) {
        errors.push({ path, message: "does not match exactly one oneOf branch" });
      }
    }
    if ("if" in schema) {
      const condition = validateSubschema(value, schema["if"], root, schemas2, path, depth, chain, false);
      const cutOff = depthErrors(condition);
      if (cutOff.length > 0) {
        errors.push(...cutOff);
        return errors;
      }
      const conditionMet = condition.length === 0;
      if (conditionMet) {
        errors.push(...validateSubschema(value, schema["then"], root, schemas2, path, depth, chain, false));
      } else {
        errors.push(...validateSubschema(value, schema["else"], root, schemas2, path, depth, chain, false));
      }
    }
    return errors;
  }
  function typeName(value) {
    if (value === null)
      return "null";
    if (Array.isArray(value))
      return "array";
    return typeof value;
  }
  function deepEqual(a, b) {
    if (a === b)
      return true;
    if (Array.isArray(a) && Array.isArray(b)) {
      return a.length === b.length && a.every((item, index2) => deepEqual(item, b[index2]));
    }
    if (isRecord(a) && isRecord(b)) {
      const keysA = Object.keys(a).sort();
      const keysB = Object.keys(b).sort();
      return keysA.length === keysB.length && keysA.every((key, index2) => key === keysB[index2] && deepEqual(a[key], b[key]));
    }
    return false;
  }

  // node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/validate.js
  var ALL_SCHEMAS = schemas;
  function schemaDocument(id) {
    const document = ALL_SCHEMAS[id];
    if (document === void 0)
      throw new Error(`@smush/protocol: schema ${id} is not generated`);
    return document;
  }
  var UI_TREE = schemaDocument("ui-tree.v1");
  var UI_EVENT = schemaDocument("ui-event.v1");
  var BRIDGE_REQUEST = schemaDocument("bridge-request.v1");
  var BRIDGE_RESPONSE = schemaDocument("bridge-response.v1");
  var DEFS = asRecord(UI_TREE["$defs"]);
  var NODE_DEF = asRecord(DEFS["Node"]);
  var COMMON_PROPS = Object.keys(asRecord(asRecord(DEFS["Common"])["properties"])).sort();
  var ID_PATTERN = patternToRegExp(readString(asRecord(DEFS["Id"])["pattern"]) ?? "^[A-Za-z0-9_.:-]{1,64}$");
  var HANDLER_PATTERN = patternToRegExp(readString(asRecord(DEFS["Handler"])["pattern"]) ?? "^h[0-9]{1,15}$");
  var STYLE_PROPS = Object.keys(asRecord(asRecord(DEFS["Style"])["properties"])).sort();
  var SCHEMA_NODE_TYPES = readStringArray(asRecord(asRecord(NODE_DEF["properties"])["type"])["enum"]);
  function collectInto(def, allow, required, handlers) {
    const ref = readString(def["$ref"]);
    if (ref !== void 0) {
      const target = resolveRef(ref, UI_TREE, ALL_SCHEMAS);
      if (target !== void 0)
        collectInto(target, allow, required, handlers);
    }
    const properties = asRecord(def["properties"]);
    for (const name of Object.keys(properties))
      allow.add(name);
    for (const name of readStringArray(def["required"]))
      required.add(name);
    for (const name of Object.keys(properties)) {
      const prop = asRecord(properties[name]);
      const flat = JSON.stringify(prop);
      if (flat.includes("$defs/Handler"))
        handlers.add(name);
    }
  }
  function specFor(propsDefs, leaf) {
    const allow = /* @__PURE__ */ new Set();
    const required = /* @__PURE__ */ new Set();
    const handlers = /* @__PURE__ */ new Set();
    for (const defName of propsDefs) {
      const def = DEFS[defName];
      if (isRecord(def))
        collectInto(def, allow, required, handlers);
    }
    return {
      allow: [...allow].sort(),
      required: [...required].sort(),
      handlers: [...handlers].sort(),
      leaf
    };
  }
  function mergeSpecs(a, b) {
    return {
      allow: [.../* @__PURE__ */ new Set([...a.allow, ...b.allow])].sort(),
      required: [.../* @__PURE__ */ new Set([...a.required, ...b.required])].sort(),
      handlers: [.../* @__PURE__ */ new Set([...a.handlers, ...b.handlers])].sort(),
      leaf: a.leaf && b.leaf
    };
  }
  function buildSpecs() {
    const specs = {};
    for (const branch of asArray(NODE_DEF["allOf"])) {
      const typeClause = asRecord(asRecord(asRecord(asRecord(branch)["if"])["properties"])["type"]);
      const single = readString(typeClause["const"]);
      const types = single !== void 0 ? [single] : readStringArray(typeClause["enum"]);
      if (types.length === 0)
        continue;
      const thenProps = asRecord(asRecord(asRecord(branch)["then"])["properties"]);
      const propsDefs = ["Common"];
      const propsRef = readString(asRecord(thenProps["props"])["$ref"]);
      if (propsRef !== void 0 && propsRef.startsWith("#/$defs/"))
        propsDefs.push(propsRef.slice(8));
      const leaf = asRecord(thenProps["children"])["maxItems"] === 0;
      const spec = specFor(propsDefs, leaf);
      for (const type of types) {
        const existing = specs[type];
        specs[type] = existing === void 0 ? spec : mergeSpecs(existing, spec);
      }
    }
    return specs;
  }
  var NODE_SPECS = buildSpecs();

  // node_modules/.pnpm/@smush+protocol@file+vendor+smush-sdk+protocol-0.1.0.tgz/node_modules/@smush/protocol/dist/generated/capabilities.js
  var capabilityRegistry = [
    {
      "consent": "ai-provider",
      "description": "Send a bounded message list to a configured provider alias and return one assistant reply.",
      "errors": [
        "INVALID_ARGUMENT",
        "INCOMPATIBLE",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "QUOTA",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "maxTokens": 200,
            "messages": [
              {
                "content": "Summarise today's ideas",
                "role": "user"
              }
            ]
          },
          "result": {
            "content": "Three ideas; one blocked on the bridge retry.",
            "finishReason": "stop",
            "model": "fake-chat-1"
          }
        }
      ],
      "grant": "ai.chat",
      "id": "ai.chat",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "maxTokens": {
            "maximum": 4096,
            "minimum": 1,
            "type": "integer"
          },
          "messages": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "content": {
                  "maxLength": 16384,
                  "minLength": 1,
                  "type": "string"
                },
                "role": {
                  "enum": [
                    "system",
                    "user",
                    "assistant"
                  ]
                }
              },
              "required": [
                "role",
                "content"
              ],
              "type": "object"
            },
            "maxItems": 50,
            "minItems": 1,
            "type": "array"
          },
          "provider": {
            "pattern": "^[a-z][a-z0-9-]{0,63}$",
            "type": "string"
          }
        },
        "required": [
          "messages"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxInputChars": 65536,
        "maxOutputTokens": 4096,
        "maxPerHour": 120
      },
      "location": "server",
      "namespace": "ai",
      "offline": "unavailable",
      "output": {
        "additionalProperties": false,
        "properties": {
          "content": {
            "maxLength": 16384,
            "type": "string"
          },
          "finishReason": {
            "enum": [
              "stop",
              "length",
              "content_filter",
              "error"
            ]
          },
          "model": {
            "maxLength": 128,
            "type": "string"
          }
        },
        "required": [
          "content",
          "model",
          "finishReason"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "List configured provider aliases with the capability flags this app may rely on.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": [
            {
              "alias": "default",
              "capabilities": [
                "chat",
                "json_mode"
              ]
            }
          ]
        }
      ],
      "grant": "ai.chat",
      "id": "ai.models",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "server",
      "namespace": "ai",
      "offline": "unavailable",
      "output": {
        "items": {
          "additionalProperties": false,
          "properties": {
            "alias": {
              "pattern": "^[a-z][a-z0-9-]{0,63}$",
              "type": "string"
            },
            "capabilities": {
              "items": {
                "enum": [
                  "chat",
                  "streaming",
                  "vision",
                  "tools",
                  "audio",
                  "json_mode"
                ]
              },
              "maxItems": 8,
              "type": "array"
            }
          },
          "required": [
            "alias",
            "capabilities"
          ],
          "type": "object"
        },
        "maxItems": 64,
        "type": "array"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "List installed apps with id, display name, active generation and optional icon reference.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": [
            {
              "appId": "com.example.idea-inbox",
              "generation": 14,
              "name": "Idea Inbox"
            },
            {
              "appId": "com.example.timer",
              "generation": 3,
              "icon": "assets/timer.png",
              "name": "Timer"
            }
          ]
        }
      ],
      "grant": "launcher",
      "id": "apps.listInstalled",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "apps",
      "offline": "works",
      "output": {
        "items": {
          "additionalProperties": false,
          "properties": {
            "appId": {
              "maxLength": 128,
              "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
              "type": "string"
            },
            "generation": {
              "minimum": 1,
              "type": "integer"
            },
            "icon": {
              "maxLength": 256,
              "pattern": "^[A-Za-z0-9_./-]{1,255}$",
              "type": "string"
            },
            "name": {
              "maxLength": 128,
              "minLength": 1,
              "type": "string"
            }
          },
          "required": [
            "appId",
            "name",
            "generation"
          ],
          "type": "object"
        },
        "maxItems": 256,
        "type": "array"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Send one request to this app's own backend route, optionally idempotent via a caller key.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "QUOTA",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "body": {
              "body": "idea"
            },
            "idempotencyKey": "idem-0001",
            "method": "POST",
            "path": "/v1/entries"
          },
          "result": {
            "body": {
              "id": "9a1b"
            },
            "headers": {
              "content-type": "application/json"
            },
            "status": 201
          }
        }
      ],
      "grant": "backend",
      "id": "backend.request",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "body": {
            "$ref": "#/$defs/jsonValue"
          },
          "idempotencyKey": {
            "maxLength": 64,
            "pattern": "^[A-Za-z0-9_-]{8,64}$",
            "type": "string"
          },
          "method": {
            "enum": [
              "GET",
              "POST",
              "PUT",
              "PATCH",
              "DELETE"
            ]
          },
          "path": {
            "maxLength": 256,
            "pattern": "^/[A-Za-z0-9._~%:@+/]{0,256}$",
            "type": "string"
          }
        },
        "required": [
          "method",
          "path"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxRequestBytes": 262144,
        "maxResponseBytes": 1048576
      },
      "location": "server",
      "namespace": "backend",
      "offline": "unavailable",
      "output": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "body": {
            "$ref": "#/$defs/jsonValue"
          },
          "headers": {
            "additionalProperties": {
              "maxLength": 8192,
              "type": "string"
            },
            "maxProperties": 64,
            "propertyNames": {
              "pattern": "^[A-Za-z0-9-]{1,64}$",
              "type": "string"
            },
            "type": "object"
          },
          "status": {
            "maximum": 599,
            "minimum": 100,
            "type": "integer"
          }
        },
        "required": [
          "status",
          "headers",
          "body"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "Return the safe registry subset for one method or one namespace; never leaks other apps' scope.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "method": "config.get"
          },
          "result": {
            "methods": [
              {
                "description": "Read the validated nonsecret configuration values and safe aliases for this install.",
                "errors": [
                  "INVALID_ARGUMENT",
                  "QUOTA",
                  "INTERNAL"
                ],
                "grant": null,
                "id": "config.get",
                "idempotent": true,
                "interaction": "query",
                "location": "device",
                "offline": "works",
                "sensitive": false,
                "targets": [
                  "watchos",
                  "ios",
                  "android",
                  "preview"
                ],
                "timeoutMs": 5e3,
                "version": 1
              }
            ]
          }
        }
      ],
      "grant": null,
      "id": "capabilities.describe",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "method": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          }
        },
        "required": [
          "method"
        ],
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "capabilities",
      "offline": "works",
      "output": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "methods": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "consent": {
                  "maxLength": 64,
                  "type": "string"
                },
                "description": {
                  "maxLength": 512,
                  "type": "string"
                },
                "errors": {
                  "items": {
                    "enum": [
                      "INVALID_ARGUMENT",
                      "NOT_FOUND",
                      "CONFLICT",
                      "STALE_REVISION",
                      "INCOMPATIBLE",
                      "DENIED",
                      "UNAVAILABLE",
                      "CANCELLED",
                      "OFFLINE",
                      "QUOTA",
                      "TIMEOUT",
                      "INTERNAL"
                    ]
                  },
                  "maxItems": 12,
                  "type": "array"
                },
                "grant": {
                  "type": [
                    "string",
                    "null"
                  ]
                },
                "id": {
                  "maxLength": 64,
                  "pattern": "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$",
                  "type": "string"
                },
                "idempotent": {
                  "type": "boolean"
                },
                "interaction": {
                  "enum": [
                    "query",
                    "mutation",
                    "user-initiated"
                  ]
                },
                "location": {
                  "enum": [
                    "device",
                    "server",
                    "preview"
                  ]
                },
                "offline": {
                  "enum": [
                    "works",
                    "queued",
                    "unavailable",
                    "platform-dependent"
                  ]
                },
                "sensitive": {
                  "type": "boolean"
                },
                "targets": {
                  "items": {
                    "enum": [
                      "watchos",
                      "ios",
                      "android",
                      "preview"
                    ]
                  },
                  "maxItems": 4,
                  "type": "array"
                },
                "timeoutMs": {
                  "maximum": 6e5,
                  "minimum": 1,
                  "type": "integer"
                },
                "version": {
                  "minimum": 1,
                  "type": "integer"
                }
              },
              "required": [
                "id",
                "version",
                "grant",
                "targets",
                "location",
                "interaction",
                "offline",
                "timeoutMs",
                "errors",
                "sensitive",
                "idempotent",
                "description"
              ],
              "type": "object"
            },
            "maxItems": 32,
            "type": "array"
          }
        },
        "required": [
          "methods"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Report evaluated availability as separate supported/configured/granted/online/available flags.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "method": "ai.chat"
          },
          "result": {
            "available": false,
            "configured": false,
            "granted": true,
            "online": true,
            "reason": "not_configured",
            "supported": true
          }
        }
      ],
      "grant": null,
      "id": "capabilities.status",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "method": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$",
            "type": "string"
          }
        },
        "required": [
          "method"
        ],
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "capabilities",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "available": {
            "type": "boolean"
          },
          "configured": {
            "type": "boolean"
          },
          "granted": {
            "type": "boolean"
          },
          "online": {
            "type": "boolean"
          },
          "reason": {
            "enum": [
              "not_supported",
              "not_configured",
              "not_granted",
              "offline",
              "user_denied",
              "os_denied",
              "rate_limited",
              "platform_unavailable"
            ]
          },
          "supported": {
            "type": "boolean"
          }
        },
        "required": [
          "supported",
          "configured",
          "granted",
          "online",
          "available"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Read validated nonsecret configuration values for this app install, served from cache offline.",
      "errors": [
        "INVALID_ARGUMENT",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "aliases": {
              "weather": "OpenWeather connection"
            },
            "values": {
              "enabled": true,
              "reminderHour": 7,
              "units": "metric"
            }
          }
        }
      ],
      "grant": null,
      "id": "config.get",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "limits": {
        "maxValueBytes": 262144,
        "maxValues": 128
      },
      "location": "device",
      "namespace": "config",
      "offline": "works",
      "output": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "aliases": {
            "additionalProperties": {
              "maxLength": 256,
              "type": "string"
            },
            "maxProperties": 32,
            "propertyNames": {
              "pattern": "^[a-z][a-zA-Z0-9_-]{0,63}$",
              "type": "string"
            },
            "type": "object"
          },
          "values": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 128,
            "propertyNames": {
              "pattern": "^[a-z][a-zA-Z0-9_]{0,63}$",
              "type": "string"
            },
            "type": "object"
          }
        },
        "required": [
          "values",
          "aliases"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "List safe connection aliases, allowed methods and path prefixes granted to this app.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": [
            {
              "alias": "weather",
              "methods": [
                "GET"
              ],
              "pathPrefixes": [
                "/v1/forecast"
              ]
            }
          ]
        }
      ],
      "grant": "connections",
      "id": "connections.list",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "connections",
      "offline": "works",
      "output": {
        "items": {
          "additionalProperties": false,
          "properties": {
            "alias": {
              "pattern": "^[a-z][a-z0-9-]{0,63}$",
              "type": "string"
            },
            "methods": {
              "items": {
                "enum": [
                  "GET",
                  "POST",
                  "PUT",
                  "PATCH",
                  "DELETE"
                ]
              },
              "maxItems": 5,
              "type": "array"
            },
            "pathPrefixes": {
              "items": {
                "maxLength": 256,
                "pattern": "^/[A-Za-z0-9._/-]{0,255}$",
                "type": "string"
              },
              "maxItems": 16,
              "minItems": 1,
              "type": "array"
            }
          },
          "required": [
            "alias",
            "methods",
            "pathPrefixes"
          ],
          "type": "object"
        },
        "maxItems": 64,
        "type": "array"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Issue one brokered HTTP request to a granted connection alias; credentials never reach the device.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "QUOTA",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "alias": "weather",
            "method": "GET",
            "path": "/v1/forecast/current"
          },
          "result": {
            "body": {
              "tempC": 4
            },
            "headers": {
              "content-type": "application/json"
            },
            "status": 200,
            "truncated": false
          }
        }
      ],
      "grant": "connections",
      "id": "connections.request",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "alias": {
            "pattern": "^[a-z][a-z0-9-]{0,63}$",
            "type": "string"
          },
          "body": {
            "$ref": "#/$defs/jsonValue"
          },
          "method": {
            "enum": [
              "GET",
              "POST",
              "PUT",
              "PATCH",
              "DELETE"
            ]
          },
          "path": {
            "maxLength": 512,
            "pattern": "^/[A-Za-z0-9._~%:@+/]{0,512}$",
            "type": "string"
          },
          "query": {
            "additionalProperties": {
              "maxLength": 1024,
              "type": "string"
            },
            "maxProperties": 32,
            "propertyNames": {
              "pattern": "^[A-Za-z0-9_.-]{1,64}$",
              "type": "string"
            },
            "type": "object"
          }
        },
        "required": [
          "alias",
          "method",
          "path"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxPerMinute": 30,
        "maxRequestBytes": 262144,
        "maxResponseBytes": 1048576
      },
      "location": "server",
      "namespace": "connections",
      "offline": "unavailable",
      "output": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "body": {
            "$ref": "#/$defs/jsonValue"
          },
          "bodyText": {
            "maxLength": 262144,
            "type": "string"
          },
          "headers": {
            "additionalProperties": {
              "maxLength": 8192,
              "type": "string"
            },
            "maxProperties": 64,
            "propertyNames": {
              "pattern": "^[A-Za-z0-9-]{1,64}$",
              "type": "string"
            },
            "type": "object"
          },
          "status": {
            "maximum": 599,
            "minimum": 100,
            "type": "integer"
          },
          "truncated": {
            "type": "boolean"
          }
        },
        "required": [
          "status",
          "headers",
          "truncated"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "Describe every collection this app declared, with fields, types, indexes and primary key.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": [
            {
              "fields": [
                {
                  "indexed": false,
                  "name": "id",
                  "required": true,
                  "type": "string"
                },
                {
                  "indexed": false,
                  "name": "body",
                  "required": true,
                  "type": "string"
                },
                {
                  "indexed": true,
                  "name": "createdAt",
                  "required": true,
                  "type": "datetime"
                }
              ],
              "name": "entries",
              "primaryKey": "id",
              "recordCount": 42
            }
          ]
        }
      ],
      "grant": "storage.db",
      "id": "db.collections",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "items": {
          "additionalProperties": false,
          "properties": {
            "fields": {
              "items": {
                "additionalProperties": false,
                "properties": {
                  "indexed": {
                    "type": "boolean"
                  },
                  "name": {
                    "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                    "type": "string"
                  },
                  "required": {
                    "type": "boolean"
                  },
                  "type": {
                    "enum": [
                      "string",
                      "number",
                      "integer",
                      "boolean",
                      "json",
                      "datetime"
                    ]
                  }
                },
                "required": [
                  "name",
                  "type"
                ],
                "type": "object"
              },
              "maxItems": 64,
              "type": "array"
            },
            "name": {
              "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
              "type": "string"
            },
            "primaryKey": {
              "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
              "type": "string"
            },
            "recordCount": {
              "minimum": 0,
              "type": "integer"
            }
          },
          "required": [
            "name",
            "fields"
          ],
          "type": "object"
        },
        "maxItems": 64,
        "type": "array"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Declare a new versioned collection with typed fields, indexes and a primary key. A `datetime` value is an RFC 3339 `date-time` with an explicit offset: ^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,9})?(Z|[+-]\\d{2}:\\d{2})$ (month 01-12, day valid, hour 00-23, minute 00-59, second 00-60, offset hour 00-23; lowercase t/z and a missing offset refused), stored as written. A value matches its declared type: `integer` is a JSON number with no fractional part in the safe-integer range. ADR-0037 rules 1-2.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "fields": {
              "body": {
                "required": true,
                "type": "string"
              },
              "id": {
                "required": true,
                "type": "string"
              }
            },
            "name": "entries",
            "primaryKey": "id"
          },
          "result": {
            "created": true,
            "name": "entries",
            "version": 1
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.createCollection",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "fields": {
            "additionalProperties": {
              "additionalProperties": false,
              "description": "Column declaration keyed by field name.",
              "properties": {
                "indexed": {
                  "type": "boolean"
                },
                "required": {
                  "type": "boolean"
                },
                "type": {
                  "enum": [
                    "string",
                    "number",
                    "integer",
                    "boolean",
                    "json",
                    "datetime"
                  ]
                }
              },
              "required": [
                "type"
              ],
              "type": "object"
            },
            "maxProperties": 64,
            "minProperties": 1,
            "propertyNames": {
              "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
              "type": "string"
            },
            "type": "object"
          },
          "name": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "primaryKey": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          }
        },
        "required": [
          "name",
          "fields"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxCollections": 64,
        "maxFields": 64
      },
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "created": {
            "type": "boolean"
          },
          "name": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "version": {
            "minimum": 1,
            "type": "integer"
          }
        },
        "required": [
          "name",
          "created"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Delete one record by primary key; deleting an absent record succeeds.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "collection": "entries",
            "id": "9a1b"
          },
          "result": {
            "deleted": true,
            "id": "9a1b"
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.delete",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "collection": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "id": {
            "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
            "type": "string"
          }
        },
        "required": [
          "collection",
          "id"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "deleted": {
            "type": "boolean"
          },
          "id": {
            "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
            "type": "string"
          }
        },
        "required": [
          "id",
          "deleted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Insert one validated record into a collection and return its primary key. ADR-0037: a value must match its declared type and the db.createCollection `datetime` grammar (rules 1-2) and stay inside the jsonValue bounds and depth cap (rule 3); a violation answers INVALID_ARGUMENT. `null` on an optional field is the same as omitting it, so results carry no explicit `null`; `null` on a required field does not (rule 4). An absent or `null` primary key is generated; an empty or non-string key is refused (rule 5).",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "collection": "entries",
            "record": {
              "body": "idea: bridge retry",
              "id": "9a1b"
            }
          },
          "result": {
            "created": true,
            "id": "9a1b"
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.insert",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "description": "Registry value bounds (ADR-0037 rule 3), on record values, patch values and every `where` value alike: a string is at most 262144 UTF-16 code units, an array at most 1024 items, an object at most 1024 properties whose keys are at most 256 characters, nesting at most 32 levels deep (a scalar is depth 0, `[1]` is depth 1, and a container is a level even when it is empty). Exceeding a bound answers INVALID_ARGUMENT. The stored form of a `json` value is its canonical JSON text: a number's text form is not preserved and precision beyond an IEEE-754 double is undefined, and a `prefix` or ordering clause on a `json` column compares that text, so a `json` number sorts as text.",
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "collection": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "record": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 64,
            "minProperties": 1,
            "propertyNames": {
              "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
              "type": "string"
            },
            "type": "object"
          }
        },
        "required": [
          "collection",
          "record"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "created": {
            "type": "boolean"
          },
          "id": {
            "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
            "type": "string"
          }
        },
        "required": [
          "id",
          "created"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Run a validated, parameterized selection with filters, ordering, limit and cursor pagination. ADR-0037: every `where` value carries the write bounds of rule 3, but a value whose type contradicts the declaration, or a `datetime` outside the rule 1 grammar, is never an error and never matches - zero rows (rules 1-2). `limit` is an integer 1..maxLimit and `null` answers INVALID_ARGUMENT (rule 6). `null` written to an optional field is absent; a `null` inside a `json` value is data and round-trips (rule 4).",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "collection": "entries",
            "limit": 20,
            "where": [
              {
                "field": "body",
                "op": "prefix",
                "value": "idea"
              }
            ]
          },
          "result": {
            "records": [
              {
                "body": "idea: bridge retry",
                "id": "9a1b"
              }
            ],
            "truncated": false
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.query",
      "idempotent": true,
      "input": {
        "$defs": {
          "jsonValue": {
            "description": "Registry value bounds (ADR-0037 rule 3), on record values, patch values and every `where` value alike: a string is at most 262144 UTF-16 code units, an array at most 1024 items, an object at most 1024 properties whose keys are at most 256 characters, nesting at most 32 levels deep (a scalar is depth 0, `[1]` is depth 1, and a container is a level even when it is empty). Exceeding a bound answers INVALID_ARGUMENT. The stored form of a `json` value is its canonical JSON text: a number's text form is not preserved and precision beyond an IEEE-754 double is undefined, and a `prefix` or ordering clause on a `json` column compares that text, so a `json` number sorts as text.",
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "collection": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "cursor": {
            "maxLength": 256,
            "type": "string"
          },
          "limit": {
            "maximum": 500,
            "minimum": 1,
            "type": "integer"
          },
          "orderBy": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "dir": {
                  "enum": [
                    "asc",
                    "desc"
                  ]
                },
                "field": {
                  "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                  "type": "string"
                }
              },
              "required": [
                "field"
              ],
              "type": "object"
            },
            "maxItems": 8,
            "minItems": 1,
            "type": "array"
          },
          "where": {
            "items": {
              "additionalProperties": false,
              "description": "ADR-0037 rule 2: `prefix` and the ordering clauses (`<`, `<=`, `>`, `>=`) compare the stored text, so they are legal on a `string`, `datetime` or `json` column and never match an `integer`, `number` or `boolean` column; on a `json` column the compare runs over the canonical JSON text, so a `json` number sorts as text.",
              "properties": {
                "field": {
                  "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                  "type": "string"
                },
                "op": {
                  "enum": [
                    "=",
                    "!=",
                    "<",
                    "<=",
                    ">",
                    ">=",
                    "in",
                    "prefix"
                  ]
                },
                "value": {
                  "$ref": "#/$defs/jsonValue"
                }
              },
              "required": [
                "field",
                "op",
                "value"
              ],
              "type": "object"
            },
            "maxItems": 32,
            "minItems": 1,
            "type": "array"
          }
        },
        "required": [
          "collection"
        ],
        "type": "object"
      },
      "interaction": "query",
      "limits": {
        "maxLimit": 500
      },
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "$defs": {
          "jsonValue": {
            "description": "Registry value bounds (ADR-0037 rule 3), on record values, patch values and every `where` value alike: a string is at most 262144 UTF-16 code units, an array at most 1024 items, an object at most 1024 properties whose keys are at most 256 characters, nesting at most 32 levels deep (a scalar is depth 0, `[1]` is depth 1, and a container is a level even when it is empty). Exceeding a bound answers INVALID_ARGUMENT. The stored form of a `json` value is its canonical JSON text: a number's text form is not preserved and precision beyond an IEEE-754 double is undefined, and a `prefix` or ordering clause on a `json` column compares that text, so a `json` number sorts as text.",
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "nextCursor": {
            "maxLength": 256,
            "type": "string"
          },
          "records": {
            "items": {
              "additionalProperties": {
                "$ref": "#/$defs/jsonValue"
              },
              "maxProperties": 64,
              "propertyNames": {
                "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                "type": "string"
              },
              "type": "object"
            },
            "maxItems": 500,
            "type": "array"
          },
          "truncated": {
            "type": "boolean"
          }
        },
        "required": [
          "records",
          "truncated"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Apply a batch of insert/update/delete operations atomically in one SQLite transaction. Every `record` and `patch` is validated as db.insert and db.update validate one - ADR-0037 rules 1-5: declared types, the `datetime` grammar with an explicit offset, the jsonValue bounds, `null` meaning absent on an optional field and INVALID_ARGUMENT on a required one, a generated key for an absent or `null` insert key, INVALID_ARGUMENT for an empty or non-string key, CONFLICT for a patch that moves the key.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "ops": [
              {
                "collection": "entries",
                "op": "insert",
                "record": {
                  "body": "a",
                  "id": "1"
                }
              },
              {
                "collection": "entries",
                "id": "0",
                "op": "delete"
              }
            ]
          },
          "result": {
            "applied": true,
            "count": 2
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.transaction",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "description": "Registry value bounds (ADR-0037 rule 3), on record values, patch values and every `where` value alike: a string is at most 262144 UTF-16 code units, an array at most 1024 items, an object at most 1024 properties whose keys are at most 256 characters, nesting at most 32 levels deep (a scalar is depth 0, `[1]` is depth 1, and a container is a level even when it is empty). Exceeding a bound answers INVALID_ARGUMENT. The stored form of a `json` value is its canonical JSON text: a number's text form is not preserved and precision beyond an IEEE-754 double is undefined, and a `prefix` or ordering clause on a `json` column compares that text, so a `json` number sorts as text.",
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "ops": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "collection": {
                  "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                  "type": "string"
                },
                "id": {
                  "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
                  "type": "string"
                },
                "op": {
                  "enum": [
                    "insert",
                    "update",
                    "delete"
                  ]
                },
                "patch": {
                  "additionalProperties": {
                    "$ref": "#/$defs/jsonValue"
                  },
                  "maxProperties": 64,
                  "minProperties": 1,
                  "propertyNames": {
                    "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                    "type": "string"
                  },
                  "type": "object"
                },
                "record": {
                  "additionalProperties": {
                    "$ref": "#/$defs/jsonValue"
                  },
                  "maxProperties": 64,
                  "minProperties": 1,
                  "propertyNames": {
                    "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
                    "type": "string"
                  },
                  "type": "object"
                }
              },
              "required": [
                "op",
                "collection"
              ],
              "type": "object"
            },
            "maxItems": 200,
            "minItems": 1,
            "type": "array"
          }
        },
        "required": [
          "ops"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxOps": 200
      },
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "applied": {
            "type": "boolean"
          },
          "count": {
            "maximum": 200,
            "minimum": 1,
            "type": "integer"
          }
        },
        "required": [
          "applied",
          "count"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Apply a partial patch to one record by primary key. The patch carries the db.insert value contract (ADR-0037 rules 1-4): declared types, the `datetime` grammar, the jsonValue bounds, `null` on an optional field removing the property and `null` on a required field answering INVALID_ARGUMENT. A patch naming the primary key with a non-string answers INVALID_ARGUMENT, with a different string answers CONFLICT, with its own value is a no-op (rule 5).",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "collection": "entries",
            "id": "9a1b",
            "patch": {
              "body": "idea: retry bridge"
            }
          },
          "result": {
            "id": "9a1b",
            "updated": true
          }
        }
      ],
      "grant": "storage.db",
      "id": "db.update",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "description": "Registry value bounds (ADR-0037 rule 3), on record values, patch values and every `where` value alike: a string is at most 262144 UTF-16 code units, an array at most 1024 items, an object at most 1024 properties whose keys are at most 256 characters, nesting at most 32 levels deep (a scalar is depth 0, `[1]` is depth 1, and a container is a level even when it is empty). Exceeding a bound answers INVALID_ARGUMENT. The stored form of a `json` value is its canonical JSON text: a number's text form is not preserved and precision beyond an IEEE-754 double is undefined, and a `prefix` or ordering clause on a `json` column compares that text, so a `json` number sorts as text.",
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "collection": {
            "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
            "type": "string"
          },
          "id": {
            "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
            "type": "string"
          },
          "patch": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 64,
            "minProperties": 1,
            "propertyNames": {
              "pattern": "^[a-z][A-Za-z0-9_]{0,63}$",
              "type": "string"
            },
            "type": "object"
          }
        },
        "required": [
          "collection",
          "id",
          "patch"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "db",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[A-Za-z0-9_.:-]{1,128}$",
            "type": "string"
          },
          "updated": {
            "type": "boolean"
          }
        },
        "required": [
          "id",
          "updated"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "List the capability targets and protocol versions this host advertises for the running app.",
      "errors": [
        "INVALID_ARGUMENT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "protocolVersion": 1,
            "runtimeVersion": "1.0.0",
            "sdkVersion": "1.0.0",
            "targets": [
              "watchos",
              "ios",
              "android",
              "preview"
            ]
          }
        }
      ],
      "grant": null,
      "id": "device.capabilities",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "device",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "protocolVersion": {
            "maximum": 65535,
            "minimum": 1,
            "type": "integer"
          },
          "runtimeVersion": {
            "maxLength": 32,
            "pattern": "^\\d+\\.\\d+\\.\\d+$",
            "type": "string"
          },
          "sdkVersion": {
            "maxLength": 32,
            "pattern": "^\\d+\\.\\d+\\.\\d+$",
            "type": "string"
          },
          "targets": {
            "items": {
              "enum": [
                "watchos",
                "ios",
                "android",
                "preview"
              ]
            },
            "maxItems": 4,
            "type": "array"
          }
        },
        "required": [
          "targets",
          "protocolVersion"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Report minimal non-identifying platform and device-class information for the active host.",
      "errors": [
        "INVALID_ARGUMENT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "locale": "en-US",
            "platform": "watchos",
            "runtimeVersion": "1.0.0",
            "screenClass": "compact",
            "sdkVersion": "1.0.0"
          }
        }
      ],
      "grant": null,
      "id": "device.info",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "device",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "locale": {
            "maxLength": 35,
            "pattern": "^[A-Za-z]{2,3}(-[A-Za-z0-9]{1,8})*$",
            "type": "string"
          },
          "platform": {
            "enum": [
              "watchos",
              "ios",
              "android",
              "preview"
            ]
          },
          "runtimeVersion": {
            "maxLength": 32,
            "pattern": "^\\d+\\.\\d+\\.\\d+$",
            "type": "string"
          },
          "screenClass": {
            "enum": [
              "compact",
              "regular"
            ]
          },
          "sdkVersion": {
            "maxLength": 32,
            "pattern": "^\\d+\\.\\d+\\.\\d+$",
            "type": "string"
          }
        },
        "required": [
          "platform",
          "screenClass",
          "runtimeVersion",
          "sdkVersion",
          "locale"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "List entries under one app-relative directory, defaulting to the sandbox root.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "dir": "notes"
          },
          "result": [
            {
              "kind": "file",
              "path": "notes/2026-02.txt",
              "sizeBytes": 20
            }
          ]
        }
      ],
      "grant": "storage.files",
      "id": "files.list",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "dir": {
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^$|^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,254}$",
            "type": "string"
          },
          "limit": {
            "maximum": 2e3,
            "minimum": 1,
            "type": "integer"
          }
        },
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "files",
      "offline": "works",
      "output": {
        "items": {
          "additionalProperties": false,
          "properties": {
            "kind": {
              "enum": [
                "file",
                "dir"
              ]
            },
            "modifiedAt": {
              "description": "UTC RFC 3339 timestamp.",
              "maxLength": 40,
              "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
              "type": "string"
            },
            "path": {
              "description": "App-relative path; absolute paths and '..' are rejected.",
              "maxLength": 256,
              "not": {
                "pattern": "\\.\\."
              },
              "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
              "type": "string"
            },
            "sizeBytes": {
              "minimum": 0,
              "type": "integer"
            }
          },
          "required": [
            "path",
            "kind"
          ],
          "type": "object"
        },
        "maxItems": 2e3,
        "type": "array"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Read one app-relative file as UTF-8 text or base64.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "path": "notes/2026-02.txt"
          },
          "result": {
            "data": "idea: retry bridge\n",
            "encoding": "utf8",
            "path": "notes/2026-02.txt",
            "sizeBytes": 20
          }
        }
      ],
      "grant": "storage.files",
      "id": "files.read",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "encoding": {
            "enum": [
              "utf8",
              "base64"
            ]
          },
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          }
        },
        "required": [
          "path"
        ],
        "type": "object"
      },
      "interaction": "query",
      "limits": {
        "maxFileBytes": 1048576
      },
      "location": "device",
      "namespace": "files",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "data": {
            "maxLength": 14e5,
            "type": "string"
          },
          "encoding": {
            "enum": [
              "utf8",
              "base64"
            ]
          },
          "modifiedAt": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          },
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          },
          "sizeBytes": {
            "minimum": 0,
            "type": "integer"
          }
        },
        "required": [
          "path",
          "encoding",
          "data",
          "sizeBytes"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Delete one app-relative file; removing an absent file succeeds. Removing a directory path fails with NOT_FOUND.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "path": "notes/2026-02.txt"
          },
          "result": {
            "deleted": true,
            "path": "notes/2026-02.txt"
          }
        }
      ],
      "grant": "storage.files",
      "id": "files.remove",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          }
        },
        "required": [
          "path"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "files",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "deleted": {
            "type": "boolean"
          },
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          }
        },
        "required": [
          "path",
          "deleted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Write or replace one app-relative file atomically from UTF-8 text or base64 data.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "data": "idea: retry bridge\n",
            "path": "notes/2026-02.txt"
          },
          "result": {
            "created": true,
            "path": "notes/2026-02.txt",
            "sizeBytes": 20
          }
        }
      ],
      "grant": "storage.files",
      "id": "files.write",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "data": {
            "maxLength": 14e5,
            "type": "string"
          },
          "encoding": {
            "enum": [
              "utf8",
              "base64"
            ]
          },
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          }
        },
        "required": [
          "path",
          "data"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxAppBytes": 20971520,
        "maxFileBytes": 1048576
      },
      "location": "device",
      "namespace": "files",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "created": {
            "type": "boolean"
          },
          "path": {
            "description": "App-relative path; absolute paths and '..' are rejected.",
            "maxLength": 256,
            "not": {
              "pattern": "\\.\\."
            },
            "pattern": "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$",
            "type": "string"
          },
          "sizeBytes": {
            "minimum": 0,
            "type": "integer"
          }
        },
        "required": [
          "path",
          "sizeBytes"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Play one bounded haptic pattern; preview hosts return a simulated acknowledgement.",
      "errors": [
        "INVALID_ARGUMENT",
        "UNAVAILABLE",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "pattern": "success"
          },
          "result": {
            "played": true
          }
        }
      ],
      "grant": null,
      "id": "haptics.play",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "pattern": {
            "enum": [
              "success",
              "failure",
              "warning",
              "click",
              "start",
              "stop"
            ]
          }
        },
        "required": [
          "pattern"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxPerSecond": 5
      },
      "location": "device",
      "namespace": "haptics",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "played": {
            "type": "boolean"
          },
          "simulated": {
            "type": "boolean"
          }
        },
        "required": [
          "played"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Request cancellation of a queued or running job owned by this app.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001"
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001",
            "state": "cancelled"
          }
        }
      ],
      "grant": "jobs.submit",
      "id": "jobs.cancel",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          }
        },
        "required": [
          "id"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "server",
      "namespace": "jobs",
      "offline": "unavailable",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "state": {
            "enum": [
              "queued",
              "queued_local",
              "running",
              "succeeded",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "required": [
          "id",
          "state"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "Fetch one job's state, attempt count and result metadata by id.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001"
          },
          "result": {
            "attempts": 1,
            "createdAt": "2026-02-03T07:00:00Z",
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001",
            "state": "succeeded",
            "type": "entries.summarize",
            "updatedAt": "2026-02-03T07:00:12Z"
          }
        }
      ],
      "grant": "jobs.submit",
      "id": "jobs.get",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          }
        },
        "required": [
          "id"
        ],
        "type": "object"
      },
      "interaction": "query",
      "location": "server",
      "namespace": "jobs",
      "offline": "unavailable",
      "output": {
        "additionalProperties": false,
        "properties": {
          "attempts": {
            "minimum": 0,
            "type": "integer"
          },
          "createdAt": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          },
          "error": {
            "maxLength": 2048,
            "type": "string"
          },
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "nextAttemptAt": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          },
          "state": {
            "enum": [
              "queued",
              "queued_local",
              "running",
              "succeeded",
              "failed",
              "cancelled",
              "blocked"
            ]
          },
          "type": {
            "maxLength": 64,
            "pattern": "^[a-z][a-z0-9_.:-]{0,63}$",
            "type": "string"
          },
          "updatedAt": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          }
        },
        "required": [
          "id",
          "type",
          "state",
          "attempts",
          "createdAt",
          "updatedAt"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "List this app's jobs, optionally filtered by state, newest first with a cursor.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "limit": 10,
            "state": "running"
          },
          "result": {
            "jobs": []
          }
        }
      ],
      "grant": "jobs.submit",
      "id": "jobs.list",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "cursor": {
            "maxLength": 256,
            "type": "string"
          },
          "limit": {
            "maximum": 200,
            "minimum": 1,
            "type": "integer"
          },
          "state": {
            "enum": [
              "queued",
              "queued_local",
              "running",
              "succeeded",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "type": "object"
      },
      "interaction": "query",
      "location": "server",
      "namespace": "jobs",
      "offline": "unavailable",
      "output": {
        "additionalProperties": false,
        "properties": {
          "jobs": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "attempts": {
                  "minimum": 0,
                  "type": "integer"
                },
                "createdAt": {
                  "description": "UTC RFC 3339 timestamp.",
                  "maxLength": 40,
                  "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
                  "type": "string"
                },
                "error": {
                  "maxLength": 2048,
                  "type": "string"
                },
                "id": {
                  "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
                  "type": "string"
                },
                "nextAttemptAt": {
                  "description": "UTC RFC 3339 timestamp.",
                  "maxLength": 40,
                  "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
                  "type": "string"
                },
                "state": {
                  "enum": [
                    "queued",
                    "queued_local",
                    "running",
                    "succeeded",
                    "failed",
                    "cancelled",
                    "blocked"
                  ]
                },
                "type": {
                  "maxLength": 64,
                  "pattern": "^[a-z][a-z0-9_.:-]{0,63}$",
                  "type": "string"
                },
                "updatedAt": {
                  "description": "UTC RFC 3339 timestamp.",
                  "maxLength": 40,
                  "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
                  "type": "string"
                }
              },
              "required": [
                "id",
                "type",
                "state",
                "attempts",
                "createdAt",
                "updatedAt"
              ],
              "type": "object"
            },
            "maxItems": 200,
            "type": "array"
          },
          "nextCursor": {
            "maxLength": 256,
            "type": "string"
          }
        },
        "required": [
          "jobs"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "Submit a job of a declared type with an idempotency key so retries never duplicate work.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "QUOTA",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "idempotencyKey": "idem-0002",
            "input": {
              "day": "2026-02-03"
            },
            "type": "entries.summarize"
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001",
            "state": "queued"
          }
        }
      ],
      "grant": "jobs.submit",
      "id": "jobs.submit",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "idempotencyKey": {
            "maxLength": 64,
            "pattern": "^[A-Za-z0-9_-]{8,64}$",
            "type": "string"
          },
          "input": {
            "$ref": "#/$defs/jsonValue"
          },
          "type": {
            "maxLength": 64,
            "pattern": "^[a-z][a-z0-9_.:-]{0,63}$",
            "type": "string"
          }
        },
        "required": [
          "type",
          "input",
          "idempotencyKey"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxInputBytes": 262144,
        "maxPerHour": 200
      },
      "location": "server",
      "namespace": "jobs",
      "offline": "queued",
      "output": {
        "additionalProperties": false,
        "properties": {
          "duplicate": {
            "type": "boolean"
          },
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "state": {
            "enum": [
              "queued",
              "queued_local",
              "running",
              "succeeded",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "required": [
          "id",
          "state"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    },
    {
      "description": "Append a debug-level message and optional structured data to this app's log ring.",
      "errors": [
        "INVALID_ARGUMENT",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "message": "app started"
          },
          "result": {
            "accepted": true
          }
        }
      ],
      "grant": null,
      "id": "log.debug",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "data": {
            "$ref": "#/$defs/jsonValue"
          },
          "message": {
            "maxLength": 4096,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "message"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxDataBytes": 8192,
        "maxMessageBytes": 4096,
        "maxPerMinute": 120
      },
      "location": "device",
      "namespace": "log",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "accepted": {
            "type": "boolean"
          }
        },
        "required": [
          "accepted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Append an error-level message and optional structured data to this app's log ring.",
      "errors": [
        "INVALID_ARGUMENT",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "message": "app started"
          },
          "result": {
            "accepted": true
          }
        }
      ],
      "grant": null,
      "id": "log.error",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "data": {
            "$ref": "#/$defs/jsonValue"
          },
          "message": {
            "maxLength": 4096,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "message"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxDataBytes": 8192,
        "maxMessageBytes": 4096,
        "maxPerMinute": 120
      },
      "location": "device",
      "namespace": "log",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "accepted": {
            "type": "boolean"
          }
        },
        "required": [
          "accepted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Append an info-level message and optional structured data to this app's log ring.",
      "errors": [
        "INVALID_ARGUMENT",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "message": "app started"
          },
          "result": {
            "accepted": true
          }
        }
      ],
      "grant": null,
      "id": "log.info",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "data": {
            "$ref": "#/$defs/jsonValue"
          },
          "message": {
            "maxLength": 4096,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "message"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxDataBytes": 8192,
        "maxMessageBytes": 4096,
        "maxPerMinute": 120
      },
      "location": "device",
      "namespace": "log",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "accepted": {
            "type": "boolean"
          }
        },
        "required": [
          "accepted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Append a warning-level message and optional structured data to this app's log ring.",
      "errors": [
        "INVALID_ARGUMENT",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "message": "app started"
          },
          "result": {
            "accepted": true
          }
        }
      ],
      "grant": null,
      "id": "log.warn",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "data": {
            "$ref": "#/$defs/jsonValue"
          },
          "message": {
            "maxLength": 4096,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "message"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxDataBytes": 8192,
        "maxMessageBytes": 4096,
        "maxPerMinute": 120
      },
      "location": "device",
      "namespace": "log",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "accepted": {
            "type": "boolean"
          }
        },
        "required": [
          "accepted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Hand off to another installed app through the launcher (requires the launcher grant).",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "UNAVAILABLE",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "appId": "com.example.idea-inbox",
            "screen": "compose"
          },
          "result": {
            "opened": true
          }
        }
      ],
      "grant": "launcher",
      "id": "navigation.openApp",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "appId": {
            "maxLength": 128,
            "pattern": "^[a-z0-9]+(\\.[a-z0-9-]+)+$",
            "type": "string"
          },
          "params": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 64,
            "propertyNames": {
              "maxLength": 64,
              "type": "string"
            },
            "type": "object"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "appId"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "navigation",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "opened": {
            "type": "boolean"
          }
        },
        "required": [
          "opened"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Pop the top screen of this app's navigation stack.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "canPop": true,
            "screen": "inbox"
          }
        }
      ],
      "grant": null,
      "id": "navigation.pop",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "navigation",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "canPop": {
            "type": "boolean"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "canPop"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Push one declared screen of this app onto the navigation stack.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "UNAVAILABLE",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "params": {
              "entryId": "3f2a"
            },
            "screen": "detail"
          },
          "result": {
            "depth": 2,
            "screen": "detail"
          }
        }
      ],
      "grant": null,
      "id": "navigation.push",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "params": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 64,
            "propertyNames": {
              "maxLength": 64,
              "type": "string"
            },
            "type": "object"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "screen"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "navigation",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "depth": {
            "maximum": 16,
            "minimum": 1,
            "type": "integer"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "screen",
          "depth"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Replace the top screen of this app's navigation stack with another declared screen.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "UNAVAILABLE",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "screen": "done"
          },
          "result": {
            "depth": 1,
            "screen": "done"
          }
        }
      ],
      "grant": null,
      "id": "navigation.replace",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "params": {
            "additionalProperties": {
              "$ref": "#/$defs/jsonValue"
            },
            "maxProperties": 64,
            "propertyNames": {
              "maxLength": 64,
              "type": "string"
            },
            "type": "object"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "screen"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "navigation",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "depth": {
            "maximum": 16,
            "minimum": 1,
            "type": "integer"
          },
          "screen": {
            "maxLength": 128,
            "pattern": "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$",
            "type": "string"
          }
        },
        "required": [
          "screen",
          "depth"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "consent": "os-notifications",
      "description": "Ask the operating system for notification permission and report the resulting state.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "CANCELLED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "status": "granted"
          }
        }
      ],
      "grant": "notifications",
      "id": "notifications.permission",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {},
        "type": "object"
      },
      "interaction": "user-initiated",
      "location": "device",
      "namespace": "notifications",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "status": {
            "enum": [
              "granted",
              "denied",
              "prompt",
              "unavailable"
            ]
          }
        },
        "required": [
          "status"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 13e4,
      "version": 1
    },
    {
      "consent": "os-notifications",
      "description": "Request one local notification now or at a future time after OS permission is granted.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "at": "2026-02-03T18:00:00Z",
            "body": "1 entry needs a decision",
            "title": "Idea inbox"
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000003",
            "scheduledAt": "2026-02-03T18:00:00Z"
          }
        }
      ],
      "grant": "notifications",
      "id": "notifications.request",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "at": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          },
          "body": {
            "maxLength": 1024,
            "minLength": 1,
            "type": "string"
          },
          "title": {
            "maxLength": 192,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "title",
          "body"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxBodyBytes": 1024,
        "maxPerHour": 10,
        "maxTitleBytes": 192
      },
      "location": "device",
      "namespace": "notifications",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "scheduledAt": {
            "description": "UTC RFC 3339 timestamp.",
            "maxLength": 40,
            "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
            "type": "string"
          }
        },
        "required": [
          "id",
          "scheduledAt"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Cancel an unsent outbox item; delivered items cannot be recalled.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002"
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002",
            "status": "cancelled"
          }
        }
      ],
      "grant": "outbox",
      "id": "outbox.cancel",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          }
        },
        "required": [
          "id"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "outbox",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "status": {
            "enum": [
              "queued_local",
              "queued",
              "sending",
              "delivered",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "required": [
          "id",
          "status"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Persist an operation and payload in the local outbox before returning, replaying it online.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "idempotencyKey": "idem-0003",
            "operation": "backend.request",
            "payload": {
              "path": "/v1/entries"
            }
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002",
            "status": "queued_local"
          }
        }
      ],
      "grant": "outbox",
      "id": "outbox.enqueue",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "idempotencyKey": {
            "maxLength": 64,
            "pattern": "^[A-Za-z0-9_-]{8,64}$",
            "type": "string"
          },
          "operation": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-zA-Z][a-zA-Z]*){1,2}$",
            "type": "string"
          },
          "payload": {
            "$ref": "#/$defs/jsonValue"
          },
          "target": {
            "maxLength": 128,
            "type": "string"
          }
        },
        "required": [
          "operation",
          "payload",
          "idempotencyKey"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxItems": 512,
        "maxPayloadBytes": 262144
      },
      "location": "device",
      "namespace": "outbox",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "status": {
            "enum": [
              "queued_local",
              "queued",
              "sending",
              "delivered",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "required": [
          "id",
          "status"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Retry one outbox item now without rewriting its captured payload.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "CONFLICT",
        "DENIED",
        "OFFLINE",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002"
          },
          "result": {
            "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002",
            "status": "sending"
          }
        }
      ],
      "grant": "outbox",
      "id": "outbox.retry",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          }
        },
        "required": [
          "id"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "outbox",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          },
          "status": {
            "enum": [
              "queued_local",
              "queued",
              "sending",
              "delivered",
              "failed",
              "cancelled",
              "blocked"
            ]
          }
        },
        "required": [
          "id",
          "status"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Report outbox items, all or one, with attempts and next retry time.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {},
          "result": {
            "items": [
              {
                "attempts": 0,
                "capturedAt": "2026-02-03T07:10:00Z",
                "id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000002",
                "operation": "backend.request",
                "status": "queued_local"
              }
            ],
            "pending": 1
          }
        }
      ],
      "grant": "outbox",
      "id": "outbox.status",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "id": {
            "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            "type": "string"
          }
        },
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "outbox",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "items": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "attempts": {
                  "minimum": 0,
                  "type": "integer"
                },
                "capturedAt": {
                  "description": "UTC RFC 3339 timestamp.",
                  "maxLength": 40,
                  "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
                  "type": "string"
                },
                "error": {
                  "maxLength": 2048,
                  "type": "string"
                },
                "id": {
                  "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
                  "type": "string"
                },
                "nextAttemptAt": {
                  "description": "UTC RFC 3339 timestamp.",
                  "maxLength": 40,
                  "pattern": "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,6})?Z$",
                  "type": "string"
                },
                "operation": {
                  "maxLength": 64,
                  "pattern": "^[a-z][a-zA-Z]*(\\.[a-zA-Z][a-zA-Z]*){0,2}$",
                  "type": "string"
                },
                "status": {
                  "enum": [
                    "queued_local",
                    "queued",
                    "sending",
                    "delivered",
                    "failed",
                    "cancelled",
                    "blocked"
                  ]
                },
                "target": {
                  "maxLength": 128,
                  "type": "string"
                }
              },
              "required": [
                "id",
                "operation",
                "status",
                "attempts",
                "capturedAt"
              ],
              "type": "object"
            },
            "maxItems": 512,
            "type": "array"
          },
          "pending": {
            "minimum": 0,
            "type": "integer"
          }
        },
        "required": [
          "items",
          "pending"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Prompt the user or operating system for one capability; requests for permissions itself are denied.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "UNAVAILABLE",
        "CANCELLED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "capability": "voice"
          },
          "result": {
            "capability": "voice",
            "state": "granted"
          }
        }
      ],
      "grant": null,
      "id": "permissions.request",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "capability": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          }
        },
        "required": [
          "capability"
        ],
        "type": "object"
      },
      "interaction": "user-initiated",
      "location": "device",
      "namespace": "permissions",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "capability": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          },
          "state": {
            "enum": [
              "granted",
              "denied",
              "prompt",
              "unavailable"
            ]
          }
        },
        "required": [
          "capability",
          "state"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 13e4,
      "version": 1
    },
    {
      "description": "Report the OS/user approval state for one capability without prompting.",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "capability": "voice"
          },
          "result": {
            "capability": "voice",
            "state": "prompt"
          }
        }
      ],
      "grant": null,
      "id": "permissions.status",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "capability": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          }
        },
        "required": [
          "capability"
        ],
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "permissions",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "capability": {
            "maxLength": 64,
            "pattern": "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$",
            "type": "string"
          },
          "state": {
            "enum": [
              "granted",
              "denied",
              "prompt",
              "unavailable"
            ]
          }
        },
        "required": [
          "capability",
          "state"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Remove one app-scoped key; deleting an absent key succeeds.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "key": "entries:v1"
          },
          "result": {
            "deleted": true
          }
        }
      ],
      "grant": "storage.local",
      "id": "storage.delete",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "key": {
            "pattern": "^[A-Za-z0-9_.:-]{1,256}$",
            "type": "string"
          }
        },
        "required": [
          "key"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "location": "device",
      "namespace": "storage",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "deleted": {
            "type": "boolean"
          }
        },
        "required": [
          "deleted"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Read one app-scoped value by key, reporting absence rather than erroring.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "key": "entries:v1"
          },
          "result": {
            "found": true,
            "value": {
              "count": 3
            }
          }
        }
      ],
      "grant": "storage.local",
      "id": "storage.get",
      "idempotent": true,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "key": {
            "pattern": "^[A-Za-z0-9_.:-]{1,256}$",
            "type": "string"
          }
        },
        "required": [
          "key"
        ],
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "storage",
      "offline": "works",
      "output": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "found": {
            "type": "boolean"
          },
          "value": {
            "$ref": "#/$defs/jsonValue"
          }
        },
        "required": [
          "found"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "List app-scoped keys, optionally filtered by prefix, in ascending order with a cursor.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "prefix": "entries"
          },
          "result": {
            "keys": [
              "entries:v1"
            ],
            "truncated": false
          }
        }
      ],
      "grant": "storage.local",
      "id": "storage.keys",
      "idempotent": true,
      "input": {
        "additionalProperties": false,
        "properties": {
          "cursor": {
            "maxLength": 256,
            "type": "string"
          },
          "limit": {
            "maximum": 1e3,
            "minimum": 1,
            "type": "integer"
          },
          "prefix": {
            "maxLength": 256,
            "pattern": "^[A-Za-z0-9_.:-]{0,256}$",
            "type": "string"
          }
        },
        "type": "object"
      },
      "interaction": "query",
      "location": "device",
      "namespace": "storage",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "cursor": {
            "maxLength": 256,
            "type": "string"
          },
          "keys": {
            "items": {
              "pattern": "^[A-Za-z0-9_.:-]{1,256}$",
              "type": "string"
            },
            "maxItems": 1e3,
            "type": "array"
          },
          "truncated": {
            "type": "boolean"
          }
        },
        "required": [
          "keys",
          "truncated"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 5e3,
      "version": 1
    },
    {
      "description": "Store one JSON value under an app-scoped key, overwriting any previous value.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "key": "entries:v1",
            "value": {
              "count": 3
            }
          },
          "result": {
            "applied": true,
            "sizeBytes": 14
          }
        }
      ],
      "grant": "storage.local",
      "id": "storage.set",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "key": {
            "pattern": "^[A-Za-z0-9_.:-]{1,256}$",
            "type": "string"
          },
          "value": {
            "$ref": "#/$defs/jsonValue"
          }
        },
        "required": [
          "key",
          "value"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxValueBytes": 262144
      },
      "location": "device",
      "namespace": "storage",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "applied": {
            "type": "boolean"
          },
          "sizeBytes": {
            "minimum": 0,
            "type": "integer"
          }
        },
        "required": [
          "applied"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Apply a batch of set/delete operations atomically, all committing or none.",
      "errors": [
        "INVALID_ARGUMENT",
        "CONFLICT",
        "DENIED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "ops": [
              {
                "key": "a:1",
                "op": "set",
                "value": 1
              },
              {
                "key": "a:0",
                "op": "delete"
              }
            ]
          },
          "result": {
            "applied": true,
            "count": 2
          }
        }
      ],
      "grant": "storage.local",
      "id": "storage.transaction",
      "idempotent": false,
      "input": {
        "$defs": {
          "jsonValue": {
            "oneOf": [
              {
                "type": "null"
              },
              {
                "type": "boolean"
              },
              {
                "type": "number"
              },
              {
                "maxLength": 262144,
                "type": "string"
              },
              {
                "items": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxItems": 1024,
                "type": "array"
              },
              {
                "additionalProperties": {
                  "$ref": "#/$defs/jsonValue"
                },
                "maxProperties": 1024,
                "propertyNames": {
                  "maxLength": 256,
                  "type": "string"
                },
                "type": "object"
              }
            ]
          }
        },
        "additionalProperties": false,
        "properties": {
          "ops": {
            "items": {
              "additionalProperties": false,
              "properties": {
                "key": {
                  "pattern": "^[A-Za-z0-9_.:-]{1,256}$",
                  "type": "string"
                },
                "op": {
                  "enum": [
                    "set",
                    "delete"
                  ]
                },
                "value": {
                  "$ref": "#/$defs/jsonValue"
                }
              },
              "required": [
                "op",
                "key"
              ],
              "type": "object"
            },
            "maxItems": 100,
            "minItems": 1,
            "type": "array"
          }
        },
        "required": [
          "ops"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxOps": 100,
        "maxValueBytes": 262144
      },
      "location": "device",
      "namespace": "storage",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "applied": {
            "type": "boolean"
          },
          "count": {
            "maximum": 100,
            "minimum": 1,
            "type": "integer"
          }
        },
        "required": [
          "applied",
          "count"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "description": "Show a short app-local alert with up to three buttons and resolve with the chosen index.",
      "errors": [
        "INVALID_ARGUMENT",
        "UNAVAILABLE",
        "CANCELLED",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "buttons": [
              "Cancel",
              "Delete"
            ],
            "title": "Delete entry?"
          },
          "result": {
            "dismissed": false,
            "index": 1,
            "label": "Delete"
          }
        }
      ],
      "grant": null,
      "id": "ui.alert",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "buttons": {
            "items": {
              "maxLength": 64,
              "minLength": 1,
              "type": "string"
            },
            "maxItems": 3,
            "minItems": 1,
            "type": "array"
          },
          "message": {
            "maxLength": 4096,
            "type": "string"
          },
          "title": {
            "maxLength": 256,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "title"
        ],
        "type": "object"
      },
      "interaction": "user-initiated",
      "location": "device",
      "namespace": "ui",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "dismissed": {
            "type": "boolean"
          },
          "index": {
            "maximum": 2,
            "minimum": -1,
            "type": "integer"
          },
          "label": {
            "maxLength": 64,
            "type": "string"
          }
        },
        "required": [
          "index",
          "dismissed"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 13e4,
      "version": 1
    },
    {
      "description": "Show a brief non-blocking app-local toast describing an outcome.",
      "errors": [
        "INVALID_ARGUMENT",
        "UNAVAILABLE",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "kind": "success",
            "message": "Saved"
          },
          "result": {
            "shown": true
          }
        }
      ],
      "grant": null,
      "id": "ui.toast",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "kind": {
            "enum": [
              "info",
              "success",
              "warning",
              "failure"
            ]
          },
          "message": {
            "maxLength": 512,
            "minLength": 1,
            "type": "string"
          }
        },
        "required": [
          "message"
        ],
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxMessageBytes": 512,
        "maxPerMinute": 12
      },
      "location": "device",
      "namespace": "ui",
      "offline": "works",
      "output": {
        "additionalProperties": false,
        "properties": {
          "shown": {
            "type": "boolean"
          },
          "simulated": {
            "type": "boolean"
          }
        },
        "required": [
          "shown"
        ],
        "type": "object"
      },
      "sensitive": false,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 1e4,
      "version": 1
    },
    {
      "consent": "os-microphone",
      "description": "Present the platform dictation UI and return the transcript, typed fallback, or a cancellation.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "CANCELLED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "mode": "short",
            "prompt": "One idea"
          },
          "result": {
            "cancelled": false,
            "source": "native",
            "text": "retry the bridge on timeout"
          }
        }
      ],
      "grant": "voice",
      "id": "voice.dictate",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "maxSeconds": {
            "maximum": 120,
            "minimum": 1,
            "type": "integer"
          },
          "mode": {
            "enum": [
              "capture",
              "short"
            ]
          },
          "prompt": {
            "maxLength": 256,
            "minLength": 1,
            "type": "string"
          }
        },
        "type": "object"
      },
      "interaction": "user-initiated",
      "limits": {
        "maxSeconds": 120,
        "maxTextChars": 32768
      },
      "location": "device",
      "namespace": "voice",
      "offline": "platform-dependent",
      "output": {
        "additionalProperties": false,
        "properties": {
          "cancelled": {
            "type": "boolean"
          },
          "source": {
            "enum": [
              "native",
              "remote",
              "typed"
            ]
          },
          "text": {
            "maxLength": 32768,
            "type": "string"
          }
        },
        "required": [
          "cancelled",
          "source"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 13e4,
      "version": 1
    },
    {
      "consent": "os-microphone",
      "description": "Capture microphone audio to an app-owned opaque handle for later server transcription.",
      "errors": [
        "INVALID_ARGUMENT",
        "DENIED",
        "UNAVAILABLE",
        "CANCELLED",
        "QUOTA",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "maxSeconds": 30
          },
          "result": {
            "bytes": 67432,
            "cancelled": false,
            "durationMs": 4210,
            "handle": "rec_7f3a91c4"
          }
        }
      ],
      "grant": "voice",
      "id": "voice.record",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "maxSeconds": {
            "maximum": 120,
            "minimum": 1,
            "type": "integer"
          }
        },
        "type": "object"
      },
      "interaction": "user-initiated",
      "limits": {
        "maxBytes": 10485760,
        "maxSeconds": 120
      },
      "location": "device",
      "namespace": "voice",
      "offline": "platform-dependent",
      "output": {
        "additionalProperties": false,
        "properties": {
          "bytes": {
            "maximum": 10485760,
            "minimum": 0,
            "type": "integer"
          },
          "cancelled": {
            "type": "boolean"
          },
          "durationMs": {
            "maximum": 12e4,
            "minimum": 0,
            "type": "integer"
          },
          "handle": {
            "pattern": "^[A-Za-z0-9_-]{8,64}$",
            "type": "string"
          }
        },
        "required": [
          "cancelled"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 13e4,
      "version": 1
    },
    {
      "consent": "ai-provider",
      "description": "Transcribe a recorded handle on the server via a configured STT adapter; requires a live server connection (unavailable offline).",
      "errors": [
        "INVALID_ARGUMENT",
        "NOT_FOUND",
        "DENIED",
        "UNAVAILABLE",
        "OFFLINE",
        "QUOTA",
        "TIMEOUT",
        "INTERNAL"
      ],
      "examples": [
        {
          "args": {
            "handle": "rec_7f3a91c4"
          },
          "result": {
            "language": "en",
            "text": "retry the bridge on timeout"
          }
        }
      ],
      "grant": "voice",
      "id": "voice.transcribe",
      "idempotent": false,
      "input": {
        "additionalProperties": false,
        "properties": {
          "handle": {
            "pattern": "^[A-Za-z0-9_-]{8,64}$",
            "type": "string"
          },
          "provider": {
            "pattern": "^[a-z][a-z0-9-]{0,63}$",
            "type": "string"
          }
        },
        "type": "object"
      },
      "interaction": "mutation",
      "limits": {
        "maxAudioBytes": 10485760,
        "maxTextChars": 262144
      },
      "location": "server",
      "namespace": "voice",
      "offline": "unavailable",
      "output": {
        "additionalProperties": false,
        "properties": {
          "durationMs": {
            "minimum": 0,
            "type": "integer"
          },
          "language": {
            "maxLength": 35,
            "type": "string"
          },
          "text": {
            "maxLength": 262144,
            "type": "string"
          }
        },
        "required": [
          "text"
        ],
        "type": "object"
      },
      "sensitive": true,
      "targets": [
        "watchos",
        "ios",
        "android",
        "preview"
      ],
      "timeoutMs": 3e4,
      "version": 1
    }
  ];

  // node_modules/.pnpm/@smush+sdk@file+vendor+smush-sdk+sdk-0.1.0.tgz/node_modules/@smush/sdk/dist/args.js
  var PATH_ARGS = /* @__PURE__ */ new Set(["path", "dir", "from", "to"]);
  function invalid(message, details) {
    return new SmushError("INVALID_ARGUMENT", message, false, details);
  }
  function checkPaths(method, args) {
    if (!method.startsWith("files."))
      return;
    for (const name of Object.keys(args)) {
      if (!PATH_ARGS.has(name))
        continue;
      const value = args[name];
      if (typeof value !== "string" || value === "")
        continue;
      if (value.startsWith("/") || value.startsWith("~") || /^[A-Za-z]:[\\/]/.test(value)) {
        throw invalid(`${method}: ${name} must be an app-relative path, not absolute: ${value}`);
      }
      if (value.split(/[\\/]/).includes("..")) {
        throw invalid(`${method}: ${name} must not contain '..' path segments: ${value}`);
      }
    }
  }
  function validateArgs(method, schema, args) {
    if (args !== void 0 && (typeof args !== "object" || args === null || Array.isArray(args))) {
      throw invalid(`${method}: args must be a plain object`);
    }
    const value = args ?? {};
    checkPaths(method, value);
    if (schema) {
      const errors = validateWithSchema(value, schema, schema, {}, "$");
      if (errors.length > 0) {
        throw invalid(`${method}: ${errors.map((e) => `${e.path}: ${e.message}`).join("; ")}`, { errors: errors.slice(0, 8) });
      }
    }
    return JSON.parse(JSON.stringify(value));
  }

  // node_modules/.pnpm/@smush+sdk@file+vendor+smush-sdk+sdk-0.1.0.tgz/node_modules/@smush/sdk/dist/invoke.js
  var index = new Map(capabilityRegistry.map((row) => [row.id, row]));
  function capability(id) {
    const row = index.get(id);
    if (row === void 0) {
      throw new SmushError("INCOMPATIBLE", `unknown capability ${id}: not in the generated registry`, false);
    }
    return row;
  }
  async function invoke(method, args) {
    const row = capability(method);
    const wire = validateArgs(row.id, row.input, args);
    return await call(row.id, wire, { version: row.version, timeoutMs: row.timeoutMs });
  }

  // node_modules/.pnpm/@smush+sdk@file+vendor+smush-sdk+sdk-0.1.0.tgz/node_modules/@smush/sdk/dist/namespaces/storage.js
  async function get(key) {
    const result = await invoke("storage.get", { key });
    return result.found ? result.value : void 0;
  }
  function set(key, value) {
    return invoke("storage.set", { key, value });
  }
  function remove(key) {
    return invoke("storage.delete", { key });
  }
  async function keys(prefix, limit) {
    const args = {};
    if (prefix !== void 0)
      args.prefix = prefix;
    if (limit !== void 0)
      args.limit = limit;
    return invoke("storage.keys", args);
  }
  function transaction(ops) {
    return invoke("storage.transaction", { ops: ops.map((op) => ({ ...op })) });
  }
  var storage = { get, set, delete: remove, remove, keys, transaction };

  // src/main.ts
  async function main() {
    let count = await storage.get("count") ?? 0;
    const root = ui.createRoot();
    async function increment() {
      const next = count + 1;
      await storage.set("count", next);
      count = next;
      render();
    }
    function render() {
      root.render(node("Screen", { title: "Counter" }, [
        node("VStack", { spacing: 12, alignment: "center" }, [
          node("Text", { text: String(count), key: "count", testId: "count", style: { fontSize: "largeTitle" } }),
          node("Button", { label: "Increment", onPress: increment, key: "increment", testId: "increment" })
        ])
      ]));
    }
    render();
  }

  // __smush_entry.ts
  globalThis.__smushApp = { kind: "script", default: main };
  installGuest();
})();
