import fs from "node:fs";
import path from "node:path";
import { JSDOM } from "jsdom";
import { describe, expect, it } from "vitest";
import type { UiEvent, UiTree } from "../src/protocol/types.js";
import { validateTree } from "../src/protocol/validateTree.js";
import { PreviewRenderer } from "../src/render/renderer.js";
import {
  BANNER_ACCESSIBLE_NAME,
  BANNER_TEXT,
  BANNER_TEXT_WATCH,
  WATCH_BANNER_HEIGHT_PX,
  WATCH_BANNER_MARGIN_PX,
  WATCH_CHROME_MAX_HEIGHT_PX,
} from "../src/render/chrome.js";
import { PREVIEW_STYLES } from "../src/render/styles.js";

const ALL_20_NODES_TREE: UiTree = {
  protocol: 1,
  instanceId: "inst-all-20",
  revision: 4,
  root: {
    id: "screen-1",
    type: "Screen",
    props: { title: "Kitchen Sink" },
    children: [
      {
        id: "scroll-1",
        type: "ScrollView",
        props: { axis: "vertical" },
        children: [
          {
            id: "vstack-1",
            type: "VStack",
            props: { spacing: 8, alignment: "stretch" },
            children: [
              {
                id: "hstack-1",
                type: "HStack",
                props: { spacing: 6, alignment: "center" },
                children: [
                  { id: "icon-1", type: "Icon", props: { name: "bolt", size: 20 }, children: [] },
                  { id: "text-1", type: "Text", props: { text: "<script>alert(1)</script>", lineLimit: 2 }, children: [] },
                  { id: "spacer-1", type: "Spacer", props: {}, children: [] },
                ],
              },
              {
                id: "zstack-1",
                type: "ZStack",
                props: {},
                children: [
                  { id: "img-1", type: "Image", props: { asset: "assets/logo.png", width: 32, height: 32, fit: "contain" }, children: [] },
                ],
              },
              { id: "div-1", type: "Divider", props: {}, children: [] },
              { id: "btn-1", type: "Button", props: { label: "Save", role: "primary", onPress: "h1", testId: "save-btn" }, children: [] },
              { id: "inp-1", type: "TextInput", props: { value: "hi", placeholder: "Type...", onChange: "h2", onSubmit: "h3" }, children: [] },
              { id: "tog-1", type: "Toggle", props: { label: "Enabled", value: true, onToggle: "h4" }, children: [] },
              {
                id: "pick-1",
                type: "Picker",
                props: {
                  label: "Mode",
                  value: "a",
                  options: [
                    { value: "a", label: "Alpha" },
                    { value: "b", label: "Beta" },
                  ],
                  onChange: "h5",
                },
                children: [],
              },
              { id: "sld-1", type: "Slider", props: { label: "Level", value: 5, min: 0, max: 10, step: 1, onChange: "h6" }, children: [] },
              { id: "prog-1", type: "Progress", props: { label: "Syncing", value: 0.5 }, children: [] },
              { id: "nav-1", type: "NavigationLink", props: { label: "Details", onPress: "h7" }, children: [] },
              {
                id: "list-1",
                type: "List",
                props: { onEndReached: "h8" },
                children: [
                  { id: "empty-1", type: "EmptyState", props: { title: "Nothing here", message: "Add an item", icon: "list" }, children: [] },
                ],
              },
              {
                id: "modal-1",
                type: "Modal",
                props: { open: true, title: "Confirm", onDismiss: "h9" },
                children: [{ id: "modal-txt", type: "Text", props: { text: "Are you sure?" }, children: [] }],
              },
            ],
          },
        ],
      },
    ],
  },
};

describe("PreviewRenderer (jsdom)", () => {
  it("renders all 20 node types safely using textContent and dispatches events", () => {
    expect(validateTree(ALL_20_NODES_TREE, "phone").ok).toBe(true);
    const dom = new JSDOM("<!doctype html><html><head></head><body><div id='root'></div></body></html>");
    const container = dom.window.document.getElementById("root")!;
    const events: UiEvent[] = [];

    const renderer = new PreviewRenderer({
      document: dom.window.document,
      container,
      profile: "watch",
      onEvent: (ev) => events.push(ev),
    });

    renderer.renderTree(ALL_20_NODES_TREE);

    // Label check: watch renders the compact text but keeps the accessible name
    expect(container.querySelector(".smush-preview-banner")?.getAttribute("aria-label")).toBe("approximate preview — not a simulator");
    expect(container.querySelector(".smush-preview-banner")?.textContent).toBe("APPROX · NOT A SIMULATOR");
    // XSS check: script tag text rendered as literal text, never an actual <script> element
    expect(container.querySelectorAll("script")).toHaveLength(0);
    expect(container.querySelector("[data-smush-id='text-1']")?.textContent).toBe("<script>alert(1)</script>");

    // Every single one of the 20 node types is present in the DOM
    const types = Array.from(container.querySelectorAll("[data-smush-type]")).map(
      (el) => el.getAttribute("data-smush-type"),
    );
    expect(new Set(types).size).toBe(20);

    // Click button -> dispatches ui.event with revision and handlerId
    const btn = container.querySelector<HTMLButtonElement>("[data-testid='save-btn']")!;
    btn.click();
    expect(events).toEqual([
      {
        instanceId: "inst-all-20",
        revision: 4,
        nodeId: "btn-1",
        eventType: "press",
        handlerId: "h1",
      },
    ]);
  });

  it("renders unsupported node fallback and diagnostic panel", () => {
    const dom = new JSDOM("<!doctype html><html><head></head><body><div id='root'></div></body></html>");
    const container = dom.window.document.getElementById("root")!;
    const renderer = new PreviewRenderer({
      document: dom.window.document,
      container,
      profile: "iphone",
      onEvent: () => {},
    });

    renderer.renderTree({
      protocol: 1,
      instanceId: "u1",
      revision: 0,
      root: {
        id: "scr",
        type: "Screen",
        props: {},
        children: [{ id: "fut", type: "FutureWidget", props: {}, children: [] }],
      },
    });
    expect(container.querySelector(".smush-unsupported-node")?.textContent).toBe("Unsupported: FutureWidget");

    renderer.renderDiagnostic("Validation Error", "bad tree");
    expect(container.querySelector(".smush-diagnostic-panel")?.textContent).toContain("bad tree");
  });

  it("restricts Image data: URIs to safe raster image types (M1-R-014)", () => {
    const dom = new JSDOM("<!doctype html><html><head></head><body><div id='root'></div></body></html>");
    const container = dom.window.document.getElementById("root")!;
    const renderer = new PreviewRenderer({
      document: dom.window.document,
      container,
      profile: "iphone",
      onEvent: () => {},
    });

    renderer.setProfile("iphone", {
      assets: {
        "ok.png": "data:image/png;base64,iVBORw0KGgo=",
        "blob.png": "blob:http://127.0.0.1:9641/123",
        "bad.svg": "data:image/svg+xml,<svg onload=alert(1)>",
        "bad.html": "data:text/html,<script>alert(1)</script>",
      },
    });
    renderer.renderTree({
      protocol: 1,
      instanceId: "img-sec",
      revision: 1,
      root: {
        id: "scr",
        type: "Screen",
        props: {},
        children: [
          { id: "i1", type: "Image", props: { asset: "ok.png" }, children: [] },
          { id: "i2", type: "Image", props: { asset: "blob.png" }, children: [] },
          { id: "i3", type: "Image", props: { asset: "bad.svg" }, children: [] },
          { id: "i4", type: "Image", props: { asset: "bad.html" }, children: [] },
        ],
      },
    });

    expect(container.querySelector("[data-smush-id='i1']")?.tagName).toBe("IMG");
    expect(container.querySelector("[data-smush-id='i2']")?.tagName).toBe("IMG");
    expect(container.querySelector("[data-smush-id='i3']")?.className).toBe("smush-node-Image-placeholder");
    expect(container.querySelector("[data-smush-id='i4']")?.className).toBe("smush-node-Image-placeholder");
  });

  it("renders any protocol/fixtures/ui/valid-*.json fixtures when present", () => {
    const fixturesDir = path.resolve(process.cwd(), "../../protocol/fixtures/ui");
    if (!fs.existsSync(fixturesDir)) return;
    const files = fs.readdirSync(fixturesDir).filter((f) => /^valid-.*\.json$/.test(f)).sort();
    for (const file of files) {
      const tree = JSON.parse(fs.readFileSync(path.join(fixturesDir, file), "utf8")) as UiTree;
      const dom = new JSDOM("<!doctype html><html><head></head><body><div id='root'></div></body></html>");
      const renderer = new PreviewRenderer({
        document: dom.window.document,
        container: dom.window.document.getElementById("root")!,
        profile: "iphone",
        onEvent: () => {},
      });
      renderer.renderTree(tree);
      expect(dom.window.document.querySelector("[data-smush-id]")).not.toBeNull();
    }
  });
});

describe("PreviewRenderer labelling badge chrome (W-02)", () => {
  type Profile = "watch" | "iphone" | "android";

  function mount(profile: Profile) {
    const dom = new JSDOM("<!doctype html><html><head></head><body><div id='root'></div></body></html>");
    const document = dom.window.document;
    const container = document.getElementById("root")!;
    const renderer = new PreviewRenderer({ document, container, profile, onEvent: () => {} });
    const banner = container.querySelector<HTMLElement>(".smush-preview-banner")!;
    const screen = container.querySelector<HTMLElement>(".smush-device-screen")!;
    const viewport = container.querySelector<HTMLElement>(".smush-screen-viewport")!;
    const cs = dom.window.getComputedStyle(banner);
    return { dom, document, container, renderer, banner, screen, viewport, cs };
  }

  /** Vertical space the badge consumes: margin + border + padding + content box. */
  function chromeHeight(cs: CSSStyleDeclaration): number {
    const px = (v: string) => (/^-?\d+(\.\d+)?px$/.test(v.trim()) ? Number.parseFloat(v) : 0);
    return (
      px(cs.height) +
      px(cs.marginTop) +
      px(cs.marginBottom) +
      px(cs.borderTopWidth) +
      px(cs.borderBottomWidth) +
      px(cs.paddingTop) +
      px(cs.paddingBottom)
    );
  }

  const profiles: Profile[] = ["watch", "iphone", "android"];

  for (const profile of profiles) {
    it(`${profile}: badge stays visible and keeps the full accessible name`, () => {
      const { banner, cs } = mount(profile);
      expect(banner.getAttribute("aria-label")).toBe(BANNER_ACCESSIBLE_NAME);
      expect(banner.textContent?.trim()).not.toBe("");
      expect(cs.display).not.toBe("none");
      expect(cs.visibility).not.toBe("hidden");
      // Only ever one badge in the shell.
      expect(banner.ownerDocument.querySelectorAll(".smush-preview-banner")).toHaveLength(1);
    });
  }

  it("watch: single-line 9px label inside the screen, chrome <= 16px", () => {
    const { banner, screen, viewport, cs } = mount("watch");

    expect(banner.textContent).toBe(BANNER_TEXT_WATCH);
    expect(banner.parentElement).toBe(screen);
    expect(banner.compareDocumentPosition(viewport) & 0x04).toBe(0x04); // viewport comes after the badge

    expect(cs.whiteSpace).toBe("nowrap");
    expect(cs.textTransform).toBe("uppercase");
    expect(cs.fontSize).toBe("9px");
    expect(cs.letterSpacing).toBe("0.36px"); // 0.04em at 9px
    expect(cs.height).toBe(`${WATCH_BANNER_HEIGHT_PX}px`);
    expect(cs.marginTop).toBe(`${WATCH_BANNER_MARGIN_PX}px`);
    expect(chromeHeight(cs)).toBeLessThanOrEqual(WATCH_CHROME_MAX_HEIGHT_PX);

    // Content area gets the remaining screen height.
    const viewportCs = banner.ownerDocument.defaultView!.getComputedStyle(viewport);
    expect(viewportCs.flexGrow).toBe("1");
    expect(PREVIEW_STYLES).toContain(".smush-screen-viewport");
  });

  for (const profile of ["iphone", "android"] as Profile[]) {
    it(`${profile}: keeps the full badge text above the device frame`, () => {
      const { banner, container, cs } = mount(profile);
      expect(banner.textContent).toBe(BANNER_TEXT);
      expect(banner.parentElement).toBe(container);
      expect(banner.nextElementSibling?.classList.contains("smush-device-bezel")).toBe(true);
      // Phone profiles keep the roomy pill, not the compact watch label.
      expect(cs.fontSize).toBe("11px");
      expect(cs.paddingTop).toBe("4px");
      expect(cs.borderTopWidth).toBe("1px");
      expect(cs.flexBasis).not.toBe(`${WATCH_BANNER_HEIGHT_PX}px`);
    });
  }

  it("re-anchors and re-labels the badge when the profile changes", () => {
    const h = mount("watch");
    expect(h.banner.textContent).toBe(BANNER_TEXT_WATCH);

    h.renderer.setProfile("iphone");
    expect(h.banner.textContent).toBe(BANNER_TEXT);
    expect(h.banner.parentElement).toBe(h.container);
    expect(h.banner.getAttribute("aria-label")).toBe(BANNER_ACCESSIBLE_NAME);
    expect(h.banner.dataset["profile"]).toBe("iphone");

    h.renderer.setProfile("watch");
    expect(h.banner.textContent).toBe(BANNER_TEXT_WATCH);
    expect(h.banner.parentElement).toBe(h.screen);
    expect(h.banner.parentElement?.children).toHaveLength(2); // badge + viewport
    expect(h.banner.getAttribute("aria-label")).toBe(BANNER_ACCESSIBLE_NAME);
  });
});
