package com.smush.app

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * A guest `fatal` frame carries the thrown stack next to the message (packages/runtime/src/messaging.ts);
 * Apple records `message + "\n" + stack` (`AppInstance.swift`), so Android must not drop it. The combined
 * text is guest-authored, therefore it is recorded through [recordFailureLog], i.e. sanitized (audit
 * F-1/F-5 follow-up) and clamped by the ring, exactly like the message alone.
 */
class FatalStackTest {
    private val access = "smush_dat_" + "a".repeat(43)

    private fun obj(line: String): JsonObject = Json.parseToJsonElement(line).jsonObject

    /** The ring entry for a fatal with a stack keeps both lines, so the crash is diagnosable (A-side parity). */
    @Test fun fatalDetailAppendsStackToRecordedFailure() {
        val appId = "android-fatal-stack-test"
        DebugTargets.logRing.clear(appId)
        val detail = recordFailureLog(
            appId,
            fatalDetail(
                obj(
                    """{"type":"fatal","message":"boom",""" +
                        """"stack":"Error: boom\n    at run (bundle.js:7:3)\n    at main (bundle.js:12:1)"}""",
                ),
            ),
        )
        assertEquals(
            "boom\nError: boom\n    at run (bundle.js:7:3)\n    at main (bundle.js:12:1)",
            detail,
        )
        val entries = DebugTargets.logRing.recentLogs(appId, 10)
        assertEquals(1, entries.size)
        assertEquals("error", entries[0].level)
        assertEquals(detail, entries[0].message)
        assertTrue(entries[0].message, entries[0].message.contains("at run (bundle.js:7:3)"))
        DebugTargets.logRing.clear(appId)
    }

    /** The stack is app payload: a token inside it is redacted before the ring and the UI see it. */
    @Test fun tokenInFatalStackIsRedactedBeforeTheRing() {
        val appId = "android-fatal-stack-redaction-test"
        DebugTargets.logRing.clear(appId)
        val detail = recordFailureLog(
            appId,
            fatalDetail(
                obj(
                    """{"type":"fatal","message":"request failed",""" +
                        """"stack":"    at fetch (bundle.js:3:1) with $access"}""",
                ),
            ),
        )
        assertTrue(detail, detail.contains("request failed\n"))
        assertTrue(detail, detail.contains("smush_dat_${AndroidLogSink.REDACTED}"))
        assertFalse(detail, detail.contains("aaaa"))
        assertEquals(
            detail,
            DebugTargets.logRing.recentLogs(appId, 10).single().message,
        )
        DebugTargets.logRing.clear(appId)
    }

    /** Missing / null / non-string `stack` keeps the pre-existing behaviour: the message alone. */
    @Test fun nonStringStackIsIgnored() {
        val message = "App crashed"
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message"}""")))
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message","stack":null}""")))
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message","stack":404}""")))
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message","stack":true}""")))
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message","stack":{"a":1}}""")))
        assertEquals(message, fatalDetail(obj("""{"type":"fatal","message":"$message","stack":["at x"]}""")))
        // An empty string is still a string, so (as on Apple) it is appended verbatim.
        assertEquals("$message\n", fatalDetail(obj("""{"type":"fatal","message":"$message","stack":""}""")))
        // Still no message -> the old placeholder, stack or not.
        assertEquals("App failed\nat x", fatalDetail(obj("""{"type":"fatal","stack":"at x"}""")))
    }
}
