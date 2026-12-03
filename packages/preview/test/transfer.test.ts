// @vitest-environment jsdom
import { webcrypto } from "node:crypto";
import { describe, expect, it, vi } from "vitest";
import { createPreview } from "../src/embed.js";
import { validateParentToFrameMessage } from "../src/protocol/messages.js";

describe("bundle transfer", () => {
  it("splits a heavily escaped 3 MiB bundle into bounded, indexed messages", async () => {
    vi.stubGlobal("crypto", webcrypto);
    const iframe = document.createElement("iframe");
    document.body.append(iframe);
    const controller = createPreview(iframe, "https://preview.example");
    const post = vi.spyOn(iframe.contentWindow!, "postMessage").mockImplementation(() => {});
    const bundle = '\\"\n'.repeat(1024 * 1024);
    const fatal = vi.fn();
    controller.onFatal(fatal);
    controller.load({ bundle, profile: "watch" });
    await vi.waitFor(() => { expect(fatal.mock.calls).toEqual([]); expect(post.mock.calls.some(([message]) => message.t === "load")).toBe(true); });
    const messages = post.mock.calls.map(([message]) => message as Record<string, unknown>);
    const chunks = messages.filter(message => message["t"] === "bundle.chunk");
    expect(chunks.map(chunk => chunk["data"]).join("")).toBe(bundle);
    for (const [index, chunk] of chunks.entries()) {
      expect(chunk["index"]).toBe(index);
      expect(new TextEncoder().encode(JSON.stringify(chunk)).byteLength).toBeLessThanOrEqual(512 * 1024);
      expect(validateParentToFrameMessage(chunk)).not.toBeNull();
    }
    const load = messages.at(-1)!;
    const digest = await webcrypto.subtle.digest("SHA-256", new TextEncoder().encode(bundle));
    expect(load["sha256"]).toBe(Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, "0")).join(""));
    controller.dispose();
    iframe.remove();
    vi.unstubAllGlobals();
  });
});
