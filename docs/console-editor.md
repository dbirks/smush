# Console source editor (AC-31) — optional by design

The console has an embedded source editor at `#/apps/<app id>/edit`, reachable from the
**Edit source** link on the app detail page (`web/src/pages/SourceEditor.tsx`). It shows the
file listing and file bodies of the app's **latest generation** and lets you type over them.

## What it does and does not do

* Every request it makes is a `GET`: the app record, the generation list, the file listing and
  one file body at a time (`/api/v1/apps/{id}/generations/{gen}/files?path=...`).
* Edits are browser-local drafts stored under `localStorage` keys with the prefix
  `smush.editor.draft.v1.<app id>.<generation>.<path>`. **There is no save endpoint** and no
  autosave request; the page banner states this.
* **Save** = *Download changes*: it builds one patch-style text document locally
  (`smush-drafts-<app id>-v<generation>.patch`, see `buildPatch`) and hands it to the browser as
  a blob download. No request is issued.
* **Build / deploy** = the CLI, from your project checkout: copy the drafted files back into the
  project and run `smush build` / `smush deploy`. The editor never calls a build, deploy,
  rollback, restart or preview-start endpoint, and renders no control that could.

So the AC-31 requirement "explicit save/build and no automatic privileged execution" is satisfied
by separating the two halves: the console only reads and exports, execution stays in `smush deploy`.

## How it is optional, and how to turn it off

AC-31 calls the editor optional. There is **no feature flag**; optionality is structural:

1. Nothing depends on it. It is a leaf page — apps, devices, jobs, secrets, logs and the deploy
   path work identically if nobody ever opens it. Deleting a draft is only `Discard draft`.
2. It needs no server capability that is not already read-only. A deployment can disable it
   completely by denying the three read endpoints it uses (at minimum
   `GET /api/v1/apps/*/generations/*/files*` at the reverse proxy, or by not exposing them). The
   page then degrades to an error/`Not available` state; no write path is unlocked by doing this,
   because there is no write path.
3. Its only persistent state lives in the operator's browser. Clear site data, or remove the
   `smush.editor.draft.v1.*` keys, and nothing remains on the server or in the repo.
4. To hide the entry point in the UI, remove/hide the **Edit source** link in
   `web/src/App.tsx` (one anchor); a proper settings toggle is deliberately not implemented — it
   would gate a page that already has zero side effects, so the flag would cost more than it saves.

## Enforcing invariants (tests)

* `web/src/pages/SourceEditor.test.tsx` — spies on **every** method of `web/src/api/client.ts`
  and on `fetch`: opening, editing, Tab insertion, re-opening a file after a failed read, discard
  and export must produce zero non-`get`/`getText` calls and zero non-`GET` fetches; the requested
  paths must equal an explicit read-only allowlist; the rendered button set must stay exactly
  `Open`, `Discard draft`, `Download changes` (plus one button per file row), so a future
  "Save"/"Build" button fails the suite until its test states when it may fire.
* `web/e2e/console.spec.ts` → `source editor types local drafts and sends only GETs (AC-31)` —
  real Chromium against the built console with a faked API: opens the editor, types, asserts via
  `page.on('request')` that no non-`GET` request was seen before and after the explicit export
  gesture, that the draft landed in `localStorage`, and that the export downloads as a local file.
