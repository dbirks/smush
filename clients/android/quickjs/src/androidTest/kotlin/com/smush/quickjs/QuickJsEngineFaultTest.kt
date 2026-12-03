package com.smush.quickjs

import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CompletionException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.json.JSONObject

/** Timer faults, slice control and UTF-8 error text (docs/reviews/M0-review.md M0-003). */
@RunWith(AndroidJUnit4::class)
class QuickJsEngineFaultTest {
    private val guest = "globalThis.__smushGuest={start(){},receive(){}};"

    @Test fun timerFaultIsReportedToHostAndDisposesEngine() {
        val messages = ConcurrentLinkedQueue<String>()
        val reported = CountDownLatch(1)
        val engine = QuickJsEngine { message ->
            messages.add(message)
            if (message.contains("\"type\":\"fatal\"")) reported.countDown()
        }
        try {
            engine.eval("$guest setTimeout(() => { while (true) {} }, 5);").join()
            engine.start().join()
            assertTrue("infinite timer loop must report a fault to the host", reported.await(15, TimeUnit.SECONDS))
            val fatal = messages.first { it.contains("\"type\":\"fatal\"") }
            val parsed = JSONObject(fatal)
            assertEquals("fatal", parsed.getString("type"))
            assertTrue("fault must name the engine status: $fatal", parsed.getString("message").contains("status"))

            // The unusable engine is disposed and refuses new work instead of killing the JS thread silently.
            assertThrows(IllegalStateException::class.java) { engine.eval("1") }

            // Process and JNI bridge stay healthy: a fresh engine still evaluates and starts.
            QuickJsEngine {}.use { next ->
                next.eval(guest).join()
                next.start().join()
            }
        } finally { runCatching { engine.close() } }
    }

    @Test fun startupSliceAllowsLongEvalAndStart() {
        QuickJsEngine {}.use { engine ->
            engine.setSliceMs(QuickJsEngine.STARTUP_SLICE_MS).join()
            engine.eval("$guest const end = __smushHost.now() + 400; while (__smushHost.now() < end) {}").join()
            engine.setSliceMs(0).join()
            engine.start().join()
        }
    }

    @Test fun defaultSliceStillInterruptsLongEval() {
        QuickJsEngine {}.use { engine ->
            val failure = runCatching { engine.eval("const end = __smushHost.now() + 400; while (__smushHost.now() < end) {}").join() }.exceptionOrNull()
            val cause = (failure as? CompletionException)?.cause as? QuickJsException
            assertNotNull("expected a QuickJsException, got $failure")
            assertEquals(2, cause!!.status)
        }
    }

    @Test fun errorMessageWithEmojiRoundTrips() {
        QuickJsEngine {}.use { engine ->
            val failure = runCatching { engine.eval("throw new Error('boom \uD83D\uDCA5 tail');").join() }.exceptionOrNull()
            val cause = (failure as? CompletionException)?.cause as? QuickJsException
            assertNotNull("expected a QuickJsException, got $failure")
            assertTrue("supplementary char lost in '$cause'", cause!!.message.orEmpty().contains("boom \uD83D\uDCA5 tail"))
        }
    }

    @Test fun hostFatalEnvelopeIsJsonWithArbitraryText() {
        val message = "line\n\"quote\" tab\t\u0001\u001f💥 back\\slash"
        val envelope = JSONObject(fatalEnvelope(message))
        assertEquals("fatal", envelope.getString("type"))
        assertEquals(message, envelope.getString("message"))
    }
}
