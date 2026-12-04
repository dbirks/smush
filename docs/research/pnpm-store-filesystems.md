# pnpm store selection across filesystems (input for M2-002)

Research task for `internal/build/frozen.go` `hostStoreDir` / `InstallDeps` (`--store-dir`,
`SMUSH_BUILD_STORE_DIR`). Mix of upstream docs, upstream source, and live probes.

Probed host: Linux, pnpm `12.23.0` (`packageManager` pin in the root `package.json`), Node `v26.13.0`.
Filesystems on the probe host: `/home` = btrfs subvolume `@home`; `/` = the *same* btrfs device but
subvolume `@`; `/tmp`, `/dev/shm`, `/run/user/1000` = tmpfs. Home store: `<home>/.local/share/pnpm/store/v11`
(`PNPM_HOME=<home>/.local/share/pnpm`, no `storeDir` in any rc file). `<home>` below is the
user's home directory redacted; the repo is checked out at `<repo>`.

## 1. How pnpm chooses the store (v10–v12)

`storeDir` is a *machine-level* setting. If it is not set explicitly, pnpm derives it per
**project** from the project root (`pkgRoot`), by *attempting a hard link*, not by comparing device
numbers:

1. Probe: create a temp file in `pkgRoot`, create a temp directory under the pnpm home store, `link(2)`
   between them. If it succeeds → the home store (`$PNPM_HOME/store`, or
   `$XDG_DATA_HOME/pnpm/store`, or the platform default).
2. Otherwise walk from the filesystem root toward the project and take the first ancestor that
   accepts the hard link (the "mount point"); walk one level further if that parent is also linkable.
   Store → `<mount point>/.pnpm-store`.
3. If the only linkable directory *is* the project root → the store goes inside the project
   (the exact location is version-dependent, §4).

Sources: setting docs (<https://pnpm.io/settings/store>, "The store should be always on the same disk on
which installation is happening, so there will be one store per disk … If there is no home on the disk,
then the store is created at the root of the filesystem"); v11 TS implementation
`pnpm11/store/path/src/index.ts` (<https://github.com/pnpm/pnpm/blob/v12.23.0/pnpm11/store/path/src/index.ts>);
v12 Rust implementation `pnpm/crates/config/src/store_path.rs` + `store_path/tests.rs`
(<https://github.com/pnpm/pnpm/blob/v12.23.0/pnpm/crates/config/src/store_path.rs>) whose header comment
states the same three steps and names the issue <https://github.com/pnpm/pnpm/issues/13525>;
cross-volume fallback is intentional per <https://github.com/pnpm/pnpm/issues/7050> (maintainer:
"the reported behavior is intentional") and <https://github.com/pnpm/pnpm/issues/1515>.

Two consequences that matter here:

* **The probe is a real `link(2)`.** On btrfs, hard links do not cross subvolumes, so a project on the
  `@` subvolume and a store on `@home` are "different volumes" to pnpm even though both are `/dev/sda2`:

  ```console
  $ cd /var/tmp/smush-probe-v && pnpm store path        # btrfs subvol @, same device as /home
  /var/tmp/.pnpm-store/v11
  ```

* **The answer depends on the cwd (project root), not on the user.** `pnpm store path` never fails;
  it prints a different store per directory it is run from. The project root is discovered by walking
  up from the cwd, and an ancestor directory containing `node_modules` counts as a project root:

  ```console
  $ mkdir -p /dev/shm/node_modules /dev/shm/h/work && cd /dev/shm/h/work && pnpm store path
  /dev/shm/node_modules/.pnpm-store/v11
  $ rmdir /dev/shm/node_modules && pnpm store path
  /dev/shm/.pnpm-store/v11
  ```

  (The store directory itself is *not* created by `pnpm store path`.)

## 2. Probe matrix (observed, this host)

| cwd / `--dir` | filesystem | `pnpm store path` (pnpm 12.23.0) |
| --- | --- | --- |
| `<home>` | btrfs `@home` | `<home>/.local/share/pnpm/store/v11` |
| `<repo>` (this repo) | btrfs `@home` | `<home>/.local/share/pnpm/store/v11` |
| `mktemp -d` under `/tmp` (empty) | tmpfs | `/tmp/node_modules/.pnpm-store/v11` |
| `/tmp/<project with node_modules>` | tmpfs | `/tmp/.pnpm-store/v11` |
| `/dev/shm/<empty dir>` | tmpfs | `/dev/shm/.pnpm-store/v11` |
| `/run/user/1000/<empty dir>` (`$XDG_RUNTIME_DIR`) | tmpfs | `/run/user/1000/.pnpm-store/v11` |
| `/var/tmp/<empty dir>` | btrfs `@` | `/var/tmp/.pnpm-store/v11` |

Notes on the first `/tmp` row: the `node_modules` component is not a typo — `$TMPDIR` is `/tmp`, `/tmp` is
a different filesystem from the home store, and an unrelated `/tmp/node_modules` directory left there by
another build made pnpm resolve the project root to `/tmp` itself, which triggers the
"store inside the project" fallback (§4). With that directory removed the same command prints
`/tmp/.pnpm-store/v11`. Both are tmpfs paths, i.e. **not** the host user's store.

Setting overrides, observed with the same command:

| Override | Result |
| --- | --- |
| `--store-dir <base>` (CLI, any cwd) | `<base>/v11` — deterministic, wins over everything below |
| `--config.store-dir=<base>` | `<base>/v11` (still accepted in v12) |
| `PNPM_CONFIG_STORE_DIR=<base>` (v12 config env) | `<base>/v11` |
| `pnpm-workspace.yaml` `storeDir:` | **honoured** → `<file value>/v11`; suppressed by `--ignore-workspace` |
| `.npmrc` `store-dir=` / `storeDir=` | **ignored** in v12 (`.npmrc` is read for auth/registry/TLS/proxy only, <https://pnpm.io/settings>) |
| `PNPM_HOME=/dev/shm/ph1` (cwd on btrfs) | `<home>/.pnpm-store/v11` — the override is *discarded*, the store is relocated to a linkable directory (which is `$HOME`, because `/home` is not writable by the user) |
| `XDG_DATA_HOME=/dev/shm/xdg1` (cwd on btrfs) | same relocation, `<home>/.pnpm-store/v11` |

The `pnpm-workspace.yaml` row is the reason M2-002 keeps `hostStoreDir` out of the project directory:
a project file still redirects the store on current pnpm. `.npmrc` no longer does, but the server must
support the pinned `packageManager` and any host pnpm, so the empty-directory probe stays.

## 3. Explicit `--store-dir` on a different filesystem: copy, and `--offline` still works

Verified with a two-package scratch project (dependency content in the btrfs home store, project copied
to tmpfs):

```console
$ cd /tmp/<project> && pnpm install --frozen-lockfile --offline --ignore-scripts \
      --store-dir <home>/.local/share/pnpm/store
Lockfile is up to date, resolution step is skipped
Packages are copied from the content-addressable store to the virtual store.
  Content-addressable store is at: <home>/.local/share/pnpm/store/v11
  Virtual store is at:             node_modules/.pnpm
Done in 22ms
$ stat -c 'links=%h' node_modules/.pnpm/is-plain-obj@4.1.0/node_modules/is-plain-obj/index.js
links=1
```

* Copy instead of hard link: **yes** (`links=1`; the same install on the store's own filesystem gives
  `links=2`/`links=3`). pnpm states it in the progress line instead of warning, which matches the docs:
  "It is possible to set a store from a different disk but in that case pnpm will copy packages from the
  store instead of hard-linking them" (<https://pnpm.io/settings/store>).
* `--offline` with a cross-filesystem store: **works** — it resolves everything from that store's index,
  only the file materialisation differs. A missing package fails as before with
  `ERR_PNPM_NO_OFFLINE_TARBALL`, whose hint is "run an online install first to populate the store"
  (<https://pnpm.io/cli/install>).
* `--frozen-store` (v12, opens the store's `index.db` immutable and suppresses store writes,
  <https://pnpm.io/settings/store#frozenstore>) also worked in the same cross-filesystem offline install,
  so an offline verification install does not need write access to the host store.
* Cost: with the copy target on tmpfs the verification install consumes RAM. This repo's `node_modules`
  is 207 MB / 209 packages and `/tmp` is a 7.8 GB tmpfs with 3.6 GB free, so a link-free verification
  install is a real memory/disk event, not a metadata-only one.
* pnpm only warns about the *fallback* case (relocating off the home store) — v12.23.0 emits
  `The store at <home>/.local/share/pnpm/store/v11 is not used because packages cannot be hard linked
  from it into this project. Using the store at /tmp/.pnpm-store/v11 instead. Set storeDir to choose the
  store.` when no `--store-dir` is given (upstream change
  <https://cdn.jsdelivr.net/npm/pnpm@12.8.0/CHANGELOG.md>, `#14505`). An *explicit* cross-filesystem
  `--store-dir` produces no warning, only the "copied" progress line.

## 4. Version differences for the "only the project accepts links" fallback

| pnpm | fallback location | source |
| --- | --- | --- |
| 10.x | home store (`storeInHomeDir`), i.e. silently copies | `store/store-path/src/index.ts` at tag `v10.34.1` (`if (dirsAreEqual(pkgRoot, mountpoint)) return storeInHomeDir`) |
| 11.x | `<project root>/.pnpm-store` | `pnpm11/store/path/src/index.ts` (no project-root special case) |
| 12.x | `<project root>/node_modules/.pnpm-store` — deliberately different from v11, "where the project's VCS ignores it"; switching a project between the two CLIs fails `pnpm add/remove/update` with `ERR_PNPM_UNEXPECTED_STORE` until `pnpm install` recreates `node_modules` | `pnpm/crates/config/src/store_path.rs` header comment; docs <https://pnpm.io/settings/store> |

Suffixes also differ (`v10` for the v10 layout, `v11` for the v11/v12 layout); all are stripped by
`storeVersionSuffix` in `frozen.go` and re-added by pnpm, which is the right handling — passing the base
path is what `--store-dir` expects (`pnpm store path --store-dir <base>` prints `<base>/v11`).

## 5. What this means for `hostStoreDir`

`hostStoreDir` documents itself as returning "the pnpm content store of the *host user*", and
`DepsOptions.StoreDir` says it exists so that an offline install in a temp copy cannot "look in a
different, empty store". The probe directory it uses comes from `os.MkdirTemp("", …)`, i.e. `$TMPDIR`,
`/tmp` here, which is tmpfs on this host. §2 shows that on this host the probe returns
`/tmp/node_modules/.pnpm-store` (or `/tmp/.pnpm-store`), never `<home>/.local/share/pnpm/store`. So:

1. The returned store is **not the host user's store** whenever `$TMPDIR` is not on the store's
   filesystem — tmpfs `/tmp`, `PrivateTmp=`, containers, macOS extra volumes and btrfs subvolume splits
   all do this. It is also **not the store `smush deps install` populated** (that runs with
   `cmd.Dir = <project dir>`, so it gets the home store) → the offline verification install gets
   `ERR_PNPM_NO_OFFLINE_TARBALL` even though the packages are on the machine. This is the symptom
   `docs/AGENT-WORKFLOW.md:309-315` tells users to work around with `SMUSH_BUILD_STORE_DIR`, but here the
   mismatch comes from `$TMPDIR`, not from where the project sits.
2. The answer is **not stable**: it depends on unrelated files in `/tmp` (§1, §2 row 3), and on a shared
   host a store path under a world-writable directory is inside nobody's trust domain — pnpm requires the
   store to be permission-protected precisely because linked files and `index.db` are trusted
   (<https://pnpm.io/settings/store>).
3. Hard linking is **impossible by construction** on this host: `copyProjectForVerification` also uses
   `os.MkdirTemp("", …)`, so the install target is on tmpfs while the populated store is on btrfs. Even a
   "correct" host-store probe would only trade a failing install for a copying install.

**Recommendation (answer to the task's question): no — do not run `pnpm store path` from a directory on
the project's filesystem.** Two reasons, and a different fix:

* Wrong anchor. The store that can be linked is the one on the filesystem the *install writes into*,
  which is the verification copy, not the project (the project's `node_modules` is only compared, never
  linked). A project-filesystem probe is only accidentally right when project FS == `$TMPDIR` FS ==
  store FS, and it is exactly the anchor M2-002 removed: §2 shows a project `pnpm-workspace.yaml` still
  redirects `storeDir` on pnpm 12.23.0, so the probe must keep running in an empty directory.
* Better: make the two filesystem decisions explicitly, in this order.
  1. `SMUSH_BUILD_STORE_DIR` stays the primary, deterministic answer (already implemented). §3 shows an
     explicit store on another filesystem is *functional* (copies, `--offline` honoured), so the fallback
     no longer has to guess a location — it only has to decide whether copying is acceptable.
  2. Anchor the temp copy to the chosen store instead of to `$TMPDIR`: create the verification copy under
     a server-owned directory on the store's filesystem (a sibling of the store, e.g.
     `<dirname(store)>/tmp`, or a new `SMUSH_BUILD_TMP_DIR` whose default is derived that way). On this
     host that means the copy lands on btrfs next to the home store and the install hard links — no RAM
     use, no cold store, no cross-user path. Keep the probe itself in an empty directory on that same
     filesystem (i.e. `os.MkdirTemp(<copy base>)`, not `os.MkdirTemp("")`), so probe cwd and install
     target cannot drift apart again.
  3. If the copy must stay in `$TMPDIR` (read-only or tiny data filesystem), then the store is
     necessarily cold: say so in the diagnostic instead of retrying — recommend
     `SMUSH_BUILD_STORE_DIR=<dir on $TMPDIR fs>` plus one online `smush deps install`, or
     `AllowNetwork`, and note that the install will copy. Adding `--frozen-store` to the offline
     verification install is worth doing either way: §3 shows it works cross-filesystem and it removes
     the last write channel from an untrusted project's install into the host's store.
  4. Operationally, the cheapest immediate mitigation is to run `smush serve`/`smush build` with
     `TMPDIR` on the same filesystem as the store — that single environment change makes today's code
     return the host store and hard link, and it is worth a line in `docs/AGENT-WORKFLOW.md`.

Also worth recording for M2-002: `InstallDeps` replaces `HOME` with a temp directory but exports
`XDG_DATA_HOME`/`XDG_CACHE_HOME` from the real home, so the *install* sees the real home store as its
default while the *probe* sees the server's real `PNPM_HOME`. §2 shows that a `PNPM_HOME`/`XDG_DATA_HOME`
pointing off the project's filesystem is silently discarded by pnpm, so the two paths can disagree
without any error; pinning `--store-dir` (already done when `hostStoreDir` returns non-empty) is the only
way to keep them the same.

## 6. Open items / follow-ups

* `docs/AGENT-WORKFLOW.md` recommends `--config.store-dir=DIR` for the standalone scaffold flow; still
  accepted by pnpm 12.23.0 (probe, §2), but the docs at <https://pnpm.io/settings> no longer list the
  `--config.` escape hatch. Fine to keep, worth a note that it is not a documented interface.
* `docs/AGENT-WORKFLOW.md:309-315` attributes `ERR_PNPM_NO_OFFLINE_TARBALL` only to a project on a
  different filesystem; §5 shows `$TMPDIR` alone can cause it. Owner of that file should extend the
  paragraph when M2-002 work lands (not edited here — out of scope for this task).
* Not probed: `nodeLinker=hoisted`/`pnp` store behaviour, `pnpm store prune` on a relocated store,
  Windows drive-letter behaviour, and `pnpm` v10/v11 binaries (only 12.23.0 is installed here); the v10/v11
  rows in §4 come from source at those tags, not from execution.
* Reproduced on one host with one tmpfs/one btrfs pairing; the *mechanism* (hard-link probe) is the
  portable part, the printed paths are not.

## Sources

* Store settings, per-disk rule, copy fallback, trust requirement, `frozenStore`: <https://pnpm.io/settings/store>
* Settings sources and precedence in v12 (`.npmrc` = auth/registry/TLS/proxy only; `storeDir` is machine-level): <https://pnpm.io/settings>
* `pnpm install` flags (`--offline`, `--store-dir`, `--frozen-store`): <https://pnpm.io/cli/install>
* v12 store resolution + project-root fallback, incl. `node_modules/.pnpm-store`: <https://github.com/pnpm/pnpm/blob/v12.23.0/pnpm/crates/config/src/store_path.rs>
* v11 implementation kept in the v12 tree: <https://github.com/pnpm/pnpm/blob/v12.23.0/pnpm11/store/path/src/index.ts>
* v10 implementation (home-store fallback when the project root is the mount point): <https://github.com/pnpm/pnpm/blob/v10.34.1/store/store-path/src/index.ts>
* Cross-volume store choice is intentional: <https://github.com/pnpm/pnpm/issues/7050>; original multi-filesystem limitation: <https://github.com/pnpm/pnpm/issues/1515>; store-inside-project rationale: <https://github.com/pnpm/pnpm/issues/13525>
* v12 relocation warning (`#14505`) and Docker/overlayfs copy note: <https://cdn.jsdelivr.net/npm/pnpm@12.8.0/CHANGELOG.md>, <https://pnpm.io/docker>
* Hard links / disk usage: <https://pnpm.io/faq>
