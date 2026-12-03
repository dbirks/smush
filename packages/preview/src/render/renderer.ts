import type {
  PreviewManifest,
  PreviewProfile,
  UiEvent,
  UiNode,
  UiStyle,
  UiTree,
} from "../protocol/types.js";
import { applyBannerProfile, createBanner } from "./chrome.js";
import { PREVIEW_STYLES } from "./styles.js";

const COLOR_TOKEN_VAR: Record<string, string> = {
  primary: "var(--primary)",
  secondary: "var(--secondary)",
  accent: "var(--accent)",
  danger: "var(--danger)",
  success: "var(--success)",
  warning: "var(--warning)",
  muted: "var(--muted)",
  background: "var(--background)",
  surface: "var(--surface)",
  text: "var(--text)",
  textSecondary: "var(--textSecondary)",
};

const FONT_SIZE_MAP: Record<string, string> = {
  caption: "11px",
  footnote: "12px",
  body: "15px",
  headline: "17px",
  title: "22px",
  largeTitle: "28px",
};

const FONT_WEIGHT_MAP: Record<string, string> = {
  regular: "400",
  medium: "500",
  semibold: "600",
  bold: "700",
};

const ICON_GLYPHS: Record<string, string> = {
  mic: "🎤",
  check: "✓",
  close: "✕",
  plus: "+",
  minus: "−",
  trash: "🗑",
  gear: "⚙",
  back: "‹",
  forward: "›",
  home: "⌂",
  list: "☰",
  star: "★",
  heart: "♥",
  info: "ℹ",
  warning: "⚠",
  error: "⊗",
  refresh: "↻",
  send: "➤",
  search: "🔍",
  play: "▶",
  pause: "⏸",
  stop: "■",
  cloud: "☁",
  "cloud-off": "☁✕",
  lock: "🔒",
  unlock: "🔓",
  user: "👤",
  bolt: "⚡",
  clock: "🕒",
};

function resolveColor(c: unknown): string | undefined {
  if (typeof c !== "string") return undefined;
  return COLOR_TOKEN_VAR[c] ?? c;
}

function mapAlign(a: unknown): string {
  switch (a) {
    case "leading":
    case "top":
      return "flex-start";
    case "trailing":
    case "bottom":
      return "flex-end";
    case "center":
      return "center";
    case "stretch":
      return "stretch";
    default:
      return "stretch";
  }
}

function applyCommonProps(el: HTMLElement, node: UiNode): void {
  el.dataset["smushId"] = node.id;
  el.dataset["smushType"] = node.type;

  const props = node.props;
  if (typeof props["testId"] === "string") {
    el.dataset["testid"] = props["testId"];
  }
  if (typeof props["accessibilityLabel"] === "string") {
    el.setAttribute("aria-label", props["accessibilityLabel"]);
  }
  if (typeof props["accessibilityHint"] === "string") {
    el.title = props["accessibilityHint"];
  }
  if (props["hidden"] === true) {
    el.style.display = "none";
  }

  const style = props["style"] as UiStyle | undefined;
  if (!style || typeof style !== "object") return;

  const color = resolveColor(style.color);
  if (color) el.style.color = color;
  const bg = resolveColor(style.background);
  if (bg) el.style.backgroundColor = bg;
  if (typeof style.padding === "number") el.style.padding = `${style.padding}px`;
  if (typeof style.paddingH === "number") {
    el.style.paddingLeft = `${style.paddingH}px`;
    el.style.paddingRight = `${style.paddingH}px`;
  }
  if (typeof style.paddingV === "number") {
    el.style.paddingTop = `${style.paddingV}px`;
    el.style.paddingBottom = `${style.paddingV}px`;
  }
  if (typeof style.cornerRadius === "number") el.style.borderRadius = `${style.cornerRadius}px`;
  if (style.fontSize && FONT_SIZE_MAP[style.fontSize]) {
    el.style.fontSize = FONT_SIZE_MAP[style.fontSize]!;
  }
  if (style.fontWeight && FONT_WEIGHT_MAP[style.fontWeight]) {
    el.style.fontWeight = FONT_WEIGHT_MAP[style.fontWeight]!;
  }
  if (style.textAlign === "leading") el.style.textAlign = "left";
  if (style.textAlign === "center") el.style.textAlign = "center";
  if (style.textAlign === "trailing") el.style.textAlign = "right";
  if (typeof style.flex === "number") el.style.flex = `${style.flex}`;
  if (style.align) el.style.alignSelf = mapAlign(style.align);
  if (typeof style.opacity === "number") el.style.opacity = String(style.opacity);
}

export interface RendererOptions {
  document: Document;
  container: HTMLElement;
  profile: PreviewProfile;
  manifest?: PreviewManifest;
  onEvent: (event: UiEvent) => void;
}

export class PreviewRenderer {
  private readonly doc: Document;
  private readonly container: HTMLElement;
  private readonly onEvent: (event: UiEvent) => void;
  private profile: PreviewProfile;
  private manifest: PreviewManifest;

  private bezelEl!: HTMLElement;
  private screenEl!: HTMLElement;
  private viewportEl!: HTMLElement;
  private bannerEl!: HTMLElement;
  private nodeElements = new Map<string, HTMLElement>();
  private currentTree: UiTree | null = null;
  private pulseTimer: ReturnType<typeof setTimeout> | null = null;

  constructor(options: RendererOptions) {
    this.doc = options.document;
    this.container = options.container;
    this.profile = options.profile;
    this.manifest = options.manifest ?? {};
    this.onEvent = options.onEvent;
    this.mountShell();
  }

  private ensureStyles(): void {
    const styleId = "smush-preview-styles";
    if (!this.doc.getElementById(styleId) && this.doc.head) {
      const style = this.doc.createElement("style");
      style.id = styleId;
      style.textContent = PREVIEW_STYLES;
      this.doc.head.appendChild(style);
    }
  }

  private mountShell(): void {
    this.ensureStyles();
    this.container.textContent = "";

    this.bannerEl = createBanner(this.doc);

    this.bezelEl = this.doc.createElement("div");
    this.bezelEl.className = "smush-device-bezel";
    this.bezelEl.dataset["profile"] = this.profile;

    this.screenEl = this.doc.createElement("div");
    this.screenEl.className = "smush-device-screen";
    this.screenEl.dataset["profile"] = this.profile;

    this.viewportEl = this.doc.createElement("div");
    this.viewportEl.className = "smush-screen-viewport";

    const waiting = this.doc.createElement("div");
    waiting.className = "smush-waiting-state";
    waiting.textContent = "Ready — waiting for app bundle";
    this.viewportEl.appendChild(waiting);

    this.screenEl.appendChild(this.viewportEl);
    this.bezelEl.appendChild(this.screenEl);
    this.container.appendChild(this.bezelEl);
    this.applyChromeLayout();
  }

  /** Re-anchor / re-label the W-02 badge for the current profile. */
  private applyChromeLayout(): void {
    applyBannerProfile(this.bannerEl, this.profile, {
      container: this.container,
      screen: this.screenEl,
      bezel: this.bezelEl,
      viewport: this.viewportEl,
    });
  }

  setProfile(profile: PreviewProfile, manifest?: PreviewManifest): void {
    this.profile = profile;
    if (manifest) this.manifest = manifest;
    this.bezelEl.dataset["profile"] = profile;
    this.screenEl.dataset["profile"] = profile;
    this.applyChromeLayout();
  }

  triggerHapticPulse(): void {
    this.bezelEl.classList.add("smush-haptic-pulse");
    if (this.pulseTimer) clearTimeout(this.pulseTimer);
    this.pulseTimer = setTimeout(() => {
      this.bezelEl.classList.remove("smush-haptic-pulse");
      this.pulseTimer = null;
    }, 180);
  }

  getElementByNodeId(nodeId: string): HTMLElement | null {
    return this.nodeElements.get(nodeId) ?? null;
  }

  getCurrentTree(): UiTree | null {
    return this.currentTree;
  }

  renderTree(tree: UiTree): void {
    this.currentTree = tree;
    this.nodeElements.clear();
    this.viewportEl.textContent = "";
    const dom = this.renderNode(tree.root, tree.instanceId, tree.revision);
    this.viewportEl.appendChild(dom);
  }

  renderDiagnostic(title: string, message: string): void {
    this.nodeElements.clear();
    this.viewportEl.textContent = "";
    const panel = this.doc.createElement("div");
    panel.className = "smush-diagnostic-panel";
    panel.setAttribute("role", "alert");
    panel.textContent = `${title}\n${message}`;
    this.viewportEl.appendChild(panel);
  }

  renderWaiting(message = "Ready — waiting for app bundle"): void {
    this.currentTree = null;
    this.nodeElements.clear();
    this.viewportEl.textContent = "";
    const waiting = this.doc.createElement("div");
    waiting.className = "smush-waiting-state";
    waiting.textContent = message;
    this.viewportEl.appendChild(waiting);
  }

  private emit(
    instanceId: string,
    revision: number,
    nodeId: string,
    eventType: UiEvent["eventType"],
    handlerId: unknown,
    payload?: UiEvent["payload"],
  ): void {
    if (typeof handlerId !== "string") return;
    this.onEvent({
      instanceId,
      revision,
      nodeId,
      eventType,
      handlerId,
      ...(payload !== undefined ? { payload } : {}),
    });
  }

  private renderNode(node: UiNode, instanceId: string, revision: number): HTMLElement {
    const el = this.createNodeElement(node, instanceId, revision);
    applyCommonProps(el, node);
    this.nodeElements.set(node.id, el);
    return el;
  }

  private appendChildren(parent: HTMLElement, children: UiNode[], instanceId: string, revision: number): void {
    for (const child of children) {
      parent.appendChild(this.renderNode(child, instanceId, revision));
    }
  }

  private createNodeElement(node: UiNode, instanceId: string, revision: number): HTMLElement {
    const props = node.props;

    switch (node.type) {
      case "Screen": {
        const el = this.doc.createElement("div");
        el.className = "smush-node-Screen";
        if (typeof props["title"] === "string" && props["title"].length > 0) {
          const header = this.doc.createElement("div");
          header.className = "smush-screen-title";
          header.textContent = props["title"];
          el.appendChild(header);
        }
        this.appendChildren(el, node.children, instanceId, revision);
        return el;
      }

      case "VStack":
      case "HStack":
      case "ZStack": {
        const el = this.doc.createElement("div");
        el.className = `smush-node-${node.type}`;
        if (typeof props["spacing"] === "number") {
          el.style.gap = `${props["spacing"]}px`;
        }
        if (props["alignment"] !== undefined && node.type !== "ZStack") {
          el.style.alignItems = mapAlign(props["alignment"]);
        }
        this.appendChildren(el, node.children, instanceId, revision);
        return el;
      }

      case "ScrollView": {
        const el = this.doc.createElement("div");
        el.className = "smush-node-ScrollView";
        if (props["axis"] === "horizontal") {
          el.style.overflowX = "auto";
          el.style.overflowY = "hidden";
          el.style.display = "flex";
          el.style.flexDirection = "row";
        } else {
          el.style.overflowY = "auto";
          el.style.overflowX = "hidden";
        }
        this.appendChildren(el, node.children, instanceId, revision);
        return el;
      }

      case "Text": {
        const el = this.doc.createElement("p");
        el.className = "smush-node-Text";
        el.textContent = typeof props["text"] === "string" ? props["text"] : "";
        if (typeof props["lineLimit"] === "number") {
          el.style.display = "-webkit-box";
          el.style.webkitLineClamp = String(props["lineLimit"]);
          el.style.webkitBoxOrient = "vertical";
          el.style.overflow = "hidden";
        }
        return el;
      }

      case "Button": {
        const btn = this.doc.createElement("button");
        btn.type = "button";
        btn.className = "smush-node-Button";
        if (typeof props["role"] === "string") {
          btn.dataset["role"] = props["role"];
        }
        if (props["disabled"] === true) {
          btn.disabled = true;
        }
        if (typeof props["icon"] === "string") {
          const iconSpan = this.doc.createElement("span");
          iconSpan.textContent = ICON_GLYPHS[props["icon"]] ?? props["icon"];
          btn.appendChild(iconSpan);
        }
        if (typeof props["label"] === "string") {
          const labelSpan = this.doc.createElement("span");
          labelSpan.textContent = props["label"];
          btn.appendChild(labelSpan);
        }
        this.appendChildren(btn, node.children, instanceId, revision);
        btn.addEventListener("click", () => {
          if (btn.disabled) return;
          this.emit(instanceId, revision, node.id, "press", props["onPress"]);
        });
        return btn;
      }

      case "Icon": {
        const span = this.doc.createElement("span");
        span.className = "smush-node-Icon";
        span.setAttribute("role", "img");
        const name = typeof props["name"] === "string" ? props["name"] : "info";
        span.setAttribute("aria-label", name);
        span.textContent = ICON_GLYPHS[name] ?? `[${name}]`;
        if (typeof props["size"] === "number") {
          span.style.fontSize = `${props["size"]}px`;
          span.style.lineHeight = "1";
        }
        return span;
      }

      case "Image": {
        const asset = typeof props["asset"] === "string" ? props["asset"] : "";
        const resolved = this.manifest.assets?.[asset];
        if (typeof resolved === "string" && isSafeImageUri(resolved)) {
          const img = this.doc.createElement("img");
          img.className = "smush-node-Image";
          img.src = resolved;
          img.alt = asset;
          if (typeof props["width"] === "number") img.style.width = `${props["width"]}px`;
          if (typeof props["height"] === "number") img.style.height = `${props["height"]}px`;
          img.style.objectFit = props["fit"] === "cover" ? "cover" : "contain";
          return img;
        }
        const placeholder = this.doc.createElement("div");
        placeholder.className = "smush-node-Image-placeholder";
        placeholder.setAttribute("role", "img");
        placeholder.setAttribute("aria-label", asset);
        if (typeof props["width"] === "number") placeholder.style.width = `${props["width"]}px`;
        if (typeof props["height"] === "number") placeholder.style.height = `${props["height"]}px`;
        placeholder.textContent = `🖼 ${asset}`;
        return placeholder;
      }

      case "List": {
        const el = this.doc.createElement("div");
        el.className = "smush-node-List";
        el.setAttribute("role", "list");
        this.appendChildren(el, node.children, instanceId, revision);
        if (typeof props["onEndReached"] === "string") {
          el.addEventListener("scroll", () => {
            if (el.scrollTop + el.clientHeight >= el.scrollHeight - 4) {
              this.emit(instanceId, revision, node.id, "endReached", props["onEndReached"]);
            }
          });
        }
        return el;
      }

      case "Divider": {
        const hr = this.doc.createElement("hr");
        hr.className = "smush-node-Divider";
        return hr;
      }

      case "Spacer": {
        const div = this.doc.createElement("div");
        div.className = "smush-node-Spacer";
        return div;
      }

      case "TextInput": {
        const multiline = props["multiline"] === true;
        const input = multiline
          ? this.doc.createElement("textarea")
          : this.doc.createElement("input");
        if (!multiline) {
          (input as HTMLInputElement).type = "text";
        }
        input.className = "smush-node-TextInput";
        input.value = typeof props["value"] === "string" ? props["value"] : "";
        if (typeof props["placeholder"] === "string") {
          input.placeholder = props["placeholder"];
        }
        if (typeof props["maxLength"] === "number") {
          input.maxLength = props["maxLength"];
        }
        input.addEventListener("input", () => {
          this.emit(instanceId, revision, node.id, "change", props["onChange"], {
            value: input.value,
          });
        });
        input.addEventListener("keydown", (ev) => {
          if (!multiline && (ev as KeyboardEvent).key === "Enter") {
            this.emit(instanceId, revision, node.id, "submit", props["onSubmit"], {
              value: input.value,
            });
          }
        });
        return input;
      }

      case "Toggle": {
        const wrapper = this.doc.createElement("label");
        wrapper.className = "smush-node-Toggle";
        const span = this.doc.createElement("span");
        span.textContent = typeof props["label"] === "string" ? props["label"] : "";
        const cb = this.doc.createElement("input");
        cb.type = "checkbox";
        cb.setAttribute("role", "switch");
        cb.checked = Boolean(props["value"]);
        cb.disabled = props["disabled"] === true;
        cb.addEventListener("change", () => {
          this.emit(instanceId, revision, node.id, "toggle", props["onToggle"], {
            value: cb.checked,
          });
        });
        wrapper.appendChild(span);
        wrapper.appendChild(cb);
        return wrapper;
      }

      case "Picker": {
        const wrapper = this.doc.createElement("div");
        wrapper.className = "smush-node-Picker";
        if (typeof props["label"] === "string") {
          const lbl = this.doc.createElement("label");
          lbl.textContent = props["label"];
          wrapper.appendChild(lbl);
        }
        const select = this.doc.createElement("select");
        const opts = Array.isArray(props["options"]) ? props["options"] : [];
        for (const opt of opts) {
          if (typeof opt === "object" && opt !== null) {
            const rec = opt as Record<string, unknown>;
            const optionEl = this.doc.createElement("option");
            optionEl.value = String(rec["value"] ?? "");
            optionEl.textContent = String(rec["label"] ?? "");
            select.appendChild(optionEl);
          }
        }
        if (typeof props["value"] === "string") {
          select.value = props["value"];
        }
        select.addEventListener("change", () => {
          this.emit(instanceId, revision, node.id, "change", props["onChange"], {
            value: select.value,
          });
        });
        wrapper.appendChild(select);
        return wrapper;
      }

      case "Slider": {
        const wrapper = this.doc.createElement("div");
        wrapper.className = "smush-node-Slider";
        if (typeof props["label"] === "string") {
          const lbl = this.doc.createElement("label");
          lbl.textContent = props["label"];
          wrapper.appendChild(lbl);
        }
        const input = this.doc.createElement("input");
        input.type = "range";
        if (typeof props["min"] === "number") input.min = String(props["min"]);
        if (typeof props["max"] === "number") input.max = String(props["max"]);
        if (typeof props["step"] === "number") input.step = String(props["step"]);
        if (typeof props["value"] === "number") input.value = String(props["value"]);
        input.addEventListener("input", () => {
          this.emit(instanceId, revision, node.id, "change", props["onChange"], {
            value: Number(input.value),
          });
        });
        wrapper.appendChild(input);
        return wrapper;
      }

      case "Progress": {
        const wrapper = this.doc.createElement("div");
        wrapper.className = "smush-node-Progress";
        if (typeof props["label"] === "string") {
          const lbl = this.doc.createElement("span");
          lbl.textContent = props["label"];
          wrapper.appendChild(lbl);
        }
        const prog = this.doc.createElement("progress");
        prog.max = 1;
        if (typeof props["value"] === "number") {
          prog.value = props["value"];
        }
        wrapper.appendChild(prog);
        return wrapper;
      }

      case "NavigationLink": {
        const btn = this.doc.createElement("button");
        btn.type = "button";
        btn.className = "smush-node-NavigationLink";
        const lbl = this.doc.createElement("span");
        lbl.textContent = typeof props["label"] === "string" ? props["label"] : "";
        const chevron = this.doc.createElement("span");
        chevron.textContent = "›";
        btn.appendChild(lbl);
        btn.appendChild(chevron);
        btn.addEventListener("click", () => {
          this.emit(instanceId, revision, node.id, "press", props["onPress"]);
        });
        return btn;
      }

      case "Modal": {
        if (props["open"] !== true) {
          const closed = this.doc.createElement("div");
          closed.style.display = "none";
          return closed;
        }
        const backdrop = this.doc.createElement("div");
        backdrop.className = "smush-node-Modal-backdrop";
        backdrop.setAttribute("role", "dialog");
        backdrop.setAttribute("aria-modal", "true");
        const card = this.doc.createElement("div");
        card.className = "smush-node-Modal-card";
        const header = this.doc.createElement("div");
        header.className = "smush-node-Modal-header";
        const titleEl = this.doc.createElement("span");
        titleEl.textContent = typeof props["title"] === "string" ? props["title"] : "";
        const closeBtn = this.doc.createElement("button");
        closeBtn.type = "button";
        closeBtn.textContent = "✕";
        closeBtn.setAttribute("aria-label", "Dismiss");
        closeBtn.addEventListener("click", () => {
          this.emit(instanceId, revision, node.id, "dismiss", props["onDismiss"]);
        });
        header.appendChild(titleEl);
        header.appendChild(closeBtn);
        card.appendChild(header);
        this.appendChildren(card, node.children, instanceId, revision);
        backdrop.appendChild(card);
        return backdrop;
      }

      case "EmptyState": {
        const box = this.doc.createElement("div");
        box.className = "smush-node-EmptyState";
        if (typeof props["icon"] === "string") {
          const iconEl = this.doc.createElement("div");
          iconEl.textContent = ICON_GLYPHS[props["icon"]] ?? props["icon"];
          box.appendChild(iconEl);
        }
        const titleEl = this.doc.createElement("strong");
        titleEl.textContent = typeof props["title"] === "string" ? props["title"] : "";
        box.appendChild(titleEl);
        if (typeof props["message"] === "string") {
          const msgEl = this.doc.createElement("p");
          msgEl.className = "smush-node-Text";
          msgEl.textContent = props["message"];
          box.appendChild(msgEl);
        }
        return box;
      }

      default: {
        const box = this.doc.createElement("div");
        box.className = "smush-unsupported-node";
        box.textContent = `Unsupported: ${node.type}`;
        return box;
      }
    }
  }
}

const SAFE_RASTER_DATA_URI_RE =
  /^data:image\/(?:png|jpeg|jpg|gif|webp|avif|bmp|x-icon|vnd\.microsoft\.icon)(?:;[a-z0-9.+-]+=[^;,]+)*(?:;base64)?,/i;

export function isSafeImageUri(uri: string): boolean {
  if (uri.startsWith("blob:")) return true;
  return SAFE_RASTER_DATA_URI_RE.test(uri);
}
