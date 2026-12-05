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
  var MAX_MESSAGE_BYTES = 1024 * 1024;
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
    const seed2 = hostGlobals()?.instanceId;
    const raw = typeof seed2 === "string" && seed2 !== "" ? `i${seed2}` : `i${instanceCounter += 1}`;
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
  var down = false;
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
  function childId(parentId, key, index) {
    const segment = typeof key === "string" && key !== "" ? `k:${sanitize(key)}` : String(index);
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
      vnode.children.forEach((child, index) => {
        const wireChild = this.convert(child, uniqueId(childId(id, child.props.key, index), walk.used), depth + 1, walk);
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

  // src/a2ui.ts
  var A2UI_VERSION = "1.0";
  var ROOT_ID2 = "root";
  var MAX_DEPTH2 = 16;
  var MAX_NODES2 = 500;
  var MAX_STRING_BYTES = 4096;
  var SUPPORTED_COMPONENTS = ["Text", "Column", "Row", "Card", "List", "Divider", "TextField", "Button"];
  var FORBIDDEN_KEYS = [
    /^on[a-z]/i,
    // onClick, onSubmit, onload, …
    /^(script\w*|html\w*|innerhtml|outerhtml|srcdoc|style|css)$/i,
    // script, scripts, scriptUrl, innerHTML
    /^(url\w*|uri|href|src\w*|source|link|template|frame|iframe)$/i,
    // where a declarative UI has no business pointing
    /^(import|require|eval\w*|exec\w*|code|expr\w*|fn|fun|func\w*|call\w*|handler\w*|callback\w*|fetch\w*|websocket)$/i,
    /^(constructor|prototype|__proto__)$/
    // prototype-pollution keys survive JSON.parse as own properties
  ];
  var FORBIDDEN_VALUE = /^\s*(javascript|vbscript|data|blob|file|view-source)\s*:/i;
  var FORBIDDEN_MARKER = /(<\s*script|\beval\s*\(|\bnew\s+Function\s*\()/i;
  var ALLOWED_PROPS = {
    Text: ["text", "variant"],
    Column: ["children", "justify", "align", "weight"],
    Row: ["children", "justify", "align", "weight"],
    Card: ["child", "weight"],
    List: ["children", "direction", "align", "weight"],
    Divider: ["axis", "weight"],
    TextField: ["label", "value", "placeholder", "variant"],
    Button: ["child", "variant", "action"]
  };
  var ENVELOPE_KEYS = ["id", "component", "@catalogId", "@accessibility", "@metadata"];
  var ID_RE = /^[A-Za-z0-9_.:-]{1,64}$/;
  var PATH_RE = /^\/[A-Za-z0-9_\-/]{1,126}$/;
  var A2uiError = class extends Error {
    constructor(code, message) {
      super(message);
      __publicField(this, "code");
      this.name = "A2uiError";
      this.code = code;
    }
  };
  function utf8Bytes(value) {
    let bytes = 0;
    for (let i = 0; i < value.length; i += 1) {
      const code = value.charCodeAt(i);
      if (code < 128) bytes += 1;
      else if (code < 2048) bytes += 2;
      else if (code >= 55296 && code <= 56319 && i + 1 < value.length) {
        bytes += 4;
        i += 1;
      } else bytes += 3;
    }
    return bytes;
  }
  function clampBytes(value, limit = MAX_STRING_BYTES) {
    if (utf8Bytes(value) <= limit) return value;
    let bytes = 0;
    let index = 0;
    while (index < value.length) {
      const code = value.charCodeAt(index);
      const size = code >= 55296 && code <= 56319 && index + 1 < value.length ? 4 : code >= 2048 ? 3 : code >= 128 ? 2 : 1;
      if (bytes + size > limit) break;
      bytes += size;
      index += size === 4 ? 2 : 1;
    }
    return value.slice(0, index);
  }
  function translate(payload2, host, options = {}) {
    const payloadNodes = scan(payload2, 1, { count: 0 });
    const message = readMessage(payload2);
    const report = { surfaceId: message.surfaceId, unsupported: [], ignored: [], payloadNodes, nodes: 0, depth: 0 };
    const walk = { message, host, report, path: /* @__PURE__ */ new Set([ROOT_ID2]), nodes: 0, depth: 0 };
    const children = buildComponent(ROOT_ID2, 1, walk);
    for (const id of message.orphans) report.ignored.push(`orphan:${id}`);
    report.nodes = walk.nodes;
    report.depth = walk.depth;
    return { root: node("Screen", { title: options.title ?? "Assistant", testId: "screen" }, children), report };
  }
  function buildComponent(id, depth, walk) {
    const component = walk.message.components.get(id);
    if (component === void 0) {
      throw new A2uiError("reference", `component id "${id}" is referenced but never declared`);
    }
    if (depth > MAX_DEPTH2) {
      throw new A2uiError("budget", `component nesting exceeds the depth budget of ${MAX_DEPTH2} at "${id}"`);
    }
    walk.depth = Math.max(walk.depth, depth);
    walk.nodes += 1;
    if (walk.nodes > MAX_NODES2) throw new A2uiError("budget", `rendered tree exceeds ${MAX_NODES2} nodes`);
    if (!SUPPORTED_COMPONENTS.includes(component.name)) {
      recordUnsupported(component, walk);
      return [placeholderNode(component.name, id)];
    }
    for (const key of Object.keys(component.props)) {
      if (!ALLOWED_PROPS[component.name]?.includes(key) && !ENVELOPE_KEYS.includes(key)) {
        walk.report.ignored.push(`prop:${component.name}.${key}:${id}`);
      }
    }
    const common = accessibility(component, walk, id);
    switch (component.name) {
      case "Text":
        return [node("Text", { text: resolveString(component.props["text"], walk), key: id, testId: id, ...common, ...textStyle(component.props["variant"]) })];
      case "Column":
      case "Row":
        return [
          node(
            component.name === "Column" ? "VStack" : "HStack",
            { spacing: 8, alignment: align(component.props["align"]), key: id, testId: id, ...common },
            childrenOf(component, depth, walk)
          )
        ];
      case "Card": {
        const single = component.props["child"];
        if (typeof single !== "string") {
          throw new A2uiError("shape", `Card "${id}" must carry a single "child" component id (A2UI v1.0 Basic Catalog)`);
        }
        return [
          node(
            "VStack",
            { spacing: 8, key: id, testId: id, style: { padding: 12, cornerRadius: 12, background: "surface" }, ...common },
            childOf(component, [single], depth, walk)
          )
        ];
      }
      case "List":
        return [node("List", { key: id, testId: id, ...common }, childrenOf(component, depth, walk))];
      case "Divider":
        return [node("Divider", { key: id, testId: id, ...common })];
      case "TextField":
        return [node("TextInput", textFieldProps(component, id, walk, common))];
      case "Button":
        return buttonNode(component, id, walk);
      default:
        throw new A2uiError("shape", `component "${component.name}" has no translation`);
    }
  }
  function childrenOf(component, depth, walk) {
    const value = component.props["children"];
    if (value === void 0) return [];
    if (!Array.isArray(value)) {
      walk.report.ignored.push(`children.template:${component.id}`);
      return [
        node("Text", {
          text: "Unsupported component: dynamic list template",
          key: `${component.id}-tpl`,
          testId: `${component.id}-tpl`,
          style: { fontSize: "caption", color: "muted" }
        })
      ];
    }
    return childOf(component, value, depth, walk);
  }
  function childOf(component, refs, depth, walk) {
    const out = [];
    for (const [index, ref] of refs.entries()) {
      if (typeof ref !== "string") {
        throw new A2uiError("shape", `component "${component.id}" child #${String(index)} is not a component id`);
      }
      if (walk.path.has(ref)) throw new A2uiError("reference", `component reference cycle at "${ref}"`);
      walk.path.add(ref);
      try {
        out.push(...buildComponent(ref, depth + 1, walk));
      } finally {
        walk.path.delete(ref);
      }
    }
    return out;
  }
  function textFieldProps(component, id, walk, common) {
    const props = { key: id, testId: id, ...common };
    const placeholder = component.props["placeholder"];
    const label = component.props["label"];
    if (typeof placeholder === "string") props["placeholder"] = placeholder;
    else if (typeof label === "string") props["placeholder"] = label;
    const bound = pointer(component.props["value"]);
    const raw = component.props["value"];
    if (bound === void 0) {
      if (typeof raw === "string") props["value"] = raw;
      else if (raw !== void 0) throw new A2uiError("shape", `TextField "${id}" needs a string value or a {"@path": …} binding`);
      return props;
    }
    props["value"] = walk.host.read(bound);
    props["onChange"] = (event) => {
      walk.host.write(bound, typeof event?.value === "string" ? event.value : String(event?.value ?? ""));
    };
    return props;
  }
  function buttonNode(component, id, walk) {
    const action = component.props["action"];
    if (action !== null && typeof action === "object" && "functionCall" in action) {
      throw new A2uiError("unsafe", `Button "${id}" asks for a functionCall; this renderer never executes functions`);
    }
    const event = action === null || typeof action !== "object" ? void 0 : action["event"];
    const shape = event === null || typeof event !== "object" ? void 0 : event;
    const name = typeof shape?.["name"] === "string" ? shape["name"] : void 0;
    if (name === void 0 || !ID_RE.test(name)) {
      throw new A2uiError("shape", `Button "${id}" needs action.event.name as a simple identifier`);
    }
    const ref = component.props["child"];
    const label = typeof ref === "string" ? childText(ref, walk) : void 0;
    const props = { key: id, testId: id, label: label ?? name };
    if (component.props["variant"] === "primary") props["role"] = "primary";
    if (!walk.host.handles(name)) {
      walk.report.ignored.push(`action:${name}:${id}`);
      props["disabled"] = true;
      return [node("Button", props)];
    }
    const context = shape?.["context"];
    props["onPress"] = () => {
      const resolved = {};
      if (context !== null && typeof context === "object") {
        for (const [key, raw] of Object.entries(context)) {
          const path = pointer(raw);
          resolved[key] = path === void 0 ? raw : walk.host.read(path);
        }
      }
      walk.host.dispatch(name, resolved);
    };
    return [node("Button", props)];
  }
  function recordUnsupported(component, walk) {
    walk.report.unsupported.push(`${component.name}:${component.id}`);
    for (const ref of references(component)) walk.report.ignored.push(`unsupported-child:${component.id}->${ref}`);
  }
  function placeholderText(name) {
    return `Unsupported component: ${name}`;
  }
  function placeholderNode(name, id) {
    return node("Text", {
      text: placeholderText(name),
      key: id,
      testId: id,
      style: { fontSize: "caption", color: "muted" }
    });
  }
  function childText(id, walk) {
    const component = walk.message.components.get(id);
    if (component === void 0) throw new A2uiError("reference", `button child "${id}" is never declared`);
    if (!SUPPORTED_COMPONENTS.includes(component.name)) {
      recordUnsupported(component, walk);
      return placeholderText(component.name);
    }
    if (component.name !== "Text") return void 0;
    return resolveString(component.props["text"], walk);
  }
  function textStyle(variant) {
    if (variant === "caption") return { style: { fontSize: "caption", color: "textSecondary" } };
    if (variant === "title" || variant === "headline") return { style: { fontSize: "headline" } };
    return {};
  }
  function align(value) {
    if (value === "center") return "center";
    if (value === "end") return "trailing";
    if (value === "stretch") return "stretch";
    return "leading";
  }
  function accessibility(component, walk, id) {
    const a11y = component.props["@accessibility"];
    if (a11y === null || typeof a11y !== "object") return {};
    const props = {};
    for (const [key, value] of Object.entries(a11y)) {
      if (key === "label" && typeof value === "string") props["accessibilityLabel"] = value;
      else if (key === "description" && typeof value === "string") props["accessibilityHint"] = value;
      else walk.report.ignored.push(`accessibility:${component.name}.${key}:${id}`);
    }
    return props;
  }
  function resolveString(value, walk) {
    if (typeof value === "string") return value;
    const path = pointer(value);
    if (path !== void 0) return walk.host.read(path);
    if (typeof value === "number" || typeof value === "boolean") return String(value);
    throw new A2uiError("shape", 'Text needs a string literal or a {"@path": …} data binding');
  }
  function pointer(value) {
    if (value === null || typeof value !== "object" || Array.isArray(value)) return void 0;
    const record = value;
    if ("@call" in record) throw new A2uiError("unsafe", "function calls (@call) are never executed by this renderer");
    const path = record["@path"];
    if (typeof path !== "string") return void 0;
    if (!PATH_RE.test(path)) throw new A2uiError("shape", `data binding path "${path}" is not a simple absolute pointer`);
    return path;
  }
  function scan(value, depth, budget) {
    if (depth > MAX_DEPTH2) throw new A2uiError("budget", `payload nesting exceeds the depth budget of ${MAX_DEPTH2}`);
    budget.count += 1;
    if (budget.count > MAX_NODES2) throw new A2uiError("budget", `payload exceeds ${MAX_NODES2} JSON nodes`);
    if (typeof value === "string") {
      if (utf8Bytes(value) > MAX_STRING_BYTES) throw new A2uiError("budget", `a payload string exceeds ${MAX_STRING_BYTES} bytes`);
      if (FORBIDDEN_VALUE.test(value) || FORBIDDEN_MARKER.test(value)) {
        throw new A2uiError("unsafe", "payload text contains a script or local-resource scheme");
      }
      return budget.count;
    }
    if (value === null || typeof value !== "object") return budget.count;
    if (Array.isArray(value)) {
      for (const item of value) scan(item, depth + 1, budget);
      return budget.count;
    }
    for (const [key, item] of Object.entries(value)) {
      for (const pattern of FORBIDDEN_KEYS) {
        if (pattern.test(key)) {
          throw new A2uiError("unsafe", `payload key "${key}" has no place in a declarative A2UI interface`);
        }
      }
      scan(item, depth + 1, budget);
    }
    return budget.count;
  }
  function readMessage(payload2) {
    const record = payload2;
    if (record["version"] !== A2UI_VERSION) {
      throw new A2uiError("version", `payload version must be "${A2UI_VERSION}", got ${JSON.stringify(record["version"] ?? null)}`);
    }
    const body = asRecord(record["createSurface"]) ?? asRecord(record["updateComponents"]);
    if (body === void 0) throw new A2uiError("shape", "payload must be a createSurface or updateComponents message");
    for (const key of Object.keys(body)) {
      if (!["surfaceId", "catalogId", "sendDataModel", "components", "dataModel", "metadata"].includes(key)) {
        throw new A2uiError("shape", `unexpected surface field "${key}"`);
      }
    }
    const surfaceId = body["surfaceId"];
    if (typeof surfaceId !== "string" || !ID_RE.test(surfaceId)) throw new A2uiError("shape", "surfaceId must be a simple id");
    const raw = body["components"];
    if (!Array.isArray(raw) || raw.length === 0) throw new A2uiError("shape", "components must be a non-empty array");
    const components = /* @__PURE__ */ new Map();
    for (const item of raw) {
      const definition = asRecord(item);
      if (definition === void 0) throw new A2uiError("shape", "every component must be an object");
      const id = definition["id"];
      const name = definition["component"];
      if (typeof id !== "string" || !ID_RE.test(id)) throw new A2uiError("shape", "every component needs a simple string id");
      if (typeof name !== "string" || name.length === 0) throw new A2uiError("shape", `component "${id}" needs a component name`);
      if (name === "Surface") throw new A2uiError("unsafe", "the reserved Surface component may not be sent by an agent");
      if (components.has(id)) throw new A2uiError("shape", `duplicate component id "${id}"`);
      components.set(id, { id, name, props: definition });
    }
    if (!components.has(ROOT_ID2)) throw new A2uiError("reference", 'the surface must declare a component with id "root"');
    const reachable = reachableFrom(ROOT_ID2, components);
    const orphans = [];
    for (const id of [...components.keys()]) {
      if (!reachable.has(id)) {
        components.delete(id);
        orphans.push(id);
      }
    }
    return {
      surfaceId,
      catalogId: typeof body["catalogId"] === "string" ? body["catalogId"] : void 0,
      components,
      orphans,
      dataModel: asRecord(body["dataModel"]) ?? {}
    };
  }
  function reachableFrom(rootId, components) {
    const seen = /* @__PURE__ */ new Set();
    const stack = [rootId];
    while (stack.length > 0) {
      const id = stack.pop();
      if (seen.has(id)) continue;
      const component = components.get(id);
      if (component === void 0) continue;
      seen.add(id);
      for (const ref of references(component)) stack.push(ref);
    }
    return seen;
  }
  function references(component) {
    const out = [];
    const single = component.props["child"];
    if (typeof single === "string") out.push(single);
    const list = component.props["children"];
    if (Array.isArray(list)) {
      for (const ref of list) if (typeof ref === "string") out.push(ref);
    }
    return out;
  }
  function asRecord(value) {
    return value !== null && typeof value === "object" && !Array.isArray(value) ? value : void 0;
  }
  function createStore(dataModel2, options = {}) {
    const values = /* @__PURE__ */ new Map();
    if (dataModel2 !== void 0) seed(values, dataModel2, "");
    const handlers = new Map(Object.entries(options.actions ?? {}));
    return {
      read: (path) => values.get(path) ?? "",
      write: (path, value) => {
        values.set(path, clampBytes(value));
      },
      dispatch: (name, context) => {
        handlers.get(name)?.(context);
      },
      handles: (name) => handlers.has(name),
      values: () => Object.fromEntries(values),
      actions: () => [...handlers.keys()]
    };
  }
  function seed(out, value, prefix) {
    if (out.size >= MAX_NODES2) return;
    if (value === null || typeof value !== "object") return;
    for (const [key, item] of Object.entries(value)) {
      const path = `${prefix}/${key}`;
      if (!PATH_RE.test(path)) continue;
      if (typeof item === "string") out.set(path, clampBytes(item));
      else if (typeof item === "number" || typeof item === "boolean") out.set(path, String(item));
      else if (item !== null && typeof item === "object") seed(out, item, path);
    }
  }

  // fixtures/agent-ui.json
  var agent_ui_default = {
    version: "1.0",
    createSurface: {
      surfaceId: "assistant-reply",
      catalogId: "https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json",
      sendDataModel: false,
      dataModel: {
        prompt: "Pick the next thing to do, then press Submit.",
        answer: "",
        echo: "Nothing submitted yet.",
        topics: ["Water the plants", "Check the homelab", "Call the bike shop"],
        titles: ["Where is this from?", "What happens to my text?"]
      },
      components: [
        {
          id: "root",
          component: "Column",
          align: "stretch",
          children: ["prompt", "answer-card", "topics", "about-tabs"]
        },
        {
          id: "prompt",
          component: "Text",
          text: { "@path": "/prompt" },
          variant: "headline"
        },
        {
          id: "answer-card",
          component: "Card",
          child: "answer-body"
        },
        {
          id: "answer-body",
          component: "Column",
          align: "stretch",
          children: ["answer-label", "answer-field", "submit-button", "echo"]
        },
        {
          id: "answer-label",
          component: "Text",
          text: "Your answer",
          variant: "caption"
        },
        {
          id: "answer-field",
          component: "TextField",
          label: "Your answer",
          placeholder: "One line",
          value: { "@path": "/answer" }
        },
        {
          id: "submit-text",
          component: "Text",
          text: "Submit"
        },
        {
          id: "submit-button",
          component: "Button",
          child: "submit-text",
          variant: "primary",
          action: {
            event: {
              name: "submit",
              context: { answer: { "@path": "/answer" } }
            }
          }
        },
        {
          id: "echo",
          component: "Text",
          text: { "@path": "/echo" },
          variant: "body",
          "@accessibility": { label: "Last submitted answer", live: "polite" }
        },
        {
          id: "topics",
          component: "List",
          direction: "vertical",
          children: ["topic-0", "topic-1", "topic-2"]
        },
        { id: "topic-0", component: "Text", text: { "@path": "/topics/0" } },
        { id: "topic-1", component: "Text", text: { "@path": "/topics/1" } },
        { id: "topic-2", component: "Text", text: { "@path": "/topics/2" } },
        {
          id: "about-tabs",
          component: "Tabs",
          titles: { "@path": "/titles" },
          children: ["tab-about", "tab-privacy"]
        },
        { id: "tab-about", component: "Text", text: "The agent wrote this layout; Smush only rendered it." },
        { id: "tab-privacy", component: "Text", text: "Your text stays in this app's memory." }
      ]
    }
  };

  // src/main.ts
  var payload = agent_ui_default;
  function dataModel(value) {
    if (value === null || typeof value !== "object") return void 0;
    const surface = value["createSurface"];
    if (surface === null || typeof surface !== "object") return void 0;
    const model = surface["dataModel"];
    return model === null || typeof model !== "object" ? void 0 : model;
  }
  function refused(code, message) {
    return node("Screen", { title: "Assistant", testId: "screen" }, [
      node("VStack", { spacing: 8, testId: "refused" }, [
        node("Text", { text: "This agent interface was not rendered.", testId: "refused-title", style: { fontSize: "headline" } }),
        node("Text", { text: `${code}: ${message}`, testId: "refused-reason", style: { fontSize: "caption", color: "textSecondary" } })
      ])
    ]);
  }
  async function main() {
    const root = ui.createRoot();
    const store = createStore(dataModel(payload), {
      actions: {
        /** The single action the payload may reach: keep the answer in local memory, show it. */
        submit: (context) => {
          const answer = typeof context["answer"] === "string" ? context["answer"].trim() : "";
          store.write("/answer", "");
          store.write("/echo", answer === "" ? "Nothing to submit." : `Submitted locally: ${answer}`);
          render();
        }
      }
    });
    function render() {
      try {
        root.render(translate(payload, store, { title: "Assistant" }).root);
      } catch (err) {
        if (!(err instanceof A2uiError)) throw err;
        root.render(refused(err.code, err.message));
      }
    }
    render();
  }

  // __smush_entry.ts
  globalThis.__smushApp = { kind: "script", default: main };
  installGuest();
})();
