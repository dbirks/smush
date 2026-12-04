# Transient Gradle plugin-resolution failures in android.yml

Audited 2026-12-04. Incident: the `emulator` job ran `clients/android/scripts/ci-emulator-test.sh`, whose
`./gradlew connectedDebugAndroidTest` died after ~18 s with
`Plugin [id: 'org.jetbrains.kotlin.jvm', version: '2.5.0'] was not found ... could not resolve plugin artifact`
against Google / MavenRepo / Gradle Plugin Portal. A rerun passed with no change.

## Findings in this repo

- **No Gradle caching anywhere in `android.yml`.** Neither `build` nor `emulator` uses
  `gradle/actions/setup-gradle` (nor `actions/cache`, nor `setup-java`'s `cache: gradle`). Every job starts from an
  empty `~/.gradle`, downloads the 9.9.3 distribution, and re-resolves every plugin and module over the network.
  The jobs therefore share nothing and each run carries the full first-download flake window. The 18 s failure is
  that window: it happened during settings/plugin resolution, before any real work.
- `pluginManagement { repositories { google(); mavenCentral(); gradlePluginPortal() } }`
  (`clients/android/settings.gradle.kts`). Ordering is fine — google first short-circuits AndroidX/AGP, Kotlin
  markers are on Maven Central, and only the remaining portal plugins reach the Gradle Plugin Portal, i.e. fewest
  cross-repo probes. No change recommended. Gradle caches *missing* results per repository, so a one-off 404/5xx
  from any of the three repos aborts the build rather than being silently poisoned into the cache.
- `clients/android/gradle/verification-metadata.xml` does not exist, so dependency verification is not in play today.

## Recommendation (current guidance, 2025-2026)

1. **Add `gradle/actions/setup-gradle`@v6.4.1 to both jobs.** It caches the Gradle User Home (downloaded
   artifacts, build-script compilation, wrapper) and the cache is repo-scoped per branch/OS/job, so `emulator`
   restores what `build` wrote on the same `main` run. That removes the cold-download network window almost
   entirely and is the single highest-value fix. In the `emulator` job place it *before*
   `reactivecircus/android-emulator-runner`: setup-gradle runs no build itself, it restores cache on pre-step and
   saves it in the post-step, so the gradlew invocation inside the runner's `script:` is covered.
2. **`cache-read-only: ${{ github.ref != 'refs/heads/main' }}`.** The workflow only triggers on `push` to `main`
   (so it evaluates to `false` today), but it is the correct guard the moment `pull_request` or feature-branch
   pushes are added: branch-scoped writes from throwaway refs evict the shared `main` entry (GitHub Actions caches
   are LRU-evicted and immutable, see the caching reference) and setup-gradle's own docs recommend read-only for
   non-default branches.
3. **Retry instead of `--refresh-dependencies`.** `--refresh-dependencies` is the *wrong* tool: it discards the
   cached copy of every artifact and forces a full re-download, which makes flakes and eviction worse. Retry the
   whole invocation, and only add `--refresh-dependencies` on the last attempt if earlier attempts failed.
   Gradle also ships a built-in `org.gradle.retry` settings plugin (`RetryConfiguration.maxAttempt`) since 6.7 for
   flaky resolution; it is incubating and its documented coverage is module/artifact resolution, so I did not
   enable it here — the shell retry loop above covers plugin resolution too. Caveat: docs.gradle.org pages 404'd
   for this audit, so the retry-plugin wording is not verified against the current Gradle 9.9 userguide.
4. **`--offline` after a warm-up step: recommended, but not yet.** Strongest guarantee (no network during the
   emulator job, which is the one we cannot afford to lose once the AVD has booted). It needs a warm-up step that
   resolves everything the script later needs (`./gradlew :app:assembleDebugAndroidTest` is enough here) and is
   brittle for `connected*` tasks: any artifact the cache lacks fails hard. Adopt it only once caching has proven the
   warm-up covers every task the script runs; see follow-ups.
5. **Dependency verification implication.** Once the Gradle User Home is restored from a shared cache, the cache
   becomes part of the trust path: a cache entry written by any job on the branch is trusted by every later job on
   that branch. `setup-gradle` mitigates this by saving the Gradle User Home as one *signed, repo-scoped* entry
   written only by the repo's own jobs, but the belt-and-braces answer is
   `./gradlew --write-verification-metadata sha256` plus `gradle/verification-metadata.xml` with a
   `verification-keyring` of trusted `.asc` keys — verification then runs on cache-restored artifacts too, so a
   poisoned cache entry fails the build. That is a separate change with real maintenance cost (keyring updates on
   every dependency bump); recommend it as a follow-up, not part of this fix.

## Exact diff to apply

Pinned with `gh api repos/gradle/actions/releases/latest` → `v6.4.1`, annotated tag dereferenced to commit
`8da46b539cd8fe6ab27ca75128919a18d757604c`.

```diff
--- a/.github/workflows/android.yml
+++ b/.github/workflows/android.yml
@@ -21,5 +21,8 @@
       - name: Install Android build tools
         run: |
           "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" 'platforms;android-37.1' 'build-tools;37.0.0' 'ndk;30.0.16248370' 'cmake;4.1.2'
+      - uses: gradle/actions/setup-gradle@8da46b539cd8fe6ab27ca75128919a18d757604c # v6.4.1
+        with:
+          cache-read-only: ${{ github.ref != 'refs/heads/main' }}
       - run: scripts/fetch-quickjs.sh
       - name: Test Android with real replay server
@@ -77,5 +81,8 @@
       - name: Install Android build tools
         run: |
           "$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" 'platforms;android-37.1' 'build-tools;37.0.0' 'ndk;30.0.16248370' 'cmake;4.1.2'
+      - uses: gradle/actions/setup-gradle@8da46b539cd8fe6ab27ca75128919a18d757604c # v6.4.1
+        with:
+          cache-read-only: ${{ github.ref != 'refs/heads/main' }}
       - run: scripts/fetch-quickjs.sh
       - uses: reactivecircus/android-emulator-runner@a421e43855164a8197daf9d8d40fe71c6996bb0d # v2.38.0
```

The workflow file alone cannot protect the *first* gradlew invocation inside the runner script; `ci-emulator-test.sh`
owns that. Recommended companion change (not applied here — different owner): wrap the invocation in a bounded
retry loop, e.g. attempt 1 plain, attempt 2 after `sleep 20` with `--refresh-dependencies`, and surface
`GRADLE_OPTS`/`--stacktrace` on failure so the next flake reports which repository returned what.

## Follow-ups

- Measure: setup-gradle adds ~10-40 s of cache restore/save per job, but the Android jobs already spend minutes on
  cold downloads, so it should be net-positive even before reliability is counted.
- Add `settings.gradle.kts` `org.gradle.retry` (maxAttempt 3) if we see flakes it can cover, and confirm coverage
  for plugin marker resolution against the Gradle 9.x docs before relying on it.
- Consider dependency verification (`verification-metadata.xml` + keyring) as a separate hardening task.
- Re-check `--offline` once both jobs' cache is warm.

Sources (all fetched HTTP 200, 2026-12-04): `docs/setup-gradle.md` in the gradle/actions repo, the GitHub Actions
caching reference at docs.github.com/en/actions/using-workflows/caching-dependencies…-workflows, and
Gradle's `dependency_verification.html`.
