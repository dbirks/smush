/**
 * Validation of the fixed guest↔host message envelopes from docs/ARCHITECTURE.md §6.1.
 *
 * `protocol/schemas/*.json` cover the payloads (`ui-tree.v1`, `ui-event.v1`, `bridge-request.v1`,
 * `bridge-response.v1`, `error.v1`); the outer envelopes (`log`, `ready`, `fatal`, `lifecycle`) are a
 * closed contract with no schema file, so the conformance runner checks them against this table.
 * Every runtime — browser preview, Swift, Kotlin, this mock host — must agree.
 */

const LOG_LEVELS = new Set(["debug", "info", "warn", "error"]);
const ENTRY_KINDS = new Set(["script", "react"]);
const PHASES = new Set(["start", "resume", "suspend", "stop"]);

export interface EnvelopeVerdict {
  ok: boolean;
  errors: string[];
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function checkString(value: unknown, key: string, errors: string[]): boolean {
  if (typeof value !== "string") {
    errors.push(`${key} must be a string`);
    return false;
  }
  return true;
}

/** Validate one guest→host or host→guest envelope. Unknown `type` values fail closed. */
export function validateEnvelope(message: unknown): EnvelopeVerdict {
  const errors: string[] = [];
  if (!isObject(message)) {
    return { ok: false, errors: ["message must be an object"] };
  }
  const keys = Object.keys(message);
  const type = message["type"];
  switch (type) {
    case "log": {
      if (!keys.every((key) => ["type", "level", "message"].includes(key))) errors.push("log carries unknown properties");
      const level = message["level"];
      if (typeof level !== "string" || !LOG_LEVELS.has(level)) errors.push(`level must be one of ${[...LOG_LEVELS].join(", ")}`);
      checkString(message["message"], "message", errors);
      break;
    }
    case "ready": {
      if (!keys.every((key) => ["type", "entryKind"].includes(key))) errors.push("ready carries unknown properties");
      const kind = message["entryKind"];
      if (typeof kind !== "string" || !ENTRY_KINDS.has(kind)) errors.push(`entryKind must be one of ${[...ENTRY_KINDS].join(", ")}`);
      break;
    }
    case "fatal": {
      if (!keys.every((key) => ["type", "message", "stack"].includes(key))) errors.push("fatal carries unknown properties");
      checkString(message["message"], "message", errors);
      if (message["stack"] !== undefined) checkString(message["stack"], "stack", errors);
      break;
    }
    case "lifecycle": {
      if (!keys.every((key) => ["type", "phase"].includes(key))) errors.push("lifecycle carries unknown properties");
      const phase = message["phase"];
      if (typeof phase !== "string" || !PHASES.has(phase)) errors.push(`phase must be one of ${[...PHASES].join(", ")}`);
      break;
    }
    case "ui.commit": {
      if (!keys.every((key) => ["type", "tree"].includes(key))) errors.push("ui.commit carries unknown properties");
      if (!isObject(message["tree"])) errors.push("ui.commit.tree must be an object");
      break;
    }
    case "bridge.request": {
      if (!keys.every((key) => ["type", "request"].includes(key))) errors.push("bridge.request carries unknown properties");
      if (!isObject(message["request"])) errors.push("bridge.request.request must be an object");
      break;
    }
    case "bridge.response": {
      if (!keys.every((key) => ["type", "response"].includes(key))) errors.push("bridge.response carries unknown properties");
      if (!isObject(message["response"])) errors.push("bridge.response.response must be an object");
      break;
    }
    default:
      errors.push(`unknown message type ${String(type)}`);
      break;
  }
  return { ok: errors.length === 0, errors };
}
