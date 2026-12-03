export interface Page<T> {
  items: T[];
  nextCursor: string | null;
}

export interface Session {
  adminId?: string;
  username: string;
  scopes?: string[];
  session?: boolean;
  csrfToken?: string;
}

export interface ServerInfo {
  serverId: string;
  protocolVersion: string | number;
  version: string;
  tls?: boolean;
  previewOrigin?: string;
  uptimeSeconds?: number;
  uptime?: string;
  listen?: string;
  previewListen?: string;
  dataDir?: string;
}

export interface Device {
  id: string;
  label: string;
  platform: string;
  jwkThumbprint?: string;
  runtimeVersion?: string;
  features?: Record<string, unknown>;
  status: string;
  lastSeenAt?: string;
  lastSeen?: string;
  createdAt: string;
  revokedAt?: string;
}

export interface Enrollment {
  id: string;
  label: string;
  platform: string;
  runtimeVersion?: string;
  fingerprint: string;
  createdAt?: string;
  expiresAt: string;
  clientIp: string;
}

export interface AppRecord {
  id: string;
  appId?: string;
  slug?: string;
  name: string;
  projectPath?: string;
  isLauncher?: boolean;
  status?: string;
  latestGeneration?: number | string | null;
  createdAt?: string;
  updatedAt: string;
}

export interface Generation {
  id?: string;
  appId?: string;
  generation: number;
  parentGeneration?: number | null;
  manifestHash?: string;
  entryObject?: string;
  bundleObject?: string;
  backendObject?: string;
  sourceObject?: string;
  pinned: boolean;
  createdBy?: string;
  createdAt: string;
}

export interface Deployment {
  id: string;
  deviceId: string;
  appId: string;
  sequence: number;
  desiredGeneration: number;
  observedGeneration?: number | null;
  status: string;
  detail?: string;
  isRollback?: boolean;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface AppConfigSchema {
  type: 'object' | 'string' | 'number' | 'integer' | 'boolean';
  properties?: Record<string, AppConfigSchema>;
  required?: string[];
  default?: unknown;
  enum?: Array<string | number | boolean>;
  minLength?: number;
  maxLength?: number;
  minimum?: number;
  maximum?: number;
  'x-smush-secret'?: string;
}

export interface AppConfigResponse {
  values: Record<string, unknown>;
  aliases?: Record<string, string>;
  version: number;
}

export interface Job {
  id: string;
  appId: string;
  type: string;
  state: string;
  attempt: number;
  maxAttempts: number;
  createdAt: string;
  updatedAt: string;
  finishedAt?: string | null;
  result?: unknown;
  error?: {
    code?: string;
    message?: string;
  } | null;
}

export interface ConnectionInject {
  header?: string;
  format?: string;
}

export interface Connection {
  id?: string;
  alias: string;
  origin: string;
  pathPrefixes: string[];
  methods: string[];
  secretName?: string;
  inject?: ConnectionInject;
  allowPrivate?: boolean;
  allowedCidrs?: string[];
  maxBytes?: number;
  timeoutMs?: number;
  appIds?: string[];
  createdAt?: string;
  updatedAt?: string;
}

export interface Provider {
  id?: string;
  alias: string;
  kind: 'llm' | 'stt';
  driver: 'openai' | 'fake';
  baseUrl?: string;
  model: string;
  secretName?: string;
  options?: Record<string, unknown>;
}

export interface ProbeResult {
  reachable: boolean;
  chat?: boolean | null;
  transcription?: boolean | null;
  streaming?: boolean | null;
  toolCalls?: boolean | null;
}

export interface SecretMeta {
  name: string;
  version: number;
  createdAt: string;
  revoked?: boolean;
  attachedTo?: string[];
}

export interface Grant {
  id: string;
  appId: string;
  deviceId?: string | null;
  capability: string;
  decision: 'allow' | 'deny';
  constraints?: Record<string, unknown>;
  expiresAt?: string | null;
  createdBy?: string;
  createdAt: string;
  revokedAt?: string | null;
}

export interface CapabilityDecision {
  method: string;
  allowed: boolean;
  reason: string;
  grant?: string;
}

export interface CapabilityCatalogItem {
  id: string;
  version: number;
  grant: string | null;
  targets: string[];
  location: string;
  interaction: string;
  offline: string;
  sensitive: boolean;
  description: string;
}

export interface AppLog {
  id: number;
  appId: string;
  deviceId?: string | null;
  source: string;
  level: string;
  message: string;
  createdAt: string;
}

export interface AuditEvent {
  seq: number;
  at: string;
  actorKind: string;
  actorId?: string;
  action: string;
  target?: string;
  outcome: string;
  context?: Record<string, unknown>;
  requestId?: string;
}

export interface DebugSession {
  id: string;
  appId: string;
  deviceId: string;
  status: string;
  createdAt: string;
  expiresAt: string;
}

export interface PreviewSession {
  id: string;
  appId: string;
  generation: number;
  profile: 'watch' | 'iphone' | 'android';
  expiresAt: string;
  consoleUrl: string;
}

export interface DoctorCheck {
  id?: string;
  title?: string;
  name?: string;
  status: string;
  detail?: string;
  remedy?: string;
}
