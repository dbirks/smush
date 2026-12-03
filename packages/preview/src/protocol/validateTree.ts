import {
  MAX_CHILDREN_PER_NODE,
  MAX_TREE_DEPTH,
  PHONE_MAX_NODES,
  PHONE_MAX_TREE_BYTES,
  PROTOCOL_VERSION,
  WATCH_MAX_NODES,
  WATCH_MAX_TREE_BYTES,
  type TreeProfile,
  type UiNode,
  type UiTree,
} from "./types.js";

const ID_RE = /^[A-Za-z0-9_.:-]{1,64}$/;
const HANDLER_RE = /^h[0-9]{1,15}$/;
const HEX_COLOR_RE = /^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$/;
const ASSET_RE = /^[A-Za-z0-9_./-]{1,128}$/;

const COLOR_TOKENS = new Set([
  "primary",
  "secondary",
  "accent",
  "danger",
  "success",
  "warning",
  "muted",
  "background",
  "surface",
  "text",
  "textSecondary",
]);

const ICON_NAMES = new Set([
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
  "clock",
]);

const FONT_SIZES = new Set([
  "caption",
  "footnote",
  "body",
  "headline",
  "title",
  "largeTitle",
]);

const FONT_WEIGHTS = new Set(["regular", "medium", "semibold", "bold"]);
const TEXT_ALIGNS = new Set(["leading", "center", "trailing"]);
const STYLE_ALIGNS = new Set(["leading", "center", "trailing", "stretch"]);
const STACK_ALIGNMENTS = new Set([
  "leading",
  "center",
  "trailing",
  "top",
  "bottom",
  "stretch",
]);
const BUTTON_ROLES = new Set(["default", "primary", "destructive", "cancel"]);

const STYLE_KEYS = new Set([
  "color",
  "background",
  "padding",
  "paddingH",
  "paddingV",
  "cornerRadius",
  "fontSize",
  "fontWeight",
  "textAlign",
  "flex",
  "align",
  "opacity",
]);

const COMMON_PROPS = [
  "key",
  "accessibilityLabel",
  "accessibilityHint",
  "testId",
  "hidden",
  "style",
] as const;

const LEAF_TYPES = new Set([
  "Text",
  "Icon",
  "Image",
  "Divider",
  "Spacer",
  "TextInput",
  "Toggle",
  "Picker",
  "Slider",
  "Progress",
  "EmptyState",
]);

const ALLOWED_PROPS: Record<string, Set<string>> = {
  Screen: new Set([...COMMON_PROPS, "title"]),
  VStack: new Set([...COMMON_PROPS, "spacing", "alignment"]),
  HStack: new Set([...COMMON_PROPS, "spacing", "alignment"]),
  ZStack: new Set([...COMMON_PROPS, "spacing", "alignment"]),
  ScrollView: new Set([...COMMON_PROPS, "axis"]),
  Text: new Set([...COMMON_PROPS, "text", "lineLimit"]),
  Button: new Set([...COMMON_PROPS, "label", "icon", "role", "disabled", "onPress"]),
  Icon: new Set([...COMMON_PROPS, "name", "size"]),
  Image: new Set([...COMMON_PROPS, "asset", "width", "height", "fit"]),
  List: new Set([...COMMON_PROPS, "onEndReached"]),
  Divider: new Set([...COMMON_PROPS]),
  Spacer: new Set([...COMMON_PROPS]),
  TextInput: new Set([
    ...COMMON_PROPS,
    "value",
    "placeholder",
    "multiline",
    "maxLength",
    "dictation",
    "onChange",
    "onSubmit",
  ]),
  Toggle: new Set([...COMMON_PROPS, "label", "value", "disabled", "onToggle"]),
  Picker: new Set([...COMMON_PROPS, "label", "value", "options", "onChange"]),
  Slider: new Set([...COMMON_PROPS, "value", "min", "max", "step", "label", "onChange"]),
  Progress: new Set([...COMMON_PROPS, "value", "label"]),
  NavigationLink: new Set([...COMMON_PROPS, "label", "onPress"]),
  Modal: new Set([...COMMON_PROPS, "open", "title", "onDismiss"]),
  EmptyState: new Set([...COMMON_PROPS, "title", "message", "icon"]),
};

const KNOWN_NODE_TYPES = new Set(Object.keys(ALLOWED_PROPS));

export class TreeValidationError extends Error {
  readonly code: string;
  constructor(code: string, message: string) {
    super(message);
    this.name = "TreeValidationError";
    this.code = code;
  }
}

export interface TreeValidationResult {
  ok: true;
  tree: UiTree;
  nodeCount: number;
  byteCount: number;
}

export interface TreeValidationFailure {
  ok: false;
  code: string;
  error: string;
}

const encoder = new TextEncoder();

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isFiniteNumber(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function fail(code: string, message: string): never {
  throw new TreeValidationError(code, message);
}

function checkString(
  val: unknown,
  maxLen: number,
  nodeId: string,
  key: string,
): string {
  if (typeof val !== "string" || val.length > maxLen) {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': must be string <= ${maxLen} chars`);
  }
  return val;
}

function checkOptionalText(val: unknown, nodeId: string, key: string): void {
  if (val === undefined) return;
  checkString(val, 4096, nodeId, key);
}

function checkOptionalString(val: unknown, maxLen: number, nodeId: string, key: string): void {
  if (val === undefined) return;
  checkString(val, maxLen, nodeId, key);
}

function checkOptionalBool(val: unknown, nodeId: string, key: string): void {
  if (val === undefined) return;
  if (typeof val !== "boolean") {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': must be boolean`);
  }
}

function checkOptionalNumber(val: unknown, nodeId: string, key: string): void {
  if (val === undefined) return;
  if (!isFiniteNumber(val)) {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': must be finite number`);
  }
}

function checkOptionalRange(
  val: unknown,
  min: number,
  max: number,
  nodeId: string,
  key: string,
): void {
  if (val === undefined) return;
  if (!isFiniteNumber(val) || val < min || val > max) {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': must be number in ${min}..${max}`);
  }
}

function checkEnum(val: unknown, allowed: Set<string>, nodeId: string, key: string): void {
  if (typeof val !== "string" || !allowed.has(val)) {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': unsupported enum value`);
  }
}

function checkOptionalEnum(val: unknown, allowed: Set<string>, nodeId: string, key: string): void {
  if (val === undefined) return;
  checkEnum(val, allowed, nodeId, key);
}

function checkOptionalHandler(val: unknown, nodeId: string, key: string): void {
  if (val === undefined) return;
  if (typeof val !== "string") {
    fail("INVALID_HANDLER_TOKEN", `Invalid prop '${key}' on node '${nodeId}': handler must be string token`);
  }
  if (!HANDLER_RE.test(val)) {
    fail("INVALID_HANDLER_TOKEN", `Invalid handler token '${val}' for '${key}' on node '${nodeId}'`);
  }
}

function checkOptionalColor(val: unknown, nodeId: string, key: string): void {
  if (val === undefined) return;
  if (typeof val !== "string" || (!COLOR_TOKENS.has(val) && !HEX_COLOR_RE.test(val))) {
    fail("INVALID_PROP", `Invalid prop '${key}' on node '${nodeId}': invalid color`);
  }
}

function validateCommonProps(props: Record<string, unknown>, nodeId: string): void {
  checkOptionalString(props["key"], 128, nodeId, "key");
  checkOptionalText(props["accessibilityLabel"], nodeId, "accessibilityLabel");
  checkOptionalText(props["accessibilityHint"], nodeId, "accessibilityHint");
  checkOptionalString(props["testId"], 64, nodeId, "testId");
  checkOptionalBool(props["hidden"], nodeId, "hidden");

  const styleVal = props["style"];
  if (styleVal !== undefined) {
    if (!isPlainObject(styleVal)) {
      fail("INVALID_PROP", `Invalid prop 'style' on node '${nodeId}': must be object`);
    }
    for (const k of Object.keys(styleVal)) {
      if (!STYLE_KEYS.has(k)) {
        fail("INVALID_PROP", `Invalid prop 'style.${k}' on node '${nodeId}': unknown style property`);
      }
    }
    checkOptionalColor(styleVal["color"], nodeId, "style.color");
    checkOptionalColor(styleVal["background"], nodeId, "style.background");
    checkOptionalRange(styleVal["padding"], 0, 64, nodeId, "style.padding");
    checkOptionalRange(styleVal["paddingH"], 0, 64, nodeId, "style.paddingH");
    checkOptionalRange(styleVal["paddingV"], 0, 64, nodeId, "style.paddingV");
    checkOptionalRange(styleVal["cornerRadius"], 0, 64, nodeId, "style.cornerRadius");
    checkOptionalEnum(styleVal["fontSize"], FONT_SIZES, nodeId, "style.fontSize");
    checkOptionalEnum(styleVal["fontWeight"], FONT_WEIGHTS, nodeId, "style.fontWeight");
    checkOptionalEnum(styleVal["textAlign"], TEXT_ALIGNS, nodeId, "style.textAlign");
    checkOptionalRange(styleVal["flex"], 0, 12, nodeId, "style.flex");
    checkOptionalEnum(styleVal["align"], STYLE_ALIGNS, nodeId, "style.align");
    checkOptionalRange(styleVal["opacity"], 0, 1, nodeId, "style.opacity");
  }
}

function validateNodeProps(props: Record<string, unknown>, nodeId: string, type: string): void {
  const allowed = ALLOWED_PROPS[type];
  if (!allowed) {
    fail("UNKNOWN_NODE_TYPE", `Unknown UI node type: '${type}'`);
  }
  for (const key of Object.keys(props)) {
    if (!allowed.has(key)) {
      fail("UNKNOWN_PROP", `Unknown prop '${key}' on node '${nodeId}'`);
    }
  }
  validateCommonProps(props, nodeId);

  switch (type) {
    case "Screen":
      checkOptionalText(props["title"], nodeId, "title");
      break;
    case "VStack":
    case "HStack":
    case "ZStack":
      checkOptionalRange(props["spacing"], 0, 64, nodeId, "spacing");
      checkOptionalEnum(props["alignment"], STACK_ALIGNMENTS, nodeId, "alignment");
      break;
    case "ScrollView":
      checkOptionalEnum(props["axis"], new Set(["vertical", "horizontal"]), nodeId, "axis");
      break;
    case "Text":
      if (props["text"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'text' on node '${nodeId}'`);
      }
      checkString(props["text"], 4096, nodeId, "text");
      if (props["lineLimit"] !== undefined) {
        const ll = props["lineLimit"];
        if (!Number.isInteger(ll) || (ll as number) < 1 || (ll as number) > 100) {
          fail("INVALID_PROP", `Invalid prop 'lineLimit' on node '${nodeId}': must be integer 1..100`);
        }
      }
      break;
    case "Button":
      checkOptionalText(props["label"], nodeId, "label");
      checkOptionalString(props["icon"], 64, nodeId, "icon");
      checkOptionalEnum(props["role"], BUTTON_ROLES, nodeId, "role");
      checkOptionalBool(props["disabled"], nodeId, "disabled");
      checkOptionalHandler(props["onPress"], nodeId, "onPress");
      break;
    case "Icon":
      if (props["name"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'name' on node '${nodeId}'`);
      }
      checkEnum(props["name"], ICON_NAMES, nodeId, "name");
      checkOptionalRange(props["size"], 8, 96, nodeId, "size");
      break;
    case "Image": {
      if (props["asset"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'asset' on node '${nodeId}'`);
      }
      const asset = props["asset"];
      if (typeof asset !== "string" || !ASSET_RE.test(asset) || asset.includes("..")) {
        fail("INVALID_PROP", `Invalid prop 'asset' on node '${nodeId}': invalid asset path`);
      }
      checkOptionalRange(props["width"], 1, 2048, nodeId, "width");
      checkOptionalRange(props["height"], 1, 2048, nodeId, "height");
      checkOptionalEnum(props["fit"], new Set(["contain", "cover"]), nodeId, "fit");
      break;
    }
    case "List":
      checkOptionalHandler(props["onEndReached"], nodeId, "onEndReached");
      break;
    case "Divider":
    case "Spacer":
      break;
    case "TextInput":
      checkOptionalText(props["value"], nodeId, "value");
      checkOptionalText(props["placeholder"], nodeId, "placeholder");
      checkOptionalBool(props["multiline"], nodeId, "multiline");
      checkOptionalBool(props["dictation"], nodeId, "dictation");
      if (props["maxLength"] !== undefined) {
        const ml = props["maxLength"];
        if (!Number.isInteger(ml) || (ml as number) < 1 || (ml as number) > 4096) {
          fail("INVALID_PROP", `Invalid prop 'maxLength' on node '${nodeId}': must be integer 1..4096`);
        }
      }
      checkOptionalHandler(props["onChange"], nodeId, "onChange");
      checkOptionalHandler(props["onSubmit"], nodeId, "onSubmit");
      break;
    case "Toggle":
      checkOptionalText(props["label"], nodeId, "label");
      if (props["value"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'value' on node '${nodeId}'`);
      }
      if (typeof props["value"] !== "boolean") {
        fail("INVALID_PROP", `Invalid prop 'value' on node '${nodeId}': must be boolean`);
      }
      checkOptionalBool(props["disabled"], nodeId, "disabled");
      checkOptionalHandler(props["onToggle"], nodeId, "onToggle");
      break;
    case "Picker": {
      checkOptionalText(props["label"], nodeId, "label");
      checkOptionalString(props["value"], 256, nodeId, "value");
      const opts = props["options"];
      if (!Array.isArray(opts)) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'options' on node '${nodeId}'`);
      }
      if (opts.length > 100) {
        fail("INVALID_PROP", `Invalid prop 'options' on node '${nodeId}': max 100 options`);
      }
      for (const opt of opts) {
        if (!isPlainObject(opt)) {
          fail("INVALID_PROP", `Invalid prop 'options' on node '${nodeId}': invalid option object`);
        }
        for (const k of Object.keys(opt)) {
          if (k !== "value" && k !== "label") {
            fail("INVALID_PROP", `Invalid prop 'options' on node '${nodeId}': unexpected key '${k}'`);
          }
        }
        if (typeof opt["value"] !== "string" || opt["value"].length > 256) {
          fail("INVALID_PROP", `Invalid prop 'options' on node '${nodeId}': invalid option value`);
        }
        if (typeof opt["label"] !== "string" || opt["label"].length > 4096) {
          fail("INVALID_PROP", `Invalid prop 'options' on node '${nodeId}': invalid option label`);
        }
      }
      checkOptionalHandler(props["onChange"], nodeId, "onChange");
      break;
    }
    case "Slider":
      if (!isFiniteNumber(props["value"])) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'value' on node '${nodeId}'`);
      }
      checkOptionalNumber(props["min"], nodeId, "min");
      checkOptionalNumber(props["max"], nodeId, "max");
      if (props["step"] !== undefined) {
        if (!isFiniteNumber(props["step"]) || (props["step"] as number) <= 0) {
          fail("INVALID_PROP", `Invalid prop 'step' on node '${nodeId}': must be > 0`);
        }
      }
      checkOptionalText(props["label"], nodeId, "label");
      checkOptionalHandler(props["onChange"], nodeId, "onChange");
      break;
    case "Progress":
      checkOptionalRange(props["value"], 0, 1, nodeId, "value");
      checkOptionalText(props["label"], nodeId, "label");
      break;
    case "NavigationLink":
      if (props["label"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'label' on node '${nodeId}'`);
      }
      checkString(props["label"], 4096, nodeId, "label");
      checkOptionalHandler(props["onPress"], nodeId, "onPress");
      break;
    case "Modal":
      if (props["open"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'open' on node '${nodeId}'`);
      }
      if (typeof props["open"] !== "boolean") {
        fail("INVALID_PROP", `Invalid prop 'open' on node '${nodeId}': must be boolean`);
      }
      checkOptionalText(props["title"], nodeId, "title");
      checkOptionalHandler(props["onDismiss"], nodeId, "onDismiss");
      break;
    case "EmptyState":
      if (props["title"] === undefined) {
        fail("MISSING_REQUIRED_PROP", `Missing required prop 'title' on node '${nodeId}'`);
      }
      checkString(props["title"], 4096, nodeId, "title");
      checkOptionalText(props["message"], nodeId, "message");
      checkOptionalString(props["icon"], 64, nodeId, "icon");
      break;
  }
}

export function validateTree(
  rawTree: unknown,
  profile: TreeProfile = "phone",
  opts: { allowUnknownNodeTypes?: boolean } = {},
): TreeValidationResult | TreeValidationFailure {
  try {
    if (!isPlainObject(rawTree)) {
      fail("INVALID_TREE", "UI tree must be an object");
    }
    for (const k of Object.keys(rawTree)) {
      if (k !== "protocol" && k !== "instanceId" && k !== "revision" && k !== "root") {
        fail("INVALID_TREE", `Unexpected property '${k}' on UiTree`);
      }
    }
    if (rawTree["protocol"] !== PROTOCOL_VERSION) {
      fail("UNSUPPORTED_PROTOCOL", `Unsupported UI protocol version: ${String(rawTree["protocol"])}`);
    }
    const instanceId = rawTree["instanceId"];
    if (typeof instanceId !== "string" || instanceId.length === 0 || instanceId.length > 64) {
      fail("INVALID_INSTANCE_ID", `Invalid instanceId: '${String(instanceId)}'`);
    }
    const revision = rawTree["revision"];
    if (typeof revision !== "number" || !Number.isInteger(revision) || revision < 0) {
      fail("NEGATIVE_REVISION", `Revision must be a non-negative integer, got ${String(revision)}`);
    }

    const maxBytes = profile === "watch" ? WATCH_MAX_TREE_BYTES : PHONE_MAX_TREE_BYTES;
    const maxNodes = profile === "watch" ? WATCH_MAX_NODES : PHONE_MAX_NODES;

    const serialized = JSON.stringify(rawTree);
    const byteCount = encoder.encode(serialized).byteLength;
    if (byteCount > maxBytes) {
      fail("PAYLOAD_TOO_LARGE", `UI tree serialized size ${byteCount} exceeds limit ${maxBytes}`);
    }

    const seenIds = new Set<string>();
    let totalNodes = 0;

    function visitNode(rawNode: unknown, depth: number): UiNode {
      if (depth > MAX_TREE_DEPTH) {
        fail("MAX_DEPTH_EXCEEDED", `UI tree depth ${depth} exceeds limit ${MAX_TREE_DEPTH}`);
      }
      totalNodes += 1;
      if (totalNodes > maxNodes) {
        fail("MAX_NODES_EXCEEDED", `UI tree node count ${totalNodes} exceeds limit ${maxNodes}`);
      }
      if (!isPlainObject(rawNode)) {
        fail("INVALID_NODE", "UI node must be an object");
      }
      for (const k of Object.keys(rawNode)) {
        if (k !== "id" && k !== "type" && k !== "props" && k !== "children") {
          fail("INVALID_NODE", `Unexpected property '${k}' on UI node`);
        }
      }
      const id = rawNode["id"];
      if (typeof id !== "string" || !ID_RE.test(id)) {
        fail("INVALID_NODE_ID", `Invalid node id: '${String(id)}'`);
      }
      if (seenIds.has(id)) {
        fail("DUPLICATE_NODE_ID", `Duplicate node id: '${id}'`);
      }
      seenIds.add(id);

      const type = rawNode["type"];
      if (typeof type !== "string") {
        fail("UNKNOWN_NODE_TYPE", `Invalid UI node type: '${String(type)}'`);
      }
      if (!KNOWN_NODE_TYPES.has(type)) {
        if (!opts.allowUnknownNodeTypes) {
          fail("UNKNOWN_NODE_TYPE", `Unknown UI node type: '${type}'`);
        }
      }

      const props = rawNode["props"];
      if (!isPlainObject(props)) {
        fail("INVALID_PROP", `Node '${id}' props must be an object`);
      }
      const children = rawNode["children"];
      if (!Array.isArray(children)) {
        fail("INVALID_NODE", `Node '${id}' children must be an array`);
      }
      if (children.length > MAX_CHILDREN_PER_NODE) {
        fail("TOO_MANY_CHILDREN", `Node '${id}' has ${children.length} children (limit ${MAX_CHILDREN_PER_NODE})`);
      }
      if (LEAF_TYPES.has(type) && children.length > 0) {
        fail("LEAF_NODE_HAS_CHILDREN", `Leaf node '${id}' of type '${type}' cannot have children`);
      }

      if (KNOWN_NODE_TYPES.has(type)) {
        validateNodeProps(props, id, type);
      } else {
        validateCommonProps(props, id);
      }

      const validatedChildren = children.map((child) => visitNode(child, depth + 1));
      return {
        id,
        type,
        props,
        children: validatedChildren,
      };
    }

    const root = visitNode(rawTree["root"], 1);
    return {
      ok: true,
      tree: {
        protocol: PROTOCOL_VERSION,
        instanceId,
        revision,
        root,
      },
      nodeCount: totalNodes,
      byteCount,
    };
  } catch (err) {
    if (err instanceof TreeValidationError) {
      return { ok: false, code: err.code, error: err.message };
    }
    return {
      ok: false,
      code: "INVALID_TREE",
      error: err instanceof Error ? err.message : String(err),
    };
  }
}
