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
# RR39-010: name every failed instrumented case. Until now a red emulator lane printed only
# `> Task :app:connectedDebugAndroidTest FAILED` plus the two scripted `am instrument` phases, so five
# consecutive reds each required opening the uploaded HTML artifact — which is how a production pairing
# bug (fixed by `ebce7c6`) sat undiscovered-by-log for four heads. Gradle's connected-test XML is the
# source, and the line shape matches the other lanes: `FAILED <classname>.<name>: <first message line>`.
# POSIX tools only; it never touches the exit status and never fails the script.
report_failed_tests() {
  local dir xml joined name cls msg suite count=0
  for dir in "$@"; do
    [ -d "$dir" ] || continue
    while IFS= read -r xml; do
      # Only the fallback for a testcase that carries no `classname` attribute of its own.
      suite=$(sed -n 's:.*<testsuite[^>]*[[:space:]]name="\([^"]*\)".*:\1:p' "$xml" | head -n 1)
      # One tag per line, then each opening `<testcase …>` joined to the tag that follows it, so a
      # failure and the test it belongs to meet on one line however the writer laid the file out.
      while IFS= read -r joined; do
        case $joined in *'<failure'* | *'<error'*) ;; *) continue ;; esac
        name=$(printf '%s' "$joined" | sed -n 's/.*<testcase[^>]*[[:space:]]name="\([^"]*\)".*/\1/p')
        [ -n "$name" ] || continue
        cls=$(printf '%s' "$joined" | sed -n 's/.*<testcase[^>]*[[:space:]]classname="\([^"]*\)".*/\1/p')
        [ -n "$cls" ] || cls=$suite
        msg=$(printf '%s' "$joined" | sed -n 's/.*<\(failure\|error\)[^>]*message="\([^"]*\)".*/\2/p')
        if [ -z "$msg" ]; then
          msg=$(printf '%s' "$joined" | sed -n 's/.*<\(failure\|error\)[^>]*>\([^<]*\).*/\2/p')
        fi
        # The first line of the message, whatever the writer escaped its newlines as.
        msg=$(printf '%s' "$msg" | sed -e 's/&#10;.*//' -e 's/&#xA;.*//' -e 's/&#xa;.*//' \
                             -e 's/&quot;/"/g' -e "s/&apos;/'/g" -e 's/&gt;/>/g' -e 's/&lt;/</g' \
                             -e 's/&amp;/\&/g' | tr -d '\000-\010\013\014\016-\037' | cut -c1-400)
        [ -n "$msg" ] || msg='(no failure message)'
        printf 'FAILED %s.%s: %s\n' "${cls:-unknown-class}" "$name" "$msg"
        count=$((count + 1))
      done < <(
        # Stage 1 puts every `<` at the start of a line, so a failing testcase and its `<failure>` /
        # `<error>` child are adjacent whatever layout the writer chose; stage 2 drops the blank lines
        # that split leaves behind (and the failure body's stack lines never start with `<testcase`);
        # stage 3 keeps only opening testcase tags — one ending `/>` has no children, so it passed — and
        # `N` joins each to the tag that follows it.
        sed -e 's/</\n</g' "$xml" |
          sed -e '/^[[:space:]]*$/d' |
          sed -n -e '/^<testcase/!d' -e '/\/>$/d' -e '{N;s/\n/ /;p}'
      )
    done < <(find "$dir" -name '*.xml' -type f 2>/dev/null | sort)
  done
  if [ "$count" -eq 0 ]; then
    echo 'no failed case found in the connected XML reports: the run died before writing results' >&2
  else
    echo "$count failed instrumented case(s) named above"
  fi
  return 0
}
if [ "$test_status" -ne 0 ]; then
  echo '--- failed instrumented tests (RR39-010) ---'
  report_failed_tests \
    app/build/outputs/androidTest-results/connected \
    core/build/outputs/androidTest-results/connected \
    quickjs/build/outputs/androidTest-results/connected || true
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
