# Client log privacy audit: do the native hosts leak secrets or personal data?

Read-only audit. It inventories every place a *client* writes log output, checks what data
reaches each sink, and compares that with the redaction claims the threat model makes. No code
was changed.

Code under audit:

- Apple: `clients/apple/Packages/SmushCore/Sources/SmushCore/*.swift`,
  `clients/apple/Watch/*.swift`, `clients/apple/Phone/*.swift` (production targets only).
- Android: `clients/android/app/src/main/kotlin/com/smush/app/*.kt`,
  `clients/android/core/src/main/kotlin/com/smush/core/*.kt`,
  `clients/android/quickjs/src/main/{kotlin,cpp}/*` (main source sets only).
- Contract/claims: `protocol/capabilities/log.json`, `docs/THREAT-MODEL.md`,
  `internal/obs/log.go`, `internal/audit/audit.go`, `scripts/verify.sh`.

## Method (exact commands)

```sh
# Apple: every os_log / NSLog / print / Logger surface
grep -rn --include='*.swift' -E 'Logger\(|os_log|NSLog|\bprint\(|os\.log' clients/apple
grep -rn --include='*.swift' -E '\.log\(|\.(debug|info|warn|warning|error|critical|notice)\(|privacy:' clients/apple
grep -rn --include='*.swift' -E 'import os|OSLog' clients/apple   # one file: SyncService.swift

# Android: every Logcat / stdout surface
grep -rn --include='*.kt' -E 'Log\.[divwe]|android\.util\.Log|println|System\.(out|err)|printStackTrace|Timber' clients/android
grep -rn -iE '__android_log|ALOG|LOGI|LOGE|LOGD|fprintf|perror' clients/android/quickjs/src/main/cpp/smush_jni.c

# where guest text enters a sink, and what sanitisation exists
grep -rn -iE 'sanitiz|redact' --include='*.kt' --include='*.swift' clients/android clients/apple
```

Result: **18 production logging call sites** (13 Apple: 11 `Logger` + 2 `NSLog`; 5 Android
`Log.*`) and **zero** sanitisation or redaction code in either native client.

## Inventory of client log sinks

| Sink | Code | Content | Notes |
| --- | --- | --- | --- |
| Android Logcat, tag `SmushGuest` | `HostBridge.kt:214-226` (`AndroidLogSink`) | guest-chosen `log.*` message (≤4 KiB) + serialized `data` JSON (≤8 KiB) | production default sink (`BridgeSinks.log`, `HostBridge.kt:37`) |
| Android Logcat, tag `SmushHost` | `HostRepository.kt:78-84`, call site `:419` | host diagnostics incl. install id | warn level |
| Android debug log ring (memory) | `DebugTargets.kt:30-79`, `recordGuestLog` `:96-105`, `MainActivity.kt:604,616` | guest console + `log.*` text, 2 KiB/entry, per app | served only to the `logs` debug command |
| Apple `os.Logger` (`dev.smush`/`SyncService`) | `SyncService.swift:40,736-1055` | ack-queue diagnostics only | 11 call sites |
| Apple `NSLog` | `ReleaseCache.swift:428,441` | fixed literal string | no data |
| Apple debug log ring (memory) | `CapabilityBroker.swift:85,146-150`, `AppInstance.swift:241-243,265` | guest console + `log.*` text | `recentLogs()`; shell UI + debug `logs` |

Neither ring is persisted to disk on either platform, and both `logs` debug handlers enforce
cross-app denial (`DebugSessionClient.swift:1178-1185` Apple, `DebugSessionClient.kt:963-968`
Android). Server side, `internal/debugsess` performs no logging at all, so debug results
(including these guest log lines) are not written to server logs.

## Findings

| file:line | data | severity | suggested fix |
| --- | --- | --- | --- |
| `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:222` (`Log.d(TAG, text)`; also `:223-225`) | Whole guest-controlled `log.*` line: message + `data.toString()` (`lineOf`, `:235-245`) — arbitrary app payload: storage values, request/response bodies, `voice.dictate` transcript text, provider/connection API keys an app received in `config` | **Medium** (High on a debuggable build: any `adb logcat` reader sees it; on release it still lands in bug reports) | Do not mirror guest text to Logcat. Apple already keeps it in the ring only (`CapabilityBroker.swift:630-639` + `appendHostLog`), so dropping `AndroidLogSink` from the sink chain and keeping `recordGuestLog` (`HostBridge.kt:85-87`) restores platform parity and keeps AC-23 intact. If a device-side breadcrumb is required, gate it on `BuildConfig.DEBUG` and run the line through a client mirror of `internal/obs/log.go` `secretKey`/`secretValue` first (see F-5/F-6) |
| `protocol/capabilities/log.json` (`description`: "Bounded, **sanitized**, app-scoped structured logging into the host log ring") + both clients | The "sanitized" and "into the host log ring" claims are false: `grep -rn -iE 'sanitiz\|redact' clients/` returns nothing, and Android additionally writes the same text outside the ring to Logcat | **Medium** (contract/doc claim vs. behaviour; capability metadata is embedded in both SDK mirrors) | Either sanitize (key-name scrub of `data` plus value-pattern scrub, shared mirror of the server rules) or change the description to "bounded, app-scoped" and record the Android Logcat mirror in the threat model. Fixing the code is preferable: `log.json` is the guest-facing promise |
| `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:222-225` (fixed `TAG = "SmushGuest"`, `:230`) | Which install produced a line; interleaving of several apps' text under one tag, with no install id and no generation | **Low** | Prefix the Logcat line with the install id the ring already has (`HostBridge.kt:86`) so a reader can attribute text, or fold the tag into `SmushGuest.<appId>`; if the logcat mirror is removed per F-1 this disappears |
| `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:80` (`android.util.Log.w("SmushHost", message)`, call site `:419`) | `install $id` — which app install exists on this device, i.e. installed-app inventory, at warn level on every first rejection | **Low** | Keep the diagnostic but drop/collapse the id (hash, or `install <n>` index), or demote to verbose + debug gate |
| `internal/obs/log.go:15` (`secretValue = smush_adm_\S+\|Bearer\s+\S+\|DPoP\s+\S+`) | Opaque **device** tokens are `smush_dat_`/`smush_drt_` (`internal/devices/tokens.go:24-26`) and survive message-level redaction; only an attribute *name* matching `secretKey` (`:14`) hides them. `scripts/verify.sh:12` already uses the broader `smush_[a-z]+_[A-Za-z0-9_-]+` | **Medium** (defence-in-depth gap; the threat model cites `obs` as the mitigation at `docs/THREAT-MODEL.md:26` and `:211`) | Match the CI filter: `(?i)(smush_[a-z]+_[A-Za-z0-9_-]{16,}\|Bearer\s+\S+\|DPoP\s+\S+)`. `internal/audit/audit.go:244` (`blobRe`, applied at `:350`) already catches these by shape, which shows the message path is the weak one |
| `clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift:736` (`"Dropped \(dropped.count) ..."`) | Count only. `Int` interpolations are **public** by default in `os.Logger`, so the value is redacted nowhere — but a number is not personal data | **Info** (no action) | None. Worth keeping as the house rule: dynamic *strings* need an explicit `privacy:` label, numbers are public by design |
| `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:428,441` (`NSLog`) | Literal constant message, no interpolation | **Info** | None (optionally move to `Logger` for consistency; NSLog has no privacy annotation mechanism, so it must stay data-free) |
| `clients/android/build.gradle.kts:1-16` | No `release` build type and no log stripping, so F-1 ships in whatever APK is built | **Low** (enables F-1) | If the Logcat mirror survives, add a `buildConfigField`/ProGuard rule so release builds compile out `Log.d`/`Log.v` guest text |
| residual, not code | Notification body text and dictation transcripts are posted to OS surfaces (notifications, speech recognition) and appear in `logcat`/system logs written by the platform, not by Smush | **Info** (uncontrollable) | Document in `docs/THREAT-MODEL.md` as a residual of the "device / notification + voice" rows rather than pretending the sink is clean |

## Threat-model cross-check

`docs/THREAT-MODEL.md` mentions logging/redaction in four places:

- `:26` (Debug and observability): claims `internal/obs/log.go` and `internal/audit/audit.go`
  "perform best-effort redaction", residual "Arbitrary app output or transformed secrets can
  escape patterns". **Verified for the server**; both are real (`obs/log.go:14-17`,
  `audit/audit.go:239-246`) but neither is on the client path, and `obs`' value list misses the
  platform's own device token prefixes (F-5).
- `:20`, `:105-106` (M8-002), `:110` (M9-002), `:112` (M-02), `:185` (RR15-005): all CI/driver
  redaction (`scripts/verify.sh` `REDACT_SED`, `scripts/e2e-redact.mjs`). Verified; those
  filters are the broadest in the repo (`smush_[a-z]+_…` covers device tokens) and M-02/RR15-005
  are closed consistently with the code.
- `:23` (Connections and providers, "log disclosure"): scrubbing is `ea7237a` server-side.
- `:211`: "logging and response redaction are best-effort" — accurate, and the reason F-1 is
  Medium rather than High.

The gap is that **no threat-model row covers a native host log sink at all**. The Android
`AndroidLogSink` is exactly the "arbitrary app output escapes patterns" case, but on the device,
where none of the claimed filters apply. Suggest a new row (and an `M-`/`RR-` finding) scoped to
"native host log sinks", with `AndroidLogSink`, both debug log rings and the `logs` debug command
as the surface.

## Verified clean (no finding)

- Apple production code logs no tokens, keys, device ids, URLs with query strings, transcripts or
  user content: the only `Logger` is `SyncService`, every dynamic string carries
  `privacy: .private` (`:818, 920, 936, 972, 989, 1007, 1040, 1055`), and no `.public` annotation
  exists anywhere in the package (`grep -rn 'privacy:' clients/apple` → 8 hits, all `.private`).
- No `print(`/`FileHandle`/file-based logging in either client's production source;
  `smush_jni.c` and `QuickJsEngine.kt` contain no log call at all.
- Secrets are never *constructed* into diagnostics: credentials are Keychain-backed
  (`DeviceKey.swift:305`, `ServerStore.swift:80`) or Keystore/`noBackupFilesDir` on Android;
  `Outbox.kt:156-180` persists fixed error codes in `lastError`, not response bodies; DPoP only
  ever hashes an access token (`DPoP.swift:92`).
- The pairing hand-off carries no credential (`internal/pairing/qr.go:4` "never carries a token")
  and `PairingLink.parse` throws fixed, user-presentable messages (`PairingLink.kt:44-70`); the
  one message that echoes input (`"'$value' is not an HTTPS server URL"`, `:75`) is shown in the
  pairing UI and never logged.
- QuickJS `console.*` text reaches the ring on both platforms but Logcat on none
  (`MainActivity.kt:616-620` → `recordGuestLog`), so F-1 is limited to explicit `log.*` calls.

## Residuals / not covered

- Line numbers in `clients/apple/**` drift while other workers edit that tree (observed
  `SyncService.swift` shift twice during this audit); each Apple row also names the message text.
- Out of scope here by the brief: `packages/preview/src/vm.ts:151-170` mirrors guest `console.*`
  to the browser devtools console (same unsanitized shape as F-1, in a developer tool), and the
  server's own `slog` call sites (81 non-test uses) were only checked for the token-prefix gap.
- Nothing here was run on a device or simulator; the Android Logcat reachability claims (adb on a
  debuggable build, bug reports on release) are platform behaviour, not observations.
