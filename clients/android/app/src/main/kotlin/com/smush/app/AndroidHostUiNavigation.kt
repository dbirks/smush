package com.smush.app

import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.NavigationAction
import com.smush.core.NavigationRoute
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

// Split out of AndroidHostUI.kt as a pure move refactor; AndroidHostUI.kt holds the owning
// class and all of its state.
// Split out of AndroidHostUI.kt as a pure move refactor; see that file for the owning class.
// Per-app navigation stack mutation for the `navigation.*` actions; the caller holds no lock,
// this takes [AndroidHostUI.navLock] itself. The active-route flow is `private` on AndroidHostUI, so
// the publish goes through `publishNavigationRoute`, which routes it through `publishMain` (RR38-003).

internal fun AndroidHostUI.navigateOnStack(appId: String, action: NavigationAction): JsonObject {
    if (!supportsNavigation) {
        throw CapabilityException("UNAVAILABLE", "Navigation host is unavailable")
    }
    return synchronized(navLock) {
        val stack = navigationStacks.getOrPut(appId) { mutableListOf(NavigationRoute("root")) }
        if (stack.isEmpty()) stack.add(NavigationRoute("root"))
        when (action) {
            is NavigationAction.Push -> {
                if (stack.size >= CapabilityBroker.MAX_NAVIGATION_DEPTH) {
                    throw CapabilityException(
                        "INVALID_ARGUMENT",
                        "Navigation stack depth cannot exceed ${CapabilityBroker.MAX_NAVIGATION_DEPTH}",
                    )
                }
                val route = NavigationRoute(action.screen, action.params)
                stack.add(route)
                if (activeAppIdRef.get() == appId) {
                    publishNavigationRoute(route)
                }
                buildJsonObject {
                    put("screen", action.screen)
                    put("depth", stack.size)
                }
            }
            is NavigationAction.Replace -> {
                val route = NavigationRoute(action.screen, action.params)
                stack[stack.lastIndex] = route
                if (activeAppIdRef.get() == appId) {
                    publishNavigationRoute(route)
                }
                buildJsonObject {
                    put("screen", action.screen)
                    put("depth", stack.size)
                }
            }
            NavigationAction.Pop -> {
                val canPop = stack.size > 1
                if (canPop) {
                    stack.removeAt(stack.lastIndex)
                }
                val top = stack.last()
                if (activeAppIdRef.get() == appId) {
                    publishNavigationRoute(top)
                }
                buildJsonObject {
                    put("canPop", canPop)
                    put("screen", top.screen)
                }
            }
        }
    }
}
