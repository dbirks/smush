#!/usr/bin/env bash
# RR12-003: two-phase evidence that a notification scheduled via the production capability
# path (AndroidHostUI.postNotification -> ScheduledNotificationStore + AlarmManager ->
# ScheduledNotificationReceiver) is delivered after the host process dies.
#
# Both phases attach without restarting the target: normal instrumentation startup and
# teardown force-stop it. Kill the background process explicitly and wait for the receiver
# to post before starting the verify process.
#
# Called from ci-emulator-test.sh after connectedDebugAndroidTest, so the app and test
# APKs are already installed; nothing is rebuilt or reinstalled here.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p build/outputs/androidTest-results
adb logcat -c || true
trap 'adb logcat -d -v time > build/outputs/androidTest-results/scheduled-pd-logcat.txt || true' EXIT
component=$(adb shell pm list instrumentation | tr -d '\r' | sed -n 's#^instrumentation:\(com.smush.app.test/[^ ]*\) (target=com.smush.app).*#\1#p' | head -n 1)
if [ -z "$component" ]; then
  echo 'Instrumentation component not found' >&2
  exit 1
fi
# The receiver silently drops the notification without POST_NOTIFICATIONS; grant it up
# front (never revoke it in tests — a revoke kills the instrumentation process).
adb shell pm grant com.smush.app android.permission.POST_NOTIFICATIONS
# CI-only stabilizer: keep the app out of device idle so the inexact alarm is not deferred.
adb shell dumpsys deviceidle whitelist +com.smush.app || true
run_phase() {
  local phase=$1
  local log="build/outputs/androidTest-results/scheduled-pd-$phase.log"
  if ! timeout 600 adb shell am instrument --no-restart -w -r -e class "com.smush.app.ScheduledNotificationProcessDeathTest#${phase}Phase" -e smushPhase "$phase" "$component" > "$log" 2>&1; then
    cat "$log"
    return 1
  fi
  cat "$log"
  tr -d '\r' < "$log" > "$log.normalized"
  # AOSP Instrument.java: session -1 is success; individual tests report 0 on success.
  grep -qx 'INSTRUMENTATION_CODE: -1' "$log.normalized" &&
    grep -qx 'INSTRUMENTATION_STATUS_CODE: 0' "$log.normalized" &&
    grep -Eq 'OK \([0-9]+ tests?\)' "$log.normalized" &&
    ! grep -Eq 'INSTRUMENTATION_STATUS_CODE: -[1-4]|INSTRUMENTATION_RESULT: (shortMsg|longMsg)=|FAILURES!!!' "$log.normalized"
}
# --no-restart requires a running target process.
adb shell am start -W -n com.smush.app/.MainActivity > /dev/null
adb shell input keyevent KEYCODE_HOME
if ! run_phase schedule; then
  echo 'ScheduledNotificationProcessDeathTest schedule phase failed' >&2
  exit 1
fi
adb shell dumpsys alarm | grep -A3 -i smush > build/outputs/androidTest-results/scheduled-pd-alarm.txt || true
scheduled_pid=$(adb shell pidof com.smush.app | tr -d '\r')
if [ -z "$scheduled_pid" ]; then
  echo 'Target process missing before am kill' >&2
  exit 1
fi
# am kill only kills processes the system considers background; right after the
# instrumentation finishes the process can still count as active for a moment, so
# retry briefly, then fall back to SIGKILL through run-as (debug build). Plain
# process death keeps registered alarms; only force-stop clears them.
killed=0
for _ in $(seq 1 10); do
  adb shell input keyevent KEYCODE_HOME
  adb shell am kill com.smush.app
  sleep 1
  if [ "$(adb shell pidof com.smush.app | tr -d '\r')" != "$scheduled_pid" ]; then
    killed=1
    break
  fi
done
if [ "$killed" != 1 ]; then
  echo "am kill did not stop $scheduled_pid within 10 s; sending SIGKILL via run-as" >&2
  adb shell run-as com.smush.app kill -9 "$scheduled_pid" || true
  sleep 1
fi
if [ "$(adb shell pidof com.smush.app | tr -d '\r')" = "$scheduled_pid" ]; then
  echo 'could not stop the scheduling process' >&2
  exit 1
fi
# Allow 20 seconds until the requested time and 12 minutes after it. Poll outside
# the app so the alarm must start the receiver in a fresh process.
deadline=$((SECONDS + 740))
while ! adb shell dumpsys notification --noredact | grep 'RR12-003 scheduled notification' > /dev/null; do
  if (( SECONDS >= deadline )); then
    echo 'Timed out waiting for scheduled notification' >&2
    exit 1
  fi
  sleep 5
done
adb shell am start -W -n com.smush.app/.MainActivity > /dev/null
if ! run_phase verify; then
  echo 'ScheduledNotificationProcessDeathTest verify phase failed' >&2
  exit 1
fi
echo 'ScheduledNotificationProcessDeathTest: notification delivered after host process death'
