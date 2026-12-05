#!/usr/bin/env bash
# Runs instrumentation and preserves the app data across the force-stop test.
set -u
cd "$(dirname "$0")/.."
./gradlew connectedDebugAndroidTest -Pandroid.injected.androidTest.leaveApksInstalledAfterRun=true
test_status=$?
mkdir -p build/outputs/androidTest-results
component=$(adb shell pm list instrumentation | tr -d '\r' | sed -n 's#^instrumentation:\(com.smush.app.test/[^ ]*\) (target=com.smush.app).*#\1#p' | head -n 1)
run_phase() {
  local phase=$1 log="build/outputs/androidTest-results/am-$1.log"
  local -a pid_arg=()
  if [ "$phase" = verify ]; then pid_arg=(-e killedPid "$app_pid"); fi
  if ! timeout 600 adb shell am instrument -w -r -e class com.smush.app.OutboxProcessDeathTest -e phase "$phase" "${pid_arg[@]}" "$component" > "$log" 2>&1; then
    cat "$log"; return 1
  fi
  cat "$log"
  tr -d '\r' < "$log" > "$log.normalized"
  # AOSP Instrument.java: session -1 is success; individual tests report 0 on success.
  grep -qx 'INSTRUMENTATION_CODE: -1' "$log.normalized" &&
    grep -qx 'INSTRUMENTATION_STATUS_CODE: 0' "$log.normalized" &&
    ! grep -Eq 'INSTRUMENTATION_STATUS_CODE: -[12]|INSTRUMENTATION_RESULT: (shortMsg|longMsg)=|FAILURES!!!' "$log.normalized"
}
if [ -z "$component" ]; then
  echo 'Instrumentation component not found' >&2
  test_status=1
elif run_phase write; then
  # Ensure a live main process exists even if the runner exited after the write phase.
  if adb shell am start -W -n com.smush.app/.MainActivity; then
    app_pid=$(adb shell pidof com.smush.app | tr -d '\r\n')
    if [[ ! "$app_pid" =~ ^[0-9]+$ ]] || ! adb shell am force-stop com.smush.app; then
      test_status=1
    elif ! run_phase verify; then
      test_status=1
    fi
  else
    test_status=1
  fi
else
  test_status=1
fi
# RR12-003: scheduled notification must be delivered after the host process dies (two phases).
if ! scripts/ci-scheduled-notification-test.sh; then
  test_status=1
fi
rm -rf build/screenshots
if ! adb pull /sdcard/Android/data/com.smush.app/files/screenshots build/screenshots; then
  rm -rf build/screenshots
  # NATIVE-015: the fallback is reported, never swallowed — the expected-file check below decides.
  if ! adb pull /storage/emulated/0/Android/data/com.smush.app/files/screenshots build/screenshots; then
    rm -rf build/screenshots
    echo '::warning::no screenshot directory could be pulled from the device' >&2
  fi
fi
ls -la build/screenshots 2>/dev/null || true

# NATIVE-015: every screenshot the instrumented tests promise to write must have arrived. The expected list
# is read from the tests themselves, so a lane that produces no visual evidence fails loudly instead of
# uploading an empty artifact directory (docs/reviews/mediums-rereview-2026-12-05.md).
mapfile -t expected_screenshots < <(
  grep -rhoE 'captureScreenshot\("[^"]+"\)' app/src/androidTest 2>/dev/null |
    sed -E 's/^captureScreenshot\("(.*)"\)$/\1/' | sort -u
)
if [ "${#expected_screenshots[@]}" -eq 0 ]; then
  echo '::error::no captureScreenshot call found in app/src/androidTest; the expected screenshot list is empty' >&2
  test_status=1
fi
for name in "${expected_screenshots[@]}"; do
  # `adb pull` may keep or drop the remote directory name, so search the pulled tree for the file.
  pulled=$(find build/screenshots -name "$name.png" -size +0c 2>/dev/null | head -n 1)
  if [ -z "$pulled" ]; then
    echo "::error::expected screenshot artifact missing or empty: clients/android/build/screenshots/$name.png" >&2
    test_status=1
  else
    echo "screenshot artifact: clients/android/$pulled ($(wc -c < "$pulled") bytes)"
  fi
done
exit "$test_status"
