# `@smush/preview`

Browser preview host for Smush applications: QuickJS-NG WASM runtime, plain-DOM renderer, simulated capability providers, and W-03 semantic debug API.

## Isolation, CSP & Worker Behaviour (M1-R-004, M1-R-014)

Per `docs/ARCHITECTURE.md` §9 and `SMUSH_IMPLEMENTATION_SPEC.md` SEC-04/W-02, the console embeds `index.html#parent=<adminOrigin>` inside `<iframe sandbox="allow-scripts">` served from a separate preview origin.

Verified in Chromium:

1. **Preview Origin CSP** (`internal/web/embed.go`):
   ```
   default-src 'none';
   script-src 'self' 'wasm-unsafe-eval';
   worker-src 'self' blob:;
   style-src 'self' 'unsafe-inline';
   img-src 'self' data: blob:;
   connect-src 'self';
   base-uri 'none';
   form-action 'none';
   frame-ancestors <adminOrigin>
   ```
   - `frame-ancestors <adminOrigin>` prevents third-party origins from framing the preview origin (`'none'` when `adminOrigin` is empty or invalid).
   - `connect-src 'self'` is required by Chromium (even inside opaque-origin `<iframe sandbox="allow-scripts">`, where `'self'` resolves against the preview document's URL origin) so `fetch()` of the `.wasm` binary and worker script text from the preview origin succeeds (`connect-src 'none'` blocks `fetch(new URL(..., location.href))`).
   - `worker-src 'self' blob:` allows constructing a classic Dedicated Worker from a `Blob` URL inside an opaque-origin sandboxed iframe.
   - `Access-Control-Allow-Origin: *` is required on the static preview server because the opaque `"null"` origin iframe issues CORS-mode module/fetch requests to the preview origin.

2. **Parent Origin Binding (`#parent=<origin>`)**:
   - The console sets `#parent=<encodeURIComponent(window.location.origin)>` on the preview iframe URL.
   - `src/frame.ts` parses and validates the `http:`/`https:` origin from `window.location.hash`; if missing or invalid, it ignores all incoming `MessageEvent`s and never posts to `"*"`.
   - When configured, `src/frame.ts` accepts messages only when `event.source === window.parent && event.origin === expectedParentOrigin`, and posts all responses strictly to `expectedParentOrigin`.
   - `src/embed.ts` posts from parent to the opaque `"null"` child using `targetOrigin: "*"` while validating incoming messages with `event.source === iframe.contentWindow`, `event.origin === "null"` (or `expectedOrigin` when non-opaque), and `new URL(iframe.src).origin === expectedOrigin`.

3. **Worker Execution & Safe Main-Thread Fallback**:
   - Inside `<iframe sandbox="allow-scripts">` (opaque `"null"` origin), Chromium throws `SecurityError` for `new Worker(httpUrl)` and fails module Blob Workers, **but succeeds** with a classic IIFE `Worker` created from a `Blob` URL of the worker script fetched as text (`worker-src 'self' blob:`).
   - `src/frame.ts` uses the classic Worker directly when `window.origin !== "null"`, fetches the bundled IIFE worker script into a `Blob` URL when `window.origin === "null"`, and falls back to the main-thread QuickJS-NG VM with strict interrupt deadlines (`EVAL_SLICE_MS = 2000` ms initial eval, `EXECUTION_SLICE_MS = 100` ms per event/timer slice) if Worker creation fails or is unavailable.
   - `Image` rendering restricts `data:` URIs to safe raster `data:image/*` MIME types (`png`, `jpeg`, `jpg`, `gif`, `webp`, `avif`, `bmp`, `x-icon`, `vnd.microsoft.icon`) and `blob:` URIs.

4. **Default-Deny Permissions (M1-R-009)**:
   - `PreviewHost` defaults all capability permissions to `"denied"` unless granted by `manifest.grants` or `sim.permissions` (or upgraded from `"prompt"` via `permissions.request`).

## Capability availability vs. unknown methods (RR35-002)
- `capabilities.status` answers an availability report only for a method that **has a registry record**. A well-formed `method` id with no record (a typo, a method no host declares) is the protocol error `NOT_FOUND` with message `Unknown capability method: <id>` — the same answer both native hosts give (`CapabilityBroker.kt` `capabilitiesStatusResult`, `CapabilityBroker.swift` `handleCapabilities`), and the same answer `capabilities.describe` gives in this file.
- `supported: false` with `reason: "not_supported"` stays reserved for a registered method the preview host itself does not implement, which is what the hosts' contract suite pins. Apps therefore never see a silent "unsupported, fall back" where a device throws.
