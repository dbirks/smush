package com.smush.quickjs

import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import java.util.concurrent.CompletionException

@RunWith(AndroidJUnit4::class)
class QuickJsEngineTest {
    @Test fun commitsAndDeliversEvents() {
        val messages = mutableListOf<String>()
        QuickJsEngine { messages.add(it) }.use { engine ->
            engine.eval("""globalThis.__smushGuest = {
              start() { __smushHost.post('{"type":"ready","entryKind":"script"}'); },
              receive(message) { __smushHost.post(message); }
            };""").join()
            engine.start().join()
            engine.deliver("{\"type\":\"ui.event\"}").join()
            assertEquals(listOf("{\"type\":\"ready\",\"entryKind\":\"script\"}", "{\"type\":\"ui.event\"}"), messages)
        }
    }

    @Test fun commitsCounterAndHandlesEvent() {
        val messages = mutableListOf<String>()
        QuickJsEngine { messages.add(it) }.use { engine ->
            engine.eval("""let n=0; function commit(){__smushHost.post(JSON.stringify({type:'ui.commit',value:n}));}
                globalThis.__smushGuest={start(){commit()}, receive(){n++;commit()}};""").join()
            engine.start().join()
            engine.deliver("{\"type\":\"ui.event\"}").join()
            assertEquals(listOf("{\"type\":\"ui.commit\",\"value\":0}", "{\"type\":\"ui.commit\",\"value\":1}"), messages)
        }
    }

    @Test fun interruptsInfiniteLoop() {
        QuickJsEngine {}.use { engine ->
            val failure = runCatching { engine.eval("while (true) {}").join() }.exceptionOrNull()
            assertTrue(failure is CompletionException && failure.cause is QuickJsException && (failure.cause as QuickJsException).status == 2)
        }
    }

    @Test fun containsOutOfMemory() {
        QuickJsEngine {}.use { engine ->
            val failure = runCatching { engine.eval("let a=[]; for (;;) a.push(new Array(10000).fill(1));").join() }.exceptionOrNull()
            assertTrue(failure is CompletionException && failure.cause is QuickJsException)
        }
    }
}
