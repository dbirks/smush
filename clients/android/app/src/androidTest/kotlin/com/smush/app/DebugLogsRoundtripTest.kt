package com.smush.app

import android.content.Context
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.DebugCommandEnvelope
import com.smush.core.DebugCommandResultPayload
import com.smush.core.DebugErrorCode
import com.smush.core.DebugLogEntry
import com.smush.core.DebugServerSession
import com.smush.core.DebugSessionClient
import com.smush.core.DebugSessionStore
import com.smush.core.DebugTargetState
import com.smush.quickjs.QuickJsEngine
import java.security.MessageDigest
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith

/**
 * AC-23 (`RR11-003`): guest logs reach the per-app debug log ring and come back out through a `logs`
 * debug command.
 *
 * One fixture app writes two ways. `console.log` arrives as a QuickJS `type == "log"` message, which
 * `MainActivity.RunningApp` routes through [recordGuestLog]; `log.info` is a bridge call that
 * [HostBridge] hands to the platform sink and to the same ring. The assertions read
 * [DebugTargets.logRing] directly and through a real [DebugSessionClient] `logs` command, so the
 * per-app scoping the command enforces is covered with it: a neighbour install reads nothing, and a
 * command naming that neighbour is refused instead of answered with app A's lines.
 *
 * Runs on the CI emulator only (`android.yml` `emulator` job); it was not executed here.
 */
@RunWith(AndroidJUnit4::class)
class DebugLogsRoundtripTest {
    private lateinit var context: Context

    @Before
    fun setUp() {
        context = InstrumentationRegistry.getInstrumentation().targetContext
        DebugTargets.logRing.clear()
    }

    @After
    fun tearDown() {
        DebugTargets.logRing.clear()
        context.deleteDatabase(storeName(APP_A))
        context.deleteDatabase(storeName(APP_B))
    }

    @Test
    fun guestLogsFromOneAppRoundTripThroughTheLogsCommandAndStayScopedToIt() {
        val entries = runFixtureAppThroughProductionBridge(APP_A)

        // Three guest console messages and one log.info call, all recorded for that install only.
        assertEquals(
            "expected the fixture's four lines, saw: ${entries.map { it.message }}",
            4,
            entries.count { it.message.contains(MARKER) },
        )
        assertTrue("console level lost", entries.any { it.level == "info" && it.message.startsWith(CONSOLE_PREFIX) })
        assertTrue("warn level lost", entries.any { it.level == "warn" && it.message.startsWith(LONG_PREFIX) })
        assertTrue("unknown console level not recorded as info", entries.any { it.level == "info" && it.message.startsWith(BOGUS_PREFIX) })
        assertTrue("`log.info` never reached the ring", entries.any { it.message.startsWith(CAPABILITY_PREFIX) })
        assertTrue("every entry belongs to the app that wrote it", entries.all { it.appId == APP_A })

        // The ring is per install: a neighbour reads empty, and so does a caller with no app id.
        assertEquals("another install must not read app A's lines", emptyList<String>(), DebugTargets.logRing.recentLogs(APP_B, 10).map { it.message })
        assertEquals("a null app id must not read anything", emptyList<String>(), DebugTargets.logRing.recentLogs(null, 10).map { it.message })

        // An oversized guest line is stored truncated, not dropped, so entries stay bounded.
        val longLine = entries.first { it.message.startsWith(LONG_PREFIX) }
        val longBytes = longLine.message.toByteArray(Charsets.UTF_8).size
        assertTrue("oversized line was truncated away entirely", longLine.message.isNotEmpty())
        assertTrue("ring entry outgrew the ${LogRing.MAX_ENTRY_BYTES}-byte per-entry cap ($longBytes)", longBytes <= LogRing.MAX_ENTRY_BYTES)

        // The same entries out through the protocol, scoped to the requested app.
        val client = logsClient(APP_A)
        val messages = loggedMessages(client.execute(DebugCommandEnvelope("cmd-logs", "sess-logs", "logs")))
        assertTrue("`logs` missed the console line", messages.any { it.startsWith(CONSOLE_PREFIX) })
        assertTrue("`logs` missed the log.info call", messages.any { it.startsWith(CAPABILITY_PREFIX) })
        assertEquals("`logs` answered for four entries", 4, messages.size)
        assertEquals(
            "a command naming another install must be refused",
            DebugErrorCode.DENIED,
            client.execute(DebugCommandEnvelope("cmd-logs-b", "sess-logs", "logs", appId = APP_B)).error?.code,
        )
        assertTrue(
            "app B's own target reads nothing",
            loggedMessages(logsClient(APP_B).execute(DebugCommandEnvelope("cmd-logs-self", "sess-logs", "logs"))).isEmpty(),
        )
    }

    /**
     * Runs [FIXTURE] in the production engine over the production bridge, wiring the two exactly as
     * `MainActivity.RunningApp` does: `bridge.request` to [HostBridge], `log` to [recordGuestLog].
     */
    private fun runFixtureAppThroughProductionBridge(appId: String): List<DebugLogEntry> {
        val replies = CopyOnWriteArrayList<String>()
        lateinit var dispatcher: HostBridge
        val storage = AppStorage(context, appId)
        val engine = QuickJsEngine { message ->
            val obj = runCatching { Json.parseToJsonElement(message).jsonObject }.getOrNull() ?: return@QuickJsEngine
            when (obj["type"]?.jsonPrimitive?.content) {
                "bridge.request" -> dispatcher.post(message)
                "log" -> recordGuestLog(
                    appId,
                    (obj["level"] as? JsonPrimitive)?.contentOrNull,
                    (obj["message"] as? JsonPrimitive)?.contentOrNull,
                )
                "guest.reply" -> replies.add(obj.getValue("requestId").jsonPrimitive.content)
            }
        }
        try {
            dispatcher = HostBridge(storage, { setOf("log") }, sinks = BridgeSinks.forStorage(storage), appId = appId) { response ->
                runCatching { engine.deliver(response) }
            }
            engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS).join()
            engine.eval(FIXTURE.replace("%MARK%", MARKER)).join()
            engine.start().join()
            engine.setSliceMs(0).join()
            val deadline = System.currentTimeMillis() + TIMEOUT_MS
            while (replies.isEmpty() && System.currentTimeMillis() < deadline) Thread.sleep(20)
            assertEquals("the fixture's log.info call must have been answered", listOf("cap-1"), replies.toList())
            return DebugTargets.logRing.recentLogs(appId, 50)
        } finally {
            runCatching { dispatcher.close() }
            runCatching { engine.close() }
            runCatching { storage.close() }
        }
    }

    /** A `logs` client over the real ring with no server session; `execute` is host-local. */
    private fun logsClient(appId: String) = DebugSessionClient(
        sessionStore = object : DebugSessionStore {
            override fun load(): DebugServerSession? = null
            override fun updateTokens(accessToken: String, refreshToken: String?) = Unit
        },
        deviceKeyProvider = { null },
        targetProvider = {
            DebugTargetState(
                isSafeMode = false,
                appId = appId,
                target = AppDebugTarget(
                    appId = appId,
                    instanceToken = Any(),
                    treeProvider = { null },
                    dispatcher = { },
                ),
            )
        },
        logSource = DebugTargets.logRing,
    )

    private fun loggedMessages(result: DebugCommandResultPayload): List<String> {
        assertTrue("`logs` failed: ${result.error}", result.ok)
        return result.result!!.jsonObject.getValue("logs").jsonArray.map {
            it.jsonObject.getValue("message").jsonPrimitive.content
        }
    }

    private companion object {
        const val APP_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        const val APP_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
        const val MARKER = "RR11003MARK"
        const val CONSOLE_PREFIX = "console $MARKER"
        const val BOGUS_PREFIX = "bogus $MARKER"
        const val LONG_PREFIX = "long $MARKER"
        const val CAPABILITY_PREFIX = "capability $MARKER"
        const val TIMEOUT_MS = 20_000L

        /** The database name `AppStorage` derives for one install. */
        fun storeName(appId: String): String =
            "smush-${MessageDigest.getInstance("SHA-256").digest(appId.toByteArray(Charsets.UTF_8)).joinToString("") { "%02x".format(it) }}.db"

        /**
         * Guest on the same `__smushHost` contract as the SDK bundle: it posts the four guest log
         * lines a running app produces — `console.log`, a console call with a level outside the
         * protocol's four, an oversized console line, and a `log.info` bridge call with structured
         * data — then echoes every bridge response back as `guest.reply`.
         */
        val FIXTURE = """
            (function () {
              var marker = "%MARK%";
              var longLine = 'long ' + marker;
              while (longLine.length < 6000) longLine += '-padding-';
              globalThis.__smushGuest = {
                start: function () {
                  __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
                  __smushHost.post(JSON.stringify({ type: "log", level: "info", message: 'console ' + marker }));
                  __smushHost.post(JSON.stringify({ type: "log", level: "shout", message: 'bogus ' + marker }));
                  __smushHost.post(JSON.stringify({ type: "log", level: "warn", message: longLine }));
                  __smushHost.post(JSON.stringify({
                    type: "bridge.request",
                    request: {
                      v: 1, requestId: "cap-1", method: "log.info", methodVersion: 1,
                      args: { message: 'capability ' + marker, data: { code: 'RR11003MARK' } }
                    }
                  }));
                },
                receive: function (raw) {
                  var msg = JSON.parse(raw);
                  if (msg.type !== "bridge.response") return;
                  __smushHost.post(JSON.stringify({
                    type: "guest.reply", requestId: msg.response.requestId, response: msg.response
                  }));
                }
              };
            })();
        """.trimIndent()
    }
}
