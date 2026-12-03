# Android host (in progress)

`core` contains protocol models, verification and host helpers; `quickjs` wraps the shared native engine; `app` provides a Compose shell and demo guests. This is not yet a complete device host: pairing, sync, production release boot, capability integration, exhaustive schema validation, and several renderer features remain unfinished. Do not use it for real credentials or releases.

Use JDK 21 and an Android SDK with platform 37, build-tools 37.0.0, NDK 30.0.16248370 and CMake 4.1.2. Set `JAVA_HOME` and `ANDROID_HOME` to your installations, run `scripts/fetch-quickjs.sh` from the repository root, then from this directory run `./gradlew :core:test :quickjs:assembleDebug :app:assembleDebug`. The shared `engines/quickjs/shim/smush_engine.c` must also exist. CI runs instrumented tests on an emulator; no local emulator or physical phone has been tested.

For a future physical-phone build the owner must create and retain their own signing key, configure a private signing setup outside this repository, produce a signed release APK, verify its signature and install it with Android tooling on their device. No signing credentials belong in the repository. Device installation and behavior require separate owner verification.

Local toolchain observed: Temurin 21.0.13.1+2, SDK platform 37, build-tools 37.0.0, NDK 30.0.16248370, CMake 4.1.2; the tool directory occupies approximately 3.2 GiB. Gradle is 9.9.3 and AGP 9.5.3. Core JVM tests run without an emulator; Android instrumentation requires an emulator or device.
