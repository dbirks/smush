# Android host (in progress)

`core` contains protocol models, verification and host helpers; `quickjs` wraps the shared native engine; `app` provides a Compose shell. Pairing stores credentials and the trust root encrypted with Android Keystore. Foreground sync uses the enrollment trust root to verify releases, downloads and verifies objects, stages them in ReleaseCache, attempts a timed boot, and sends deployment acknowledgments. The shell lists installed releases, opens apps, renders local release images, and offers local SQLite data wipe. Refresh rotates credentials after an authentication failure.

This integration is unfinished: the guest bridge does not yet connect SQLite storage or capability grants, sync and acknowledgment recovery need reliable retry handling, and the end-to-end pairing/install instrumentation tests are absent. Sync and release installation have not been exercised against a running server. Do not use this host for real credentials or releases.

Use JDK 21 and Android SDK platform 37.1, build-tools 37.0.0, NDK 30.0.16248370 and CMake 4.1.2. Set `JAVA_HOME` and `ANDROID_HOME`, run `scripts/fetch-quickjs.sh` from the repository root, then from this directory run `./gradlew :core:test :app:compileDebugKotlin :app:compileDebugAndroidTestKotlin :app:assembleDebug`. The shared `engines/quickjs/shim/smush_engine.c` must also exist.

Locally, JVM tests, app and instrumentation Kotlin compilation, and debug APK assembly have run with API 37.1. Instrumented pairing and release installation tests have not been implemented. CI configuration exists, but no CI result was observed for these changes. No emulator or physical phone has been tested.

For a physical-phone build the owner must create and retain their own signing key, configure a private signing setup outside this repository, produce a signed release APK, verify its signature and install it with Android tooling. No signing credentials belong in the repository. Device installation and behavior require separate owner verification.

Sync may include `trustRotations`, an ordered array of `{statement, signature}` records. Each statement is verified with its pinned predecessor before its new Ed25519 public key is retained; the full chain must validate before any new keys are saved. The current server sync schema does not yet expose this optional field.

The Android outbox stores queued intents in an app-private SQLite database before acknowledging enqueue. Foreground and manual sync recheck pairing, grants and installed generation before replay. Job submissions retain their idempotency key; provider and connection endpoints do not provide the same replay guarantee. The capability registry does not define `outbox.export`. The SQLite restart test is instrumented and must be run on an emulator or device; compilation alone does not exercise it.
