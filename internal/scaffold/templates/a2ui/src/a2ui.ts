/**
 * A2UI v1.0 -> Smush UI translator for the a2ui starter (EX-01, AC-24).
 *
 * An A2UI message is a *flat* list of declarative components (`agent_to_renderer.json`,
 * v1.0: one component with `id: "root"`, children referenced by id, values bound to a
 * data model with `{"@path": "/pointer"}`). This module renders the Smush-supported
 * subset of the A2UI Basic Catalog as Smush UI nodes. Four rules, all fail-closed:
 *
 * 1. **declarative only** — `@call`/`functionCall`, `on*` handler props, `script`, HTML,
 *    URL and local-resource keys are refused; nothing is compiled or eval'd;
 * 2. **budgeted** — one version tag, depth <= 16, <= 500 payload JSON nodes, <= 500
 *    emitted UI nodes, every string <= 4 KiB;
 * 3. **explicit** — a component outside the subset becomes a visible
 *    `Unsupported component: <name>` line, dropped props are recorded in the report;
 * 4. **unprivileged** — bindings read/write in-memory local state only and actions only
 *    dispatch to handler names the *app* registered; no capability is ever requested.
 *
 * Spec: https://a2ui.org/specification/v1.0-a2ui/ (README.md records the version and URL).
 */
import { node } from '@smush/ui';
import type { Child, Props, VNode } from '@smush/ui';

/** The only payload version this starter renders. */
export const A2UI_VERSION = '1.0';
/** A2UI v1.0 Basic Catalog id: the component names below come from this catalog. */
export const BASIC_CATALOG_ID = 'https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json';
/** Reserved root component id. */
export const ROOT_ID = 'root';

/** Translator budgets (tighter than the Smush wire budgets of depth 32 / 500 nodes). */
export const MAX_DEPTH = 16;
export const MAX_NODES = 500;
export const MAX_STRING_BYTES = 4096;

/** A2UI Basic Catalog components rendered by this starter. */
export const SUPPORTED_COMPONENTS: readonly string[] = ['Text', 'Column', 'Row', 'Card', 'List', 'Divider', 'TextField', 'Button'];

/** Payload keys that would smuggle executable or networked behaviour into a declarative UI. */
const FORBIDDEN_KEYS: readonly RegExp[] = [
  /^on[a-z]/i, // onClick, onSubmit, onload, …
  /^(script\w*|html\w*|innerhtml|outerhtml|srcdoc|style|css)$/i, // script, scripts, scriptUrl, innerHTML
  /^(url\w*|uri|href|src\w*|source|link|template|frame|iframe)$/i, // where a declarative UI has no business pointing
  /^(import|require|eval\w*|exec\w*|code|expr\w*|fn|fun|func\w*|call\w*|handler\w*|callback\w*|fetch\w*|websocket)$/i,
  /^(constructor|prototype|__proto__)$/, // prototype-pollution keys survive JSON.parse as own properties
];

/** Payload strings naming a script or local-resource scheme are refused outright. */
const FORBIDDEN_VALUE = /^\s*(javascript|vbscript|data|blob|file|view-source)\s*:/i;
const FORBIDDEN_MARKER = /(<\s*script|\beval\s*\(|\bnew\s+Function\s*\()/i;

/** Property allowlist per supported component (unknown props are ignored and recorded). */
const ALLOWED_PROPS: Record<string, readonly string[]> = {
  Text: ['text', 'variant'],
  Column: ['children', 'justify', 'align', 'weight'],
  Row: ['children', 'justify', 'align', 'weight'],
  Card: ['child', 'weight'],
  List: ['children', 'direction', 'align', 'weight'],
  Divider: ['axis', 'weight'],
  TextField: ['label', 'value', 'placeholder', 'variant'],
  Button: ['child', 'variant', 'action'],
};

/** Envelope keys every v1.0 component may carry. */
const ENVELOPE_KEYS: readonly string[] = ['id', 'component', '@catalogId', '@accessibility', '@metadata'];

/** Component id / action name alphabet — the same shape the Smush ui-tree wire schema wants. */
const ID_RE = /^[A-Za-z0-9_.:-]{1,64}$/;
/** Data binding path: an absolute RFC 6901 pointer into the local data model. */
const PATH_RE = /^\/[A-Za-z0-9_\-/]{1,126}$/;

/** Stable error codes so the app and the tests can branch on the reason. */
export type A2uiErrorCode = 'version' | 'shape' | 'budget' | 'unsafe' | 'reference';

export class A2uiError extends Error {
  readonly code: A2uiErrorCode;

  constructor(code: A2uiErrorCode, message: string) {
    super(message);
    this.name = 'A2uiError';
    this.code = code;
  }
}

/** The only side effects a payload may cause: local state, and app-registered local actions. */
export interface A2uiHost {
  /** Current value of a data-model path, from local state (never a capability call). */
  read(path: string): string;
  /** Store a value at a data-model path in local state. */
  write(path: string, value: string): void;
  /** Run an action the app itself implements. */
  dispatch(name: string, context: Record<string, unknown>): void;
  /** True when the app registered this action name locally. */
  handles(name: string): boolean;
}

export interface TranslateOptions {
  /** Title for the wrapping `Screen` node (default: "Assistant"). */
  title?: string;
}

export interface TranslateReport {
  surfaceId: string;
  /** Components rendered as `Unsupported component: …`, as `<Component>:<id>`. */
  unsupported: string[];
  /** Things that were not rendered, as `<kind>:<detail>`: unknown props, orphans, templates. */
  ignored: string[];
  /** JSON nodes counted in the payload (budget evidence). */
  payloadNodes: number;
  /** Smush nodes emitted. */
  nodes: number;
  /** Deepest emitted component nesting. */
  depth: number;
}

export interface TranslateResult {
  root: VNode;
  report: TranslateReport;
}

/** UTF-8 byte length without TextEncoder (the guest has neither Node nor DOM globals). */
export function utf8Bytes(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && i + 1 < value.length) {
      bytes += 4;
      i += 1;
    } else bytes += 3;
  }
  return bytes;
}

/**
 * UTF-8 truncate to at most `limit` bytes, never splitting a surrogate pair.
 * The guest has no TextEncoder, so the length is computed by hand.
 */
export function clampBytes(value: string, limit = MAX_STRING_BYTES): string {
  if (utf8Bytes(value) <= limit) return value;
  let bytes = 0;
  let index = 0;
  while (index < value.length) {
    const code = value.charCodeAt(index);
    const size = code >= 0xd800 && code <= 0xdbff && index + 1 < value.length ? 4 : code >= 0x800 ? 3 : code >= 0x80 ? 2 : 1;
    if (bytes + size > limit) break;
    bytes += size;
    index += size === 4 ? 2 : 1;
  }
  return value.slice(0, index);
}

interface Component {
  readonly id: string;
  readonly name: string;
  readonly props: Record<string, unknown>;
}

interface Message {
  surfaceId: string;
  catalogId: string | undefined;
  components: Map<string, Component>;
  orphans: string[];
  dataModel: Record<string, unknown>;
}

interface Walk {
  readonly message: Message;
  readonly host: A2uiHost;
  readonly report: TranslateReport;
  /** Component ids on the current path: seeing one twice is a cycle. */
  readonly path: Set<string>;
  nodes: number;
  depth: number;
}

/**
 * Validate a parsed A2UI message and translate it into a Smush `Screen` tree.
 * Throws `A2uiError` (rendering nothing) when the payload is unsafe, malformed or over
 * budget; components outside the supported subset become visible placeholders instead.
 */
export function translate(payload: unknown, host: A2uiHost, options: TranslateOptions = {}): TranslateResult {
  const payloadNodes = scan(payload, 1, { count: 0 });
  const message = readMessage(payload);
  const report: TranslateReport = { surfaceId: message.surfaceId, unsupported: [], ignored: [], payloadNodes, nodes: 0, depth: 0 };
  const walk: Walk = { message, host, report, path: new Set<string>([ROOT_ID]), nodes: 0, depth: 0 };
  const children = buildComponent(ROOT_ID, 1, walk);
  for (const id of message.orphans) report.ignored.push(`orphan:${id}`);
  report.nodes = walk.nodes;
  report.depth = walk.depth;
  return { root: node('Screen', { title: options.title ?? 'Assistant', testId: 'screen' }, children), report };
}

/** Convenience: parse a JSON document and translate it. */
export function translateJson(text: string, host: A2uiHost, options: TranslateOptions = {}): TranslateResult {
  let payload: unknown;
  try {
    payload = JSON.parse(text) as unknown;
  } catch (err) {
    throw new A2uiError('shape', `payload is not valid JSON: ${err instanceof Error ? err.message : String(err)}`);
  }
  if (payload === null || typeof payload !== 'object' || Array.isArray(payload)) {
    throw new A2uiError('shape', 'payload must be a JSON object');
  }
  return translate(payload, host, options);
}

/* -------------------------------------------------------------------------- rendering */

function buildComponent(id: string, depth: number, walk: Walk): Child[] {
  const component = walk.message.components.get(id);
  if (component === undefined) {
    throw new A2uiError('reference', `component id "${id}" is referenced but never declared`);
  }
  if (depth > MAX_DEPTH) {
    throw new A2uiError('budget', `component nesting exceeds the depth budget of ${MAX_DEPTH} at "${id}"`);
  }
  walk.depth = Math.max(walk.depth, depth);
  walk.nodes += 1;
  if (walk.nodes > MAX_NODES) throw new A2uiError('budget', `rendered tree exceeds ${MAX_NODES} nodes`);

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
    case 'Text':
      return [node('Text', { text: resolveString(component.props['text'], walk), key: id, testId: id, ...common, ...textStyle(component.props['variant']) })];
    case 'Column':
    case 'Row':
      return [
        node(
          component.name === 'Column' ? 'VStack' : 'HStack',
          { spacing: 8, alignment: align(component.props['align']), key: id, testId: id, ...common },
          childrenOf(component, depth, walk),
        ),
      ];
    case 'Card': {
      const single = component.props['child'];
      if (typeof single !== 'string') {
        throw new A2uiError('shape', `Card "${id}" must carry a single "child" component id (A2UI v1.0 Basic Catalog)`);
      }
      return [
        node(
          'VStack',
          { spacing: 8, key: id, testId: id, style: { padding: 12, cornerRadius: 12, background: 'surface' }, ...common },
          childOf(component, [single], depth, walk),
        ),
      ];
    }
    case 'List':
      return [node('List', { key: id, testId: id, ...common }, childrenOf(component, depth, walk))];
    case 'Divider':
      return [node('Divider', { key: id, testId: id, ...common })];
    case 'TextField':
      return [node('TextInput', textFieldProps(component, id, walk, common))];
    case 'Button':
      return buttonNode(component, id, walk);
    default:
      throw new A2uiError('shape', `component "${component.name}" has no translation`); // unreachable
  }
}

/** `children` of a container: a static id list, or a visible note for a data-bound template. */
function childrenOf(component: Component, depth: number, walk: Walk): Child[] {
  const value = component.props['children'];
  if (value === undefined) return [];
  if (!Array.isArray(value)) {
    walk.report.ignored.push(`children.template:${component.id}`);
    return [
      node('Text', {
        text: 'Unsupported component: dynamic list template',
        key: `${component.id}-tpl`,
        testId: `${component.id}-tpl`,
        style: { fontSize: 'caption', color: 'muted' },
      }),
    ];
  }
  return childOf(component, value as readonly unknown[], depth, walk);
}

/** Resolve component references (one id or a list of ids) under the cycle/depth guards. */
function childOf(component: Component, refs: readonly unknown[], depth: number, walk: Walk): Child[] {
  const out: Child[] = [];
  for (const [index, ref] of refs.entries()) {
    if (typeof ref !== 'string') {
      throw new A2uiError('shape', `component "${component.id}" child #${String(index)} is not a component id`);
    }
    if (walk.path.has(ref)) throw new A2uiError('reference', `component reference cycle at "${ref}"`);
    walk.path.add(ref);
    try {
      out.push(...buildComponent(ref, depth + 1, walk));
    } finally {
      walk.path.delete(ref);
    }
  }
  return out;
}

function textFieldProps(component: Component, id: string, walk: Walk, common: Props): Props {
  const props: Props = { key: id, testId: id, ...common };
  const placeholder = component.props['placeholder'];
  const label = component.props['label'];
  if (typeof placeholder === 'string') props['placeholder'] = placeholder;
  else if (typeof label === 'string') props['placeholder'] = label;

  const bound = pointer(component.props['value']);
  const raw = component.props['value'];
  if (bound === undefined) {
    if (typeof raw === 'string') props['value'] = raw;
    else if (raw !== undefined) throw new A2uiError('shape', `TextField "${id}" needs a string value or a {"@path": …} binding`);
    return props; // unbound: a static field, so no change handler at all
  }
  props['value'] = walk.host.read(bound);
  props['onChange'] = (event?: { value?: string | number | boolean }) => {
    walk.host.write(bound, typeof event?.value === 'string' ? event.value : String(event?.value ?? ''));
  };
  return props;
}

function buttonNode(component: Component, id: string, walk: Walk): Child[] {
  const action = component.props['action'];
  if (action !== null && typeof action === 'object' && 'functionCall' in (action as Record<string, unknown>)) {
    throw new A2uiError('unsafe', `Button "${id}" asks for a functionCall; this renderer never executes functions`);
  }
  const event = action === null || typeof action !== 'object' ? undefined : (action as Record<string, unknown>)['event'];
  const shape = event === null || typeof event !== 'object' ? undefined : (event as Record<string, unknown>);
  const name = typeof shape?.['name'] === 'string' ? shape['name'] : undefined;
  if (name === undefined || !ID_RE.test(name)) {
    throw new A2uiError('shape', `Button "${id}" needs action.event.name as a simple identifier`);
  }
  const ref = component.props['child'];
  const label = typeof ref === 'string' ? childText(ref, walk) : undefined;
  const props: Props = { key: id, testId: id, label: label ?? name };
  if (component.props['variant'] === 'primary') props['role'] = 'primary';
  if (!walk.host.handles(name)) {
    walk.report.ignored.push(`action:${name}:${id}`);
    props['disabled'] = true; // visible, and it reaches nothing the app did not register itself
    return [node('Button', props)];
  }
  const context = shape?.['context'];
  props['onPress'] = () => {
    const resolved: Record<string, unknown> = {};
    if (context !== null && typeof context === 'object') {
      for (const [key, raw] of Object.entries(context as Record<string, unknown>)) {
        const path = pointer(raw);
        resolved[key] = path === undefined ? raw : walk.host.read(path);
      }
    }
    walk.host.dispatch(name, resolved);
  };
  return [node('Button', props)];
}

/**
 * Refusal of a component outside the rendered subset: the `unsupported` entry plus an
 * `unsupported-child` entry for everything that hung beneath it. Shared by the placeholder
 * path in `buildComponent` and by a Button child, which is never built as its own node.
 */
function recordUnsupported(component: Component, walk: Walk): void {
  walk.report.unsupported.push(`${component.name}:${component.id}`);
  for (const ref of references(component)) walk.report.ignored.push(`unsupported-child:${component.id}->${ref}`);
}

/** The visible fallback every unsupported component gets. */
function placeholderText(name: string): string {
  return `Unsupported component: ${name}`;
}

function placeholderNode(name: string, id: string): VNode {
  return node('Text', {
    text: placeholderText(name),
    key: id,
    testId: id,
    style: { fontSize: 'caption', color: 'muted' },
  });
}

/**
 * Label text of a Button's child component (only Text children yield a label). An unsupported
 * child is refused exactly like a standalone one — recorded, with its own children recorded —
 * and the fallback line becomes the button's label, since a Button renders a label, not
 * children. Nothing an agent pointed at disappears without an entry in the report.
 */
function childText(id: string, walk: Walk): string | undefined {
  const component = walk.message.components.get(id);
  if (component === undefined) throw new A2uiError('reference', `button child "${id}" is never declared`);
  if (!SUPPORTED_COMPONENTS.includes(component.name)) {
    recordUnsupported(component, walk);
    return placeholderText(component.name);
  }
  if (component.name !== 'Text') return undefined;
  return resolveString(component.props['text'], walk);
}

function textStyle(variant: unknown): Props {
  if (variant === 'caption') return { style: { fontSize: 'caption', color: 'textSecondary' } };
  if (variant === 'title' || variant === 'headline') return { style: { fontSize: 'headline' } };
  return {};
}

function align(value: unknown): 'leading' | 'center' | 'trailing' | 'stretch' {
  if (value === 'center') return 'center';
  if (value === 'end') return 'trailing';
  if (value === 'stretch') return 'stretch';
  return 'leading';
}

function accessibility(component: Component, walk: Walk, id: string): Props {
  const a11y = component.props['@accessibility'];
  if (a11y === null || typeof a11y !== 'object') return {};
  const props: Props = {};
  for (const [key, value] of Object.entries(a11y as Record<string, unknown>)) {
    if (key === 'label' && typeof value === 'string') props['accessibilityLabel'] = value;
    else if (key === 'description' && typeof value === 'string') props['accessibilityHint'] = value;
    else walk.report.ignored.push(`accessibility:${component.name}.${key}:${id}`);
  }
  return props;
}

/** Literal string of a DynamicString; `{"@path": …}` is read from local state. */
function resolveString(value: unknown, walk: Walk): string {
  if (typeof value === 'string') return value;
  const path = pointer(value);
  if (path !== undefined) return walk.host.read(path);
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  throw new A2uiError('shape', 'Text needs a string literal or a {"@path": …} data binding');
}

/** `{"@path": "/a/b"}` -> "/a/b"; `{"@call": …}` is refused; anything else -> undefined. */
function pointer(value: unknown): string | undefined {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return undefined;
  const record = value as Record<string, unknown>;
  if ('@call' in record) throw new A2uiError('unsafe', 'function calls (@call) are never executed by this renderer');
  const path = record['@path'];
  if (typeof path !== 'string') return undefined;
  if (!PATH_RE.test(path)) throw new A2uiError('shape', `data binding path "${path}" is not a simple absolute pointer`);
  return path;
}

/* -------------------------------------------------------------------------- validation */

interface Budget {
  count: number;
}

/** Deep pre-check of the raw payload: budgets and the dangerous key/value denylists. */
function scan(value: unknown, depth: number, budget: Budget): number {
  if (depth > MAX_DEPTH) throw new A2uiError('budget', `payload nesting exceeds the depth budget of ${MAX_DEPTH}`);
  budget.count += 1;
  if (budget.count > MAX_NODES) throw new A2uiError('budget', `payload exceeds ${MAX_NODES} JSON nodes`);
  if (typeof value === 'string') {
    if (utf8Bytes(value) > MAX_STRING_BYTES) throw new A2uiError('budget', `a payload string exceeds ${MAX_STRING_BYTES} bytes`);
    if (FORBIDDEN_VALUE.test(value) || FORBIDDEN_MARKER.test(value)) {
      throw new A2uiError('unsafe', 'payload text contains a script or local-resource scheme');
    }
    return budget.count;
  }
  if (value === null || typeof value !== 'object') return budget.count;
  if (Array.isArray(value)) {
    for (const item of value) scan(item, depth + 1, budget);
    return budget.count;
  }
  for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
    for (const pattern of FORBIDDEN_KEYS) {
      if (pattern.test(key)) {
        throw new A2uiError('unsafe', `payload key "${key}" has no place in a declarative A2UI interface`);
      }
    }
    scan(item, depth + 1, budget);
  }
  return budget.count;
}

/** Accept a `createSurface`/`updateComponents` message and index its flat component list. */
function readMessage(payload: unknown): Message {
  const record = payload as Record<string, unknown>;
  if (record['version'] !== A2UI_VERSION) {
    throw new A2uiError('version', `payload version must be "${A2UI_VERSION}", got ${JSON.stringify(record['version'] ?? null)}`);
  }
  const body = asRecord(record['createSurface']) ?? asRecord(record['updateComponents']);
  if (body === undefined) throw new A2uiError('shape', 'payload must be a createSurface or updateComponents message');
  for (const key of Object.keys(body)) {
    if (!['surfaceId', 'catalogId', 'sendDataModel', 'components', 'dataModel', 'metadata'].includes(key)) {
      throw new A2uiError('shape', `unexpected surface field "${key}"`);
    }
  }
  const surfaceId = body['surfaceId'];
  if (typeof surfaceId !== 'string' || !ID_RE.test(surfaceId)) throw new A2uiError('shape', 'surfaceId must be a simple id');
  const raw = body['components'];
  if (!Array.isArray(raw) || raw.length === 0) throw new A2uiError('shape', 'components must be a non-empty array');

  const components = new Map<string, Component>();
  for (const item of raw) {
    const definition = asRecord(item);
    if (definition === undefined) throw new A2uiError('shape', 'every component must be an object');
    const id = definition['id'];
    const name = definition['component'];
    if (typeof id !== 'string' || !ID_RE.test(id)) throw new A2uiError('shape', 'every component needs a simple string id');
    if (typeof name !== 'string' || name.length === 0) throw new A2uiError('shape', `component "${id}" needs a component name`);
    if (name === 'Surface') throw new A2uiError('unsafe', 'the reserved Surface component may not be sent by an agent');
    if (components.has(id)) throw new A2uiError('shape', `duplicate component id "${id}"`);
    components.set(id, { id, name, props: definition });
  }
  if (!components.has(ROOT_ID)) throw new A2uiError('reference', 'the surface must declare a component with id "root"');

  const reachable = reachableFrom(ROOT_ID, components);
  const orphans: string[] = [];
  for (const id of [...components.keys()]) {
    if (!reachable.has(id)) {
      components.delete(id); // never rendered; reported as dropped rather than quietly hidden
      orphans.push(id);
    }
  }
  return {
    surfaceId,
    catalogId: typeof body['catalogId'] === 'string' ? body['catalogId'] : undefined,
    components,
    orphans,
    dataModel: asRecord(body['dataModel']) ?? {},
  };
}

function reachableFrom(rootId: string, components: Map<string, Component>): Set<string> {
  const seen = new Set<string>();
  const stack = [rootId];
  while (stack.length > 0) {
    const id = stack.pop() as string;
    if (seen.has(id)) continue;
    const component = components.get(id);
    if (component === undefined) continue;
    seen.add(id);
    for (const ref of references(component)) stack.push(ref);
  }
  return seen;
}

/** Component ids a definition points at (`child`, or a static `children` id list). */
function references(component: Component): string[] {
  const out: string[] = [];
  const single = component.props['child'];
  if (typeof single === 'string') out.push(single);
  const list = component.props['children'];
  if (Array.isArray(list)) {
    for (const ref of list) if (typeof ref === 'string') out.push(ref);
  }
  return out;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/* -------------------------------------------------------------------------- local state */

/**
 * In-memory data model for one surface, seeded from the payload's own `dataModel`.
 * Only scalar leaves are addressable, so a binding can never hand the app an object,
 * an array or anything that did not come from the payload itself.
 */
export interface LocalStore extends A2uiHost {
  /** Current local values (tests and the preview read this). */
  values(): Record<string, string>;
  /** Action names the app registered locally. */
  actions(): string[];
}

export function createStore(
  dataModel: Record<string, unknown> | undefined,
  options: { actions?: Record<string, (context: Record<string, unknown>) => void | Promise<void>> } = {},
): LocalStore {
  const values = new Map<string, string>();
  if (dataModel !== undefined) seed(values, dataModel, '');
  const handlers = new Map(Object.entries(options.actions ?? {}));
  return {
    read: (path: string) => values.get(path) ?? '',
    write: (path: string, value: string) => {
      values.set(path, clampBytes(value));
    },
    dispatch: (name: string, context: Record<string, unknown>) => {
      handlers.get(name)?.(context);
    },
    handles: (name: string) => handlers.has(name),
    values: () => Object.fromEntries(values),
    actions: () => [...handlers.keys()],
  };
}

function seed(out: Map<string, string>, value: unknown, prefix: string): void {
  if (out.size >= MAX_NODES) return;
  if (value === null || typeof value !== 'object') return;
  for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
    const path = `${prefix}/${key}`;
    if (!PATH_RE.test(path)) continue;
    if (typeof item === 'string') out.set(path, clampBytes(item));
    else if (typeof item === 'number' || typeof item === 'boolean') out.set(path, String(item));
    else if (item !== null && typeof item === 'object') seed(out, item, path);
  }
}
