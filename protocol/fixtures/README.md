# Protocol fixtures (golden vectors)

Shared by every runtime: `@smush/protocol` tests, the Go server tests, the QuickJS
preview host, Swift (`clients/apple`) and Kotlin (`clients/android`). All four must
agree on the verdicts below; nobody may "fix" a fixture by editing it — fix the
runtime instead.

Rules:

- File **name prefixes are the verdict**: `valid-*` must pass validation,
  `invalid-*` must fail. A file without either prefix is always a valid message.
- `ui/*.json` hold a full `ui-tree.v1` document (a `ui.commit` payload).
- `bridge/*.json` hold the **payload** of one §6.1 bridge message. The envelope is a
  wrapper object with a `type` tag plus exactly one payload field, and is what
  `__smushHost.post()` / `__smushGuest.receive()` carry as a JSON string:

  | direction | envelope | fixture |
  |---|---|---|
  | guest → host | `{"type":"bridge.request","request": <fixture>}` | `request-storage-get.json` |
  | host → guest | `{"type":"bridge.response","response": <fixture>}` | `response-ok.json`, `response-error-denied.json` |
  | host → guest | `{"type":"ui.event","event": <fixture>}` | `event-press.json` |
  | guest → host | `{"type":"ui.commit","tree": <fixture>}` | `ui/*.json` |

  (Other envelope types: `{"type":"log","level":"info","message":"…"}`,
  `{"type":"ready","entryKind":"script"|"react"}`,
  `{"type":"fatal","message":"…","stack?":"…"}`,
  `{"type":"lifecycle","phase":"start"|"resume"|"suspend"|"stop"}`.)
- Limits come from `docs/ARCHITECTURE.md` §6: depth ≤ 32, watch ≤ 500 nodes /
  256 KiB serialized, phone ≤ 2000 nodes, one message ≤ 1 MiB, handler tokens
  `^h[0-9]{1,15}$`.
- Validators: `validateTree(tree, profile)`, `validateEvent`, `validateBridgeRequest`,
  `validateBridgeResponse`, `safeJson` from `@smush/protocol`.

## ui/

| file | expected verdict | why |
|---|---|---|
| `valid-hello.json` | valid (watch + phone) | minimal two-level tree, text props only |
| `valid-counter.json` | valid (watch + phone) | buttons with handler tokens `h1..h3`, `Spacer`, `Divider`, `Progress`, style object |
| `invalid-unknown-type.json` | invalid | node type `WebView` is not in the node type enum |
| `invalid-deep.json` | invalid | nesting depth 34 > `maxDepth` 32 |
| `invalid-bad-handler.json` | invalid | handler prop `onPress: "handler-1"` is not an `h<digits>` token |

## bridge/

| file | expected verdict | why |
|---|---|---|
| `request-storage-get.json` | valid | `storage.get` v1, args match the registry input schema |
| `response-ok.json` | valid | `ok:true` response for `r1001`, result matches `StorageGetResult` |
| `response-error-denied.json` | valid | `ok:false` response carrying `error.v1` with code `DENIED` |
| `event-press.json` | valid | `press` event for node `plus`, handler token `h2`, no payload |

`storage.get` args `{key:"counter"}` and result `{found:true,value:7}` are fake
values; they never refer to real user data.

The `valid-*` and `invalid-*` log, ready, fatal, and lifecycle files contain full
envelopes. Go, Swift, and Kotlin conformance runners must consume these vectors;
coverage by those runners has not been established by the TypeScript run.
