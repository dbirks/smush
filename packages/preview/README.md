# `@smush/preview`

Browser preview host for Smush applications: QuickJS-NG WASM runtime, plain-DOM renderer, simulated capability providers, and W-03 semantic debug API.

## Isolation & Worker Fallback Behaviour

Per `docs/ARCHITECTURE.md` §9 and `SMUSH_IMPLEMENTATION_SPEC.md` SEC-04/W-02, the console embeds `index.html` inside `<iframe sandbox="allow-scripts">` served from a separate preview origin.

Verified in Chromium:

1. **Opaque-origin Workers**: Inside `<iframe sandbox="allow-scripts">` (without `allow-same-origin`), the iframe has an opaque `"null"` origin. Chromium throws `SecurityError: Failed to construct 'Worker': Script at '...' cannot be accessed from origin 'null'.` for `new Worker(...)` even with `Access-Control-Allow-Origin: *`.
   - `src/frame.ts` therefore spawns `src/worker.ts` when `window.origin !== "null"` (e.g., standalone or `allow-same-origin` preview contexts) and automatically falls back to running the QuickJS-NG VM on the frame's main thread with strict interrupt deadlines (`2000 ms` initial eval, `100 ms` per execution/event slice) when `window.origin === "null"`.
2. **postMessage across opaque-origin sandbox**: Messages posted from an opaque-origin iframe arrive at the parent with `event.origin === "null"`, and parent-to-frame `postMessage` requires `targetOrigin: "*"` to deliver across the opaque boundary while still checking `event.source === iframe.contentWindow` and `iframe.src` origin.
3. **Preview asset headers & CSP**: Module scripts (`<script type="module" crossorigin>`) and `fetch()` for `emscripten-module.wasm` inside an opaque-origin sandbox require `Access-Control-Allow-Origin: *` from the preview static server. Also note that `connect-src 'none'` in CSP blocks `fetch()` of the separate `.wasm` asset file (`connect-src 'self'` is needed when fetching `.wasm` from the preview origin).
