package com.smush.app

import com.smush.core.DeviceConfig
import com.smush.core.InMemoryNotificationRateLimiter
import com.smush.core.KeyValueStorage
import com.smush.core.StorageOp
import com.smush.core.StoragePage
import com.smush.core.applyStorageTransaction
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import org.junit.Test

/**
 * Log-privacy audit fixes F-1/F-5/F-6 on the Android host: guest `log.*` text is sanitized before
 * it reaches Logcat or the debug ring, and the Logcat mirror runs only on debuggable builds.
 */
class AndroidLogSinkTest {
    private val access = "smush_dat_" + "a".repeat(43)
    private val refresh = "smush_drt_" + "B".repeat(43)
    private val admin = "smush_adm_" + "C".repeat(43)
    private val jwt = "eyJhbGciOiJIUzI1NiJ9" +
        ".eyJzdWIiOiJkZXZpY2UtdXNlci0xMjM0Iiwibm9uY2UiOiJkZWFkYmVlZjAwMDAifQ" +
        ".dTn9X2r9Q0sCJ6Zr6D3vLzYwKkVjTHFEYQ8d3Xw9Zq"

    private class MemoryStorage : KeyValueStorage {
        val values = sortedMapOf<String, String>()
        override fun get(key: String): String? = values[key]
        override fun set(key: String, value: String) { values[key] = value }
        override fun delete(key: String) { values.remove(key) }
        override fun keys(prefix: String?, limit: Int, cursor: String?): StoragePage {
            val matching = values.keys
                .filter { (prefix == null || it.startsWith(prefix)) && (cursor == null || it > cursor) }
                .sorted()
            return StoragePage(matching.take(limit), false, null)
        }
        override fun transaction(ops: List<StorageOp>) = applyStorageTransaction(this, ops)
    }

    private val responses = LinkedBlockingQueue<JsonObject>()

    private fun bridge(appId: String): HostBridge = HostBridge(
        MemoryStorage(),
        { emptySet() },
        sinks = BridgeSinks(
            haptic = { true },
            log = { _, _, _ -> },
            deviceInfo = { Json.parseToJsonElement(HostBridgeMethodsTestDeviceInfo) },
        ),
        config = { DeviceConfig.EMPTY_RESULT },
        appId = appId,
        notificationLimiter = InMemoryNotificationRateLimiter(),
    ) { responses.add(Json.parseToJsonElement(it).jsonObject.getValue("response").jsonObject) }

    private fun call(host: HostBridge, method: String, args: String): JsonObject {
        val requestId = "$method-" + System.nanoTime()
        host.post(
            """{"type":"bridge.request","request":{"v":1,"requestId":"$requestId",""" +
                """"method":"$method","methodVersion":1,"args":$args}}""",
        )
        return responses.poll(3, TimeUnit.SECONDS) ?: throw AssertionError("no bridge.response for $method")
    }

    @Test fun sanitizeRedactsPlatformTokenPrefixes() {
        val out = AndroidLogSink.sanitize("admin $admin access $access refresh $refresh")
        assertFalse("out: $out", out.contains("aaaa"))
        assertFalse("out: $out", out.contains("BBBB"))
        assertFalse("out: $out", out.contains("CCCC"))
        assertEquals("admin smush_adm_[redacted] access smush_dat_[redacted] refresh smush_drt_[redacted]", out)
    }

    @Test fun sanitizeKeepsProseThatOnlyNamesAPrefix() {
        // Real token bodies are 43 base64url chars; a bare prefix in prose stays readable.
        val text = "rotate smush_dat_ and smush_drt_ on renewal"
        assertEquals(text, AndroidLogSink.sanitize(text))
    }

    @Test fun sanitizeRedactsAuthSchemeCredentials() {
        val out = AndroidLogSink.sanitize("header Bearer fakefakefakefake and DPoP fakefakefakefake too")
        assertEquals("header [redacted] and [redacted] too", out)
    }

    @Test fun sanitizeRedactsJwtShapedStrings() {
        val out = AndroidLogSink.sanitize("assertion $jwt accepted")
        assertFalse("out: $out", out.contains("eyJ"))
        assertEquals("assertion [redacted] accepted", out)
    }

    @Test fun boundariesAndCrossingCredentials() {
        val embedded = "x${access} xBearer fake xeyJabcdef.abcdefgh"
        assertEquals(embedded, AndroidLogSink.sanitize(embedded))
        val prefix = "y".repeat(AndroidLogSink.MAX_MESSAGE_BYTES - 15) + " "
        for (credential in listOf(access, "Bearer " + "a".repeat(43), jwt)) {
            val out = AndroidLogSink.lineOf(prefix + credential, null)
            assertFalse(out, out.contains("aaaa"))
            assertFalse(out, out.contains("eyJ"))
            assertFalse(out, out.contains("Bearer"))
        }
    }

    @Test fun adversarialInputsAreBounded() {
        AndroidLogSink.sanitize("warmup")
        val limit = AndroidLogSink.MAX_MESSAGE_BYTES + 1024
        val cases = listOf(
            "eyJ".repeat((1024 * 1024 + 2) / 3).take(1024 * 1024) to "[redacted]",
            "eyJ" + "a".repeat(limit) + ".sig" to "[redacted]",
            "smush_dat_".repeat((1024 * 1024 + 9) / 10).take(1024 * 1024) to
                "smush_dat_[redacted]",
        )
        for ((input, expected) in cases) {
            val start = System.nanoTime()
            val out = AndroidLogSink.sanitize(input)
            val elapsed = System.nanoTime() - start
            assertEquals(expected, out)
            assertTrue("elapsed: $elapsed ns", elapsed < 1_000_000_000L) // linear: ~10 ms; the old quadratic took ~1.4 s at 24 KiB
        }
    }

    @Test fun lineOfKeepsProtocolSizeLimits() {
        val long = "x".repeat(5000)
        val line = AndroidLogSink.lineOf(long, Json.parseToJsonElement("\"$long\""))
        val message = line.substringBefore(' ')
        assertEquals(AndroidLogSink.MAX_MESSAGE_BYTES, message.toByteArray(Charsets.UTF_8).size)
        val dataBytes = line.drop(message.length + 1).toByteArray(Charsets.UTF_8).size
        assertTrue("data $dataBytes bytes", dataBytes <= AndroidLogSink.MAX_DATA_BYTES)
    }

    @Test fun sanitizedLineTruncatesAtTheMessageCapWithoutLeakingTheTail() {
        val text = "y".repeat(AndroidLogSink.MAX_MESSAGE_BYTES - 60) + " " + access
        val out = AndroidLogSink.sanitize(AndroidLogSink.lineOf(text, null))
        // Sanitizing first means truncation always leaves room for the redaction marker: the cut
        // line still ends inside "[redacted]" and never re-exposes token material.
        assertTrue("out: $out", out.endsWith(AndroidLogSink.REDACTED))
        assertTrue("out: $out", out.toByteArray(Charsets.UTF_8).size <= AndroidLogSink.MAX_MESSAGE_BYTES)
        assertFalse("out: $out", out.contains("aaaa"))
    }

    @Test fun bridgeRingRecordsSanitizedGuestText() {
        val appId = "android-log-sink-test-install"
        DebugTargets.logRing.clear(appId)
        bridge(appId).use { host ->
            val response = call(host, "log.info", """{"message":"sync with $access and $jwt"}""")
            assertTrue(response.toString(), response.containsKey("result"))
        }
        val entries = DebugTargets.logRing.recentLogs(appId, 10)
        assertEquals(1, entries.size)
        val recorded = entries[0].message
        assertTrue(recorded, recorded.contains("smush_dat_[redacted]"))
        assertFalse(recorded, recorded.contains("aaaa"))
        assertFalse(recorded, recorded.contains("eyJ"))
        DebugTargets.logRing.clear(appId)
    }

    /**
     * The fatal half of the same rule (audit F-1/F-5 follow-up): `MainActivity`'s `fail()` records the
     * guest `fatal` message, a thrown `Error` message or any other failure text in the debug ring, and
     * that text is app payload. `recordFailureLog` is the ring write that `fail()` performs.
     */
    @Test fun failureRingEntryIsSanitized() {
        val appId = "android-log-sink-fatal-test"
        DebugTargets.logRing.clear(appId)
        val detail = recordFailureLog(
            appId,
            "fatal: sync with $access\n    at run (bundle.js:7:3) header Bearer fakefakefakefake",
        )
        assertTrue(detail, detail.contains("smush_dat_${AndroidLogSink.REDACTED}"))
        assertTrue(detail, detail.contains("at run (bundle.js:7:3)"))
        assertFalse(detail, detail.contains("aaaa"))
        assertFalse(detail, detail.contains("fakefake"))
        assertFalse(detail, detail.contains("Bearer"))

        val entries = DebugTargets.logRing.recentLogs(appId, 10)
        assertEquals(1, entries.size)
        assertEquals("error", entries[0].level)
        assertEquals(detail, entries[0].message)
        assertFalse(entries[0].message, entries[0].message.contains("aaaa"))
        DebugTargets.logRing.clear(appId)
    }

    /** Clean failure text survives the ring write untouched, so the message stays diagnosable. */
    @Test fun failureRingEntryKeepsPlainText() {
        val appId = "android-log-sink-fatal-plain-test"
        DebugTargets.logRing.clear(appId)
        val detail = recordFailureLog(appId, "App failed to start")
        assertEquals("App failed to start", detail)
        assertEquals(detail, DebugTargets.logRing.recentLogs(appId, 10).single().message)
        DebugTargets.logRing.clear(appId)
    }

    @Test fun sinkWithoutADebuggableContextNeverTouchesLogcat() {
        var mirrorChecks = 0
        val sink = AndroidLogSink(context = null, debugMirror = { ++mirrorChecks; false })
        // android.util.Log throws in plain JVM tests, so reaching it would fail the test loudly.
        sink("info", "Bearer fakefakefakefake", Json.parseToJsonElement("""{"k":1}"""))
        assertEquals(1, mirrorChecks)
        assertFalse(AndroidLogSink.debuggableOf(null))
        assertEquals(AndroidLogSink.REDACTED, AndroidLogSink.sanitize("Bearer fakefakefakefake"))
    }

    /**
     * F-1 of docs/research/sanitizer-regex-portability.md: `java.util.regex` `\s` is ASCII-only while
     * Apple's ICU `\s` matches Unicode spaces, so SECRET_SCHEME spells the separator class out (the
     * same literal the server's internal/obs secretValue uses). A credential behind a Unicode space is
     * redacted here as it is on Apple; one behind a non-separator such as U+200B stays visible on every
     * platform, and the value half still stops at the next separator, so no secret material survives.
     *
     * U+0085, U+2028 and U+2029 are RR31-001: the class used to drop exactly the three ICU-`\s` members
     * that Apple redacted, so `console.log("Bearer\u2028" + token)` round-tripped the token through this
     * ring. They are members now, so all three hosts answer the same way.
     */
    @Test fun sanitizeRedactsUnicodeSeparatedSchemeCredentials() {
        val nbsp = "\u00A0"
        val ideographic = "\u3000"
        assertEquals("[redacted]", AndroidLogSink.sanitize("Bearer" + nbsp + "x-nbsp-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("DPoP" + nbsp + "x-nbsp-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("DPoP" + ideographic + "x-ideo-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("bearer\u2000x-enquad-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("Bearer\u0085x-nextline-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("Bearer\u2028x-linesep-secret"))
        assertEquals("[redacted]", AndroidLogSink.sanitize("DPoP\u2029x-parasep-secret"))
        assertEquals("[redacted]" + nbsp + "def tail", AndroidLogSink.sanitize("Bearer abc" + nbsp + "def tail"))
        val visible = "DPoP\u200Bx-visible"
        assertEquals(visible, AndroidLogSink.sanitize(visible))
    }
}

/** Minimal `device.info` payload for a bridge built in JVM tests. */
internal const val HostBridgeMethodsTestDeviceInfo =
    """{"platform":"android","screenClass":"compact","runtimeVersion":"1.0.0","sdkVersion":"1.0.0","locale":"en-US"}"""
