# RR9-003: symlink-swap TOCTOU in per-app file sandboxes (research)

Scope: `clients/android/core/src/main/kotlin/com/smush/core/AppFiles.kt` (`JvmFileStorage.checked()`,
`:38-46`, `:78-83`, `:104-107`) and
`clients/apple/Packages/SmushCore/Sources/SmushCore/AppFileSandbox.swift`
(`rejectSymbolicPathComponents`, `:109-130`, `:176-229`). Both check links with `lstat`-style calls and then
re-resolve the same path with a separate open/create/rename — the classic check-then-use gap.

## 1. Android (API 26-36; repo floor minSdk 26, target 37)

**`java.nio.file.SecureDirectoryStream` is present and actually works on Android.**
- Declared "Added in API level 26": https://developer.android.com/reference/java/nio/file/SecureDirectoryStream
- Android's default `FileSystemProvider` is `sun.nio.fs.LinuxFileSystemProvider`, i.e. libcore ships the real
  Unix implementation: https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/DefaultFileSystemProvider.java
- `UnixFileSystemProvider.newDirectoryStream()` returns `UnixSecureDirectoryStream` whenever `openatSupported()`
  and `O_NOFOLLOW != 0` (always true on Android):
  https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/UnixFileSystemProvider.java
- `UnixSecureDirectoryStream` implements the operations relative to the held dirfd with `openat(..., O_NOFOLLOW)`,
  `unlinkat`, `renameat`:
  https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/UnixSecureDirectoryStream.java
  Caveats: `move()` uses plain `renameat` (no `RENAME_NOREPLACE`/`EXCL`), and a `SecureDirectoryStream` only
  protects one directory level, so a multi-component path needs one stream per component (or a final
  single-component open after the walk).

**`android.system.Os` (API 21+) + `OsConstants`:** `Os.open(String,int,int)` and `OsConstants.O_NOFOLLOW`
(API 21) exist and work, plus `lstat`, `fstat`, `readlink`, `rename`, `remove`, `symlink`, `link`, `mkdir`,
`fsync` — but **there is no `openat`/`mkdirat`/`unlinkat`/`renameat`/`fchmodat`/`linkat` at all** (checked the
current method list on https://developer.android.com/reference/android/system/Os and the field list on
https://developer.android.com/reference/android/system/OsConstants, including the API 34-36 additions:
`O_NOFOLLOW` yes; no `O_DIRECTORY`, no `O_PATH`, no `O_TMPFILE`, no `*at` calls). So `Os` gives at most an
`O_NOFOLLOW` guard on the **final** component; intermediate directory components are still re-resolved by every
later path-based call. `readlink("/proc/self/fd/<n>")` (semantics: https://man7.org/linux/man-pages/man5/proc.5.html)
lets us verify after open that the fd's resolved path is still under the app root — a post-open check, not an
atomic fix.

**Realistic need.** `noBackupFilesDir` is `/data/user/0/<pkg>/no_backup` (https://developer.android.com/training/data-storage),
owned by the app UID, mode 0700, labelled `app_data_file`; other apps are blocked by both DAC and SELinux
(https://source.android.com/docs/security/features/selinux). Only the app's own UID, root, or `adb`/`run-as`
can plant a symlink, and a guest has no symlink-creating API. Additionally, an Android escape attempt through a
planted symlink into another package's storage still hits that package's `app_data_file` label and fails
`EACCES` — the cross-app escalation the review describes is largely sealed by SELinux, not by our checks.

## 2. Apple (watchOS 10 / iOS 17 / macOS 14 floors in `Package.swift`)

- `openat(2)` is in the same man page as `open(2)`: https://keith.github.io/xcode-man-pages/open.2.html
  Flags listed there: `O_NOFOLLOW` (final component only), **`O_NOFOLLOW_ANY` — "do not follow symlinks in the
  entire path"**, i.e. one flag refusing a link in *any* component (the page states: "If `O_NOFOLLOW_ANY` is
  used in the mask and any component of the path passed to `open()` is a symbolic link then the `open()` will
  fail"), plus `O_RESOLVE_BENEATH` (`ENOTCAPABLE` if resolution escapes the `fd` directory).
- Header availability (checked real SDK headers, mirror
  https://github.com/xybp888/iOS-SDKs): `O_NOFOLLOW_ANY` (`0x20000000`) appears in `sys/fcntl.h` of the iOS 14.x
  SDK (absent in 13.6), so the constant is available from the iOS 14 / macOS 11 generation upward — comfortably
  below our floors. Macros carry no availability annotation, so Apple publishes no formal marker; the runtime
  kernel support is from the same generation. `O_RESOLVE_BENEATH`/`O_UNIQUE` only appear by the iOS 18 SDK, so
  do **not** rely on them.
- `renameatx_np` is available since iOS 10 / watchOS 3 (`sys/stdio.h`: `__IOS_AVAILABLE(10.0)
  __WATCHOS_AVAILABLE(3.0)`), i.e. everywhere for us; `RENAME_SWAP`/`RENAME_EXCL` are old, but
  **`RENAME_NOFOLLOW_ANY` (`0x10`) first appears in the iOS 15.x SDK headers** (absent in 14.5) and
  `RENAME_RESOLVE_BENEATH` is newer still: https://keith.github.io/xcode-man-pages/rename.2.html
- Swift usage (all from `Darwin`, no new dependency):

  ```swift
  import Darwin
  let anchorFd = open(filesDirectory.path, O_RDONLY | O_DIRECTORY)          // trusted anchor, once
  defer { close(anchorFd) }
  let fd = openat(anchorFd, relPath, O_RDONLY | O_NOFOLLOW_ANY)            // any-component link => ELOOP/EMLINK
  let written = openat(anchorFd, tmpName, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW_ANY, 0o600)
  renameatx_np(anchorFd, tmpName, anchorFd, baseName, UInt32(RENAME_NOFOLLOW_ANY))
  ```

  Note `Data(contentsOf:)`/`FileManager` cannot pass these flags, so hardened read/write must use POSIX fd I/O;
  the existing `FileManager` pre-checks can stay for good error codes.

## 3. Who else can create the symlink?

- **Android/watchOS/iOS:** nobody outside the app's own UID in the default deployment. Threats are (a) root or
  a compromised same-UID process, (b) `adb`/backup-restore tooling. Both already imply full read/write of the
  app's data, and on Android cross-app writes are still blocked by SELinux labelling. On iOS/watchOS the
  container is per-app and no other process writes into it (App Groups would change this; we don't use them).
- **macOS host:** weakest assumption. If the Smush host runs unsandboxed (or under a broad entitlement), any
  process of the same user can create symlinks under Application Support, so the race window is reachable
  without elevated privileges. This is the one configuration where hardening has real value.
- Guests in both brokers have no symlink-creating API and no path outside their own app root, so this stays a
  defense-in-depth item, matching the review's own "not a demonstrated guest-only escape" wording.

## 4. Recommendation

1. **Apple — fix, cheap.** Add a small `SafeFileIO` helper: single anchor `open(O_DIRECTORY)`, then
   `openat(..., O_NOFOLLOW_ANY)` for read/write (create temp with `O_CREAT|O_EXCL|O_NOFOLLOW_ANY`) and
   `renameatx_np(..., RENAME_NOFOLLOW_ANY)` for the atomic replace; keep `rejectSymbolicComponents` for error
   parity. This closes read, write and rename in one flag, and needs no per-component walk. If a runtime probe
   shows `O_NOFOLLOW_ANY`/`RENAME_NOFOLLOW_ANY` unsupported (`EINVAL`), fall back to today's behaviour plus
   `O_NOFOLLOW` on the final component and post-open `F_GETPATH` verification. **Effort: ~1 day** incl. a
   symlink-swap unit test (macOS CI, `symlink()` created by the test harness, not by a guest).
2. **Android — accept with documented rationale, plus a cheap partial guard.** `Os` cannot do this atomically;
   the correct primitive is `SecureDirectoryStream` (works on API 26+ but needs one stream per path component,
   `as?`-guarded, and does not help `Files.walk` quota accounting). Given (a) no guest symlink API, (b) 0700 +
   SELinux `app_data_file` confinement, (c) cross-app writes failing at SELinux anyway, the residual risk is a
   same-UID/root attacker who already owns the data. Minimal hardening worth doing now (≈2 h): open the final
   component with `Os.open(path, O_RDONLY|O_NOFOLLOW|O_CLOEXEC)` / `O_WRONLY|O_CREAT|O_EXCL|O_NOFOLLOW` and
   verify `readlink("/proc/self/fd/N")` stays under `base` before trusting it; keep `checked()` for error codes.
   If RR9 ever gains a shared-storage (multi-app UID) backend or an App-Groups-style Apple container, promote
   the full `SecureDirectoryStream` walk instead (**≈2 days** incl. instrumentation symlink-swap regression
   test using `Os.symlink`, plus `-race`-style repetition of the concurrent case).
3. Update `docs/reviews/rereview-9.md` disposition and `docs/STATUS.md` evidence when (1) lands.

## Sources

- https://developer.android.com/reference/java/nio/file/SecureDirectoryStream
- https://developer.android.com/reference/android/system/Os
- https://developer.android.com/reference/android/system/OsConstants
- https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/UnixSecureDirectoryStream.java
- https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/UnixFileSystemProvider.java
- https://android.googlesource.com/platform/libcore/+/refs/heads/main/ojluni/src/main/java/sun/nio/fs/DefaultFileSystemProvider.java
- https://keith.github.io/xcode-man-pages/open.2.html
- https://keith.github.io/xcode-man-pages/rename.2.html
- https://github.com/xybp888/iOS-SDKs (raw `sys/fcntl.h`, `sys/stdio.h` of iPhoneOS 13.6/14.5/15.6/16.4/18.6/26.5)
- https://raw.githubusercontent.com/apple-oss-distributions/xnu/main/bsd/sys/fcntl.h
- https://man7.org/linux/man-pages/man5/proc.5.html
- https://developer.android.com/training/data-storage · https://source.android.com/docs/security/features/selinux
