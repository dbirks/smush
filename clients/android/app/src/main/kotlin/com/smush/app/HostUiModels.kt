package com.smush.app

import kotlinx.serialization.json.JsonObject

// Split out of AndroidHostUI.kt as a pure move refactor; AndroidHostUI.kt holds the owning
// class and all of its state.
// Host-UI state snapshots, navigation-host callbacks and the alarm-plan decision used by
// AndroidHostUI, MainActivity and the JVM unit tests.

internal enum class AlarmPlan { EXACT, WINDOW }

internal fun alarmPlan(apiLevel: Int, canExact: Boolean): AlarmPlan =
    if (apiLevel < 31 || canExact) AlarmPlan.EXACT else AlarmPlan.WINDOW

internal data class HostToastState(
    val id: Long,
    val appId: String,
    val message: String,
    val kind: String? = null,
)

internal data class HostAlertState(
    val id: Long,
    val appId: String,
    val title: String,
    val message: String?,
    val buttons: List<String>,
)

internal data class HostRecordingState(
    val id: Long,
    val appId: String,
    val maxSeconds: Int,
)

internal data class NavigationHostCallbacks(
    val isSafeMode: () -> Boolean,
    val openApp: (targetAppId: String, screen: String?, params: JsonObject?) -> Unit,
)
