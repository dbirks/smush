#!/usr/bin/env bash
# RR12-003: two-phase evidence that a notification scheduled via the production capability
# path (AndroidHostUI.postNotification -> ScheduledNotificationStore + AlarmManager ->
# ScheduledNotificationReceiver) is delivered after the host process dies.
#
# Phase "schedule" arms an OS alarm ~20 s out and writes the allocated id to a marker in
# the app's filesDir; `am kill` (NOT force-stop, which cancels pending alarms) drops the
# host process; phase "verify" runs in a fresh instrumentation process and asserts the
# receiver posted the notification, then cancels it.
#
# Called from ci-emulator-test.sh after connectedDebugAndroidTest, so the app and test
# APKs are already installed; nothing is rebuilt or reinstalled here.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p build/outputs/androidTest-results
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
  if ! timeout 600 adb shell am instrument -w -r -e class "com.smush.app.ScheduledNotificationProcessDeathTest#${phase}Phase" -e smushPhase "$phase" "$component" > "$log" 2>&1; then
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
if ! run_phase schedule; then
  echo 'ScheduledNotificationProcessDeathTest schedule phase failed' >&2
  exit 1
fi
# NOT force-stop: force-stop cancels pending alarms. `am kill` drops the background host
# process while the OS alarm survives; the ~35 s sleep lets the alarm fire (~20 s out)
# well after the kill, before the verify phase polls for the posted notification.
adb shell am kill com.smush.app
sleep 35
if ! run_phase verify; then
  echo 'ScheduledNotificationProcessDeathTest verify phase failed' >&2
  exit 1
fi
echo 'ScheduledNotificationProcessDeathTest: notification delivered after host process death'
