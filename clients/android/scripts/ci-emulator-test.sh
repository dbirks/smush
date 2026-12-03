#!/usr/bin/env bash
# Runs instrumented tests on the CI emulator and pulls screenshot evidence; exits with the test status.
set -u
cd "$(dirname "$0")/.."
./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true
test_status=$?
mkdir -p build
rm -rf build/screenshots
if ! adb pull /sdcard/Android/data/com.smush.app/files/screenshots build/screenshots; then
  rm -rf build/screenshots
  adb pull /storage/emulated/0/Android/data/com.smush.app/files/screenshots build/screenshots || true
fi
ls -la build/screenshots || true
exit "$test_status"
