# ADR-0029 vs. Android 12–15 AlarmManager reality (research only)

Researched **2026-12-04**; that is the access date of every source cited below. Scope: validate
`docs/DECISIONS.md` ADR-0029 ("scheduled notification is delivered no earlier than `at` and normally within
10 minutes after it") against Android 12–15 (API 31–35) behaviour, using official developer docs, the Android
developer guide, the Doze/standby docs, the `adb` reference, and AOSP sources (`android-15.0.0_r1`, the tag for
Android 15 / API 35; AOSP's `android15-release` branch agrees). Research only — **nothing outside this file was
changed, and no device or emulator was run.**

Code under review: `alarmPlan` / `scheduleExactOrWindow` in
`clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt` (`alarmPlan` at :59, the `setWindow(RTC_WAKEUP,
atMillis, 10 * 60_000L, …)` / `setExactAndAllowWhileIdle(…)` branches at :383–387). `minSdk = 26`, `targetSdk = 37`.

Source-location note: since the JobScheduler/AlarmManager mainline modularisation, AOSP keeps
`android.app.AlarmManager` at `apex/jobscheduler/framework/java/android/app/AlarmManager.java` and
`AlarmManagerService` at `apex/jobscheduler/service/java/com/android/server/alarm/AlarmManagerService.java`
(the old `core/java/…` and `services/core/…/alarm/…` paths 404 on `android15-release`); line numbers below are
from tag `android-15.0.0_r1`
([github.com/aosp-mirror/platform_frameworks_base](https://github.com/aosp-mirror/platform_frameworks_base)).

## Q1. Minimum window for `setWindow` on targetSdk 31+: extended, never rejected — with a near-term loophole

**Verdict: the ADR's mechanism claim is right, but "10 minutes enforced" is slightly too strong.**

- Official reference, `AlarmManager.setWindow`: "Starting with API `S`, apps should not pass in a window of less
  than 10 minutes. The system will try its best to accommodate smaller windows if the alarm is supposed to fire in
  the near future, but there are no guarantees and the app should expect any window smaller than 10 minutes to get
  **elongated** to 10 minutes."
  ([developer.android.com/reference/android/app/AlarmManager#setWindow](https://developer.android.com/reference/android/app/AlarmManager#setWindow(int,%20long,%20long,%20android.app.PendingIntent))).
- Official guide: "if your app targets Android 12 or higher, the smallest allowed window length is 10 minutes …
  `windowLengthMillis` parameter values under `600000` are typically clipped to `600000` … The system might
  accommodate smaller windows, especially if the alarm is scheduled to be triggered in the near future."
  ([developer.android.com/develop/background-work/services/alarms#inexact](https://developer.android.com/develop/background-work/services/alarms)).
- AOSP confirms the mechanism is **server-side expansion, not rejection**: `AlarmManagerService.setImpl` computes
  `minAllowedWindow = getMinimumAllowedWindow(now, trigger)` = `min(0.75 × futurity, MIN_WINDOW)`
  (`AlarmManagerService.java:1354-1357`), and when `windowLength < minAllowedWindow` it logs
  `"Window length …ms too short; expanding to …ms."` and replaces the value (`:2241-2253`). No exception is thrown.
  The enforcement is gated by the compat change `AlarmManager.ENFORCE_MINIMUM_WINDOW_ON_INEXACT_ALARMS = 185199076L`
  (`@EnabledSince(targetSdkVersion = S)`, `@hide`, `apex/…/AlarmManager.java:270-281`), so it applies to Smush
  (targetSdk 37) but **not** to apps targeting ≤ 30 (they are not rejected either; they just get the usual inexact
  fuzz).
- Two nuances:
  1. Because the enforced minimum is `min(75 % of the time-until-`at`, 10 min)`, an alarm whose `at` is less than
     ~13.3 minutes away may legitimately keep a smaller window — that is the "fires in the near future"
     accommodation. A window is never *shortened*; 10 min is only the floor, and larger windows are honoured
     (capped at 1 day, `AlarmManagerService.java:2242-2244`).
  2. The 10-minute default is `DEFAULT_MIN_WINDOW` but OEM-overridable through the DeviceConfig key `min_window`
     (`AlarmManagerService.java:681,737,934-936`); the contract should say "at least ~10 minutes", not "exactly".
- Consequences for the repo: the ADR claim "Android 12+ enforces a 10-minute minimum window, so 10 minutes is the
  tightest bound available without the special access" is **operationally correct** for a fixed 10-minute request
  (`setWindow(…, 600000, …)` is never rewritten upward and never throws). The CI test scheduling ~20 s ahead also
  benefits: with `at` ~20 s away the enforced minimum window would be ~15 s, so the requested 10-minute window is
  used verbatim and delivery lands inside `[at, at+10 min]` whenever the device is not idling (see Q3).

## Q2. Does `setWindow` need SCHEDULE_EXACT_ALARM? No

**Verdict: correct as implemented; no change needed.**

- The permission gate is keyed on exactness, not on windowing: AOSP computes `final boolean exact = (windowLength
  == 0)` and only then checks the permission (`AlarmManagerService.java:2765`); the `SecurityException "Caller …
  needs to hold SCHEDULE_EXACT_ALARM or USE_EXACT_ALARM to set exact alarms."` is reachable only when
  `needsPermission = exact` (`:2780-2829`). `setWindow` passes `windowLength > 0`.
- Official docs require the permission only for `setExact` / `setExactAndAllowWhileIdle` / `setAlarmClock`
  ("Alarms and reminders" special access, targetSdk 31+):
  [behavior-changes-12#exact-alarm-permission](https://developer.android.com/about/versions/12/behavior-changes-12#exact-alarm-permission),
  [`canScheduleExactAlarms()`](https://developer.android.com/reference/android/app/AlarmManager#canScheduleExactAlarms()).
  The `setWindow` javadoc has no `RequiresPermission` and no S-note.
- Bonus fact relevant to rescheduling: if the user *revokes* the permission, only alarms set via the exact APIs are
  deleted ("all alarms scheduled with setExact, setExactAndAllowWhileIdle and setAlarmClock will be deleted";
  [`ACTION_SCHEDULE_EXACT_ALARM_PERMISSION_STATE_CHANGED`](https://developer.android.com/reference/android/app/AlarmManager#ACTION_SCHEDULE_EXACT_ALARM_PERMISSION_STATE_CHANGED))
  — window alarms survive revocation. `alarmPlan(apiLevel, canExact)`'s `apiLevel < 31 → EXACT` branch is also
  right: "Apps targeting lower sdk versions, can always schedule exact alarms" (same javadoc; `canScheduleExactAlarms()`
  returns `true` for such callers).

## Q3. Doze: `setWindow` does NOT fire during Doze, and there is no public `setWindow` + allow-while-idle API

**Verdict: this is the ADR's real gap.**

- Doze docs, verbatim restriction: "Defers standard `AlarmManager` alarms, **including `setExact` and `setWindow`**,
  to the next maintenance window … If you need to set alarms that fire while in Doze, use
  `setAndAllowWhileIdle()` or `setExactAndAllowWhileIdle()`. Maintenance windows get less frequent over time"
  ([developer.android.com/training/monitoring-device-state/doze-standby](https://developer.android.com/training/monitoring-device-state/doze-standby)).
- There is **no public overload combining a window with allow-while-idle**: `AlarmManager` exposes exactly three
  `setWindow` overloads (API 19 `PendingIntent`, API 24 listener/`Handler`, API 34 listener/`Executor`;
  reference Summary), and `FLAG_ALLOW_WHILE_IDLE` is `@hide`
  (`apex/…/AlarmManager.java:209-217`). In fact AOSP implements `setAndAllowWhileIdle` *as* a windowed alarm:
  `setImpl(type, triggerAtMillis, WINDOW_HEURISTIC /* -1 */, 0, FLAG_ALLOW_WHILE_IDLE, …)`
  (`apex/…/AlarmManager.java:1237-1239`), where the heuristic window is `maxTriggerTime(…) = at +
  min(0.75 × futurity, 1 h)` (`AlarmManagerService.java:1361-1380`). So "window + while-idle" **is**
  `setAndAllowWhileIdle`; the trade is a looser bound (worst case `at + 1 h` even outside Doze — "In practice, the
  delivery window should generally be much smaller than that when the device is not idling", `:1375-1377`) for the
  right to fire during idle.
- While-idle quotas: the doze page states neither while-idle API "can fire alarms more than once per nine minutes,
  per app"; the javadoc says dispatch no more than ~every minute normally and "such as 15 minutes" in idle
  ([reference, `setAndAllowWhileIdle`](https://developer.android.com/reference/android/app/AlarmManager#setAndAllowWhileIdle(int,%20long,%20android.app.PendingIntent)));
  the power-management tables give "While-idle alarms: Limited to 7 per hour" under active Doze
  ([developer.android.com/topic/performance/power/power-details](https://developer.android.com/topic/performance/power/power-details)).
- The EXACT plan (`setExactAndAllowWhileIdle`) does fire during Doze (javadoc + doze page), subject to the same
  while-idle quotas. It also needs `canScheduleExactAlarms()` — already handled in `alarmPlan`.
- App Standby Buckets stack on top of all of this (same power-details tables): Active — no alarm limits; Working
  set — 10/h; Frequent — 2/h; Rare — 1/h; **Restricted — one alarm per day** (charging lifts these limits except
  for Restricted); regular alarms additionally deferred to maintenance windows while the screen is off and Doze is
  active.

## Q4. `am kill` vs force-stop on API 35: kill preserves alarms; force-stop destroys them

**Verdict: the ADR's "also after the host process dies" survives — on API 35 as on all versions, alarms are
system_server state, and plain process death does not cancel them.**

- Mechanically, `am kill` is `ActivityManagerShellCommand.runKill` → `IActivityManager.killBackgroundProcesses(pkg,
  userId)` (`ActivityManagerShellCommand.java:320-321, 1594-1610` at `android-15.0.0_r1`). The adb docs: "`am kill`
  … kills all processes associated with a package that are safe to kill … will not impact the user experience"
  ([developer.android.com/tools/adb](https://developer.android.com/tools/adb)); the public
  `killBackgroundProcesses` javadoc explicitly says the process "could … restart at any point" — contrast
  `am force-stop` ("Force-stop everything associated with package", same adb page).
- Why alarms survive a kill: the registration lives in `AlarmManagerService` (system_server), and firing is
  system-driven — "the Intent … is broadcast by the system, **automatically starting the target application if it is
  not already running**" ([AlarmManager class javadoc](https://developer.android.com/reference/android/app/AlarmManager)).
  Nothing on the process-death path removes alarms; `ACTION_PACKAGE_RESTARTED`, which `am kill` does *not* send, is
  defined precisely as: "all runtime state associated with it (processes, alarms, notifications, etc) should be
  removed" ([`Intent.ACTION_PACKAGE_RESTARTED` javadoc](https://developer.android.com/reference/android/content/Intent#ACTION_PACKAGE_RESTARTED)).
  AlarmManagerService implements exactly that: its receiver handles `ACTION_PACKAGE_RESTARTED` (among
  `PACKAGE_REMOVED`/`EXTERNAL_APPLICATIONS_UNAVAILABLE`) and calls `removeLocked(uid, …)`, dropping every alarm of
  the uid (`AlarmManagerService.java:4918, 5005-5031`). Force-stop and "Clear data" send that broadcast; the
  Settings "Force stop" button, `am force-stop`, `pm clear` and uninstall all land on this path. Community
  corroboration: [stackoverflow.com/q/19193827](https://stackoverflow.com/questions/19193827/in-android-what-is-the-difference-between-force-stop-and-kill-process),
  [android.stackexchange.com/q/45202](https://android.stackexchange.com/questions/45202/terminal-or-adb-command-to-force-stop-applications).
- This matches the repo's earlier finding that `am kill` == `killBackgroundProcesses` and only kills adj ≥
  `SERVICE_ADJ` processes (`docs/research/android-process-kill.md` §Bottom line 2, verified against branch `main`);
  unchanged at `android-15.0.0_r1`. No Android 15 behaviour change touches alarm survival on process kill. (Also
  note: after a *reboot* alarms are gone — "By default, all alarms are canceled when a device shuts down", alarms
  guide — already a documented limitation in `AndroidHostUI.kt`.)

## Q5. Is "normally within 10 minutes" true in Doze or a restricted bucket? No — and "normally" must be defined

Putting §Q1 and §Q3 together, for the **WINDOW plan** (no exact-alarm access, the default for fresh installs on
Android 13+ per the ADR itself):

| Device/app state | Delivery of `setWindow(at, 10 min)` |
|---|---|
| Awake / interactive, any bucket | within `[at, at+10 min]` (subject to OEM `min_window` and normal jitter) ✔ |
| Doze (unplugged, stationary, screen off) | **deferred to next maintenance window** — minutes-to-hours late, windows spaced further apart the longer Doze lasts ✘ |
| Standby bucket Working set / Frequent / Rare | frequency-capped to 10/2/1 alarms per hour (one alarm is fine; several queued are batched) ~✔ |
| Standby bucket Restricted (or user-set "Restricted" battery) | **one alarm per day** worst case; charging does not lift Restricted ✘ |
| Exact-permission-granted EXACT plan under Doze | fires on schedule (while-idle APIs), quota ~7/h, ≥ ~9–15 min apart — for a single reminder this is fine ✔ |

So the ADR sentence is accurate only for the non-idle common case; in exactly the situation a wrist/watch
notification cares about (phone parked on a nightstand, deep Doze) the WINDOW plan can be hours late, and in the
Restricted bucket up to ~a day. The CI test is unaffected (screen-on emulator, one alarm, 20 s out).

## Verdict and recommended changes

1. **Keep the mechanism** — ADR-0029's core choices are valid: `setWindow(…, 10 min, …)` is the tightest
   permission-free one-shot bound on targetSdk 31+ (Q1, Q2), alarms survive process death (Q4), and
   `setExactAndAllowWhileIdle` is the right EXACT plan.
2. **Amend the ADR-0029 contract wording** (Status paragraph, replace
   "delivered **no earlier than `at` and normally within 10 minutes after it**" and the matching sentence in
   `docs/sdk/devices.md:134`) with:
   > On Android a scheduled notification is delivered **no earlier than `at`**. When the device is not idling and
   > the app is not battery-restricted, delivery is within 10 minutes after `at` (or within the remaining lead time
   > for alarms less than ~13 minutes ahead). In Doze, window alarms are deferred to the next maintenance window
   > (potentially hours), and App Standby buckets can further cap alarm frequency (Working set 10/h, Frequent 2/h,
   > Rare 1/h, Restricted ~1/day). Alarms set through the exact-alarm path (`setExactAndAllowWhileIdle`, where the
   > special access is granted) fire during Doze but are rate-limited to roughly one dispatch per 9–15 minutes.
   > Delivery after a device reboot or an app force-stop is not re-armed.
3. **Optional code change** (only if Doze delivery matters for reminders — it weakens the awake-case bound, so this
   is a product call): in the `AlarmPlan.WINDOW` branch replace
   `alarmManager.setWindow(AlarmManager.RTC_WAKEUP, atMillis, 10 * 60_000L, pendingIntent)` with
   `alarmManager.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, atMillis, pendingIntent)`
   (API 23+, `minSdk = 26` — safe). That is AOSP's own "inexact alarm that fires in Doze" (Q3); the new bound is
   `at + min(0.75 × (at − now), 1 h)` outside idle, ~7 dispatches/h inside Doze, bucket caps still apply. Then
   `alarmPlan` keeps its shape, the 12-minute CI poll becomes ≤ 62-minute (or keep 10-minute bounds and choose the
   wording-only fix in (2), which is the minimal honest change). Whichever option is taken, do **not** try to use
   `setWindow` + `FLAG_ALLOW_WHILE_IDLE` directly — the flag is `@hide`, the overload combination does not exist,
   and the same `PendingIntent` cannot carry two alarms anyway (a second `set*` for the same sender cancels the
   first).
4. **No change needed** to the `apiLevel < 31 → EXACT` mapping, the 10-minute literal, or `docs/sdk/devices.md`
   beyond the wording in (2).
