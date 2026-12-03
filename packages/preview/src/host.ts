import { parseGuestToHostMessage } from "./protocol/messages.js";
import {
  toTreeProfile,
  type BridgeResponse,
  type LogLevel,
  type PermissionState,
  type PreviewFixtures,
  type PreviewManifest,
  type PreviewProfile,
  type SimSettings,
  type UiEvent,
  type UiTree,
} from "./protocol/types.js";
import { validateTree } from "./protocol/validateTree.js";
import { createProviderRegistry, type ProviderContext, type ProviderRegistry } from "./providers/index.js";

export const MAX_LOG_RING = 500;

export interface LogEntry {
  seq: number;
  ts: string;
  level: LogLevel;
  message: string;
}

export interface HostCallbacks {
  deliverToGuest: (json: string) => void;
  onTree: (tree: UiTree) => void;
  onInvalidTree: (error: string) => void;
  onLog: (level: LogLevel, message: string) => void;
  onFatal: (message: string) => void;
  onHapticPulse?: (pattern: string) => void;
  now?: () => number;
}

export class PreviewHost {
  private readonly providers: ProviderRegistry;
  private readonly callbacks: HostCallbacks;
  private readonly logRing: LogEntry[] = [];
  private logSeq = 1;

  private profile: PreviewProfile = "watch";
  private manifest: PreviewManifest = {};
  private fixtures: PreviewFixtures = {};
  private sim: SimSettings = {};
  private permissionOverrides = new Map<string, PermissionState>();
  private currentTree: UiTree | null = null;
  private instanceId = "";

  constructor(callbacks: HostCallbacks) {
    this.callbacks = callbacks;
    this.providers = createProviderRegistry();
  }

  configure(opts: {
    profile: PreviewProfile;
    manifest?: PreviewManifest;
    fixtures?: PreviewFixtures;
  }): void {
    this.instanceId = "";
    this.profile = opts.profile;
    this.manifest = this.normalizeGrants(opts.manifest ?? {});
    this.fixtures = opts.fixtures ?? {};
    this.currentTree = null;
    this.permissionOverrides.clear();
    this.providers.reset();
  }

  /**
   * A manifest may request a capability by grant name or by method id (the server accepts both);
   * permission checks use the registry grant, so add each method id's grant to the grant list.
   */
  private normalizeGrants(manifest: PreviewManifest): PreviewManifest {
    if (!Array.isArray(manifest.grants)) return manifest;
    const byId = new Map(this.providers.listMethods().map((m) => [m.id, m.grant] as const));
    const grants = new Set(manifest.grants);
    for (const g of manifest.grants) {
      const grant = byId.get(g);
      if (grant) grants.add(grant);
    }
    return { ...manifest, grants: Array.from(grants) };
  }

  resetSession(): void {
    this.currentTree = null;
    this.permissionOverrides.clear();
    this.providers.reset();
  }

  updateSim(setting: SimSettings): void {
    this.sim = { ...this.sim, ...setting };
  }

  getProfile(): PreviewProfile {
    return this.profile;
  }

  getCurrentTree(): UiTree | null {
    return this.currentTree;
  }

  getLogs(limit = MAX_LOG_RING): LogEntry[] {
    const clamped = Math.max(0, Math.min(limit, MAX_LOG_RING));
    if (clamped === 0) return [];
    return this.logRing.slice(-clamped);
  }

  addLog(level: LogLevel, message: string): void {
    const nowMs = this.callbacks.now ? this.callbacks.now() : Date.now();
    const entry: LogEntry = {
      seq: this.logSeq++,
      ts: new Date(nowMs).toISOString(),
      level,
      message,
    };
    this.logRing.push(entry);
    if (this.logRing.length > MAX_LOG_RING) {
      this.logRing.shift();
    }
    this.callbacks.onLog(level, message);
  }

  private getPermissionState = (capability: string): PermissionState => {
    const simPerms = this.sim.permissions;
    if (typeof simPerms === "string") {
      return simPerms;
    }
    if (simPerms && typeof simPerms === "object" && capability in simPerms) {
      const val = simPerms[capability];
      if (val) return val;
    }
    const override = this.permissionOverrides.get(capability);
    if (override) return override;
    if (Array.isArray(this.manifest.grants) && this.manifest.grants.includes(capability)) {
      return "granted";
    }
    return "denied";
  };

  private setPermissionState = (capability: string, state: PermissionState): void => {
    this.permissionOverrides.set(capability, state);
  };

  handleGuestMessage(json: string): void {
    const parsed = parseGuestToHostMessage(json);
    if (!parsed.ok) {
      this.addLog("error", `Invalid guest message: ${parsed.error}`);
      return;
    }
    const msg = parsed.message;
    switch (msg.type) {
      case "ui.commit": {
        const candidate =
          msg.tree !== undefined
            ? msg.tree
            : {
                protocol: msg.protocol,
                instanceId: msg.instanceId,
                revision: msg.revision,
                root: msg.root,
              };
        const result = validateTree(candidate, toTreeProfile(this.profile));
        if (!result.ok) {
          const errMsg = `Invalid UI tree (${result.code}): ${result.error}`;
          this.addLog("error", errMsg);
          this.callbacks.onInvalidTree(errMsg);
          return;
        }
        if ((this.instanceId !== "" && result.tree.instanceId !== this.instanceId) ||
            (this.currentTree !== null && result.tree.revision <= this.currentTree.revision)) {
          this.addLog("warn", "Rejected stale or foreign UI commit");
          return;
        }
        this.instanceId = result.tree.instanceId;
        this.currentTree = result.tree;
        this.callbacks.onTree(result.tree);
        return;
      }
      case "bridge.request": {
        const providerCtx: ProviderContext = {
          profile: this.profile,
          manifest: this.manifest,
          fixtures: this.fixtures,
          sim: this.sim,
          now: this.callbacks.now ?? (() => Date.now()),
          addLog: (level, message) => this.addLog(level, message),
          triggerHapticPulse: this.callbacks.onHapticPulse,
          getPermissionState: this.getPermissionState,
          setPermissionState: this.setPermissionState,
        };
        const res = this.providers.invoke(msg.method, msg.methodVersion, msg.args, providerCtx);
        const responseBody: BridgeResponse = res.ok
          ? { v: 1, requestId: msg.requestId, ok: true, result: res.result }
          : { v: 1, requestId: msg.requestId, ok: false, error: res.error };
        const response = {
          type: "bridge.response",
          ...responseBody,
          response: responseBody,
        };
        this.callbacks.deliverToGuest(JSON.stringify(response));
        return;
      }
      case "log": {
        const suffix = msg.data !== undefined ? ` ${JSON.stringify(msg.data)}` : "";
        this.addLog(msg.level, `${msg.message}${suffix}`.slice(0, 8192));
        return;
      }
      case "ready": {
        this.addLog("info", `Guest ready (${msg.entryKind ?? "script"})`);
        return;
      }
      case "fatal": {
        const full = msg.stack ? `${msg.message}\n${msg.stack}` : msg.message;
        this.addLog("error", full);
        this.callbacks.onFatal(msg.message);
        return;
      }
    }
  }

  dispatchUiEvent(event: UiEvent): void {
    const payload = JSON.stringify({
      type: "ui.event",
      ...event,
      event,
    });
    this.callbacks.deliverToGuest(payload);
  }

  dispatchLifecycle(phase: "start" | "resume" | "suspend" | "stop"): void {
    this.callbacks.deliverToGuest(JSON.stringify({ type: "lifecycle", phase }));
  }

  /** Helper for unit tests / debug inspection of provider invocation */
  invokeProvider(method: string, args: Record<string, unknown>, methodVersion = 1) {
    const providerCtx: ProviderContext = {
      profile: this.profile,
      manifest: this.manifest,
      fixtures: this.fixtures,
      sim: this.sim,
      now: this.callbacks.now ?? (() => Date.now()),
      addLog: (level, message) => this.addLog(level, message),
      triggerHapticPulse: this.callbacks.onHapticPulse,
      getPermissionState: this.getPermissionState,
      setPermissionState: this.setPermissionState,
    };
    return this.providers.invoke(method, methodVersion, args, providerCtx);
  }
}
