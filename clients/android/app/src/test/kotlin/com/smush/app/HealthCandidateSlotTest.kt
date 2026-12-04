package com.smush.app

import com.smush.core.UiNode
import com.smush.core.UiTree
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * NATIVE-003: the pure state behind the isolated boot-health surface. It decides whether a candidate
 * may report itself composed, which is what keeps a promotion to exactly one switch of the active app
 * and keeps a superseded or abandoned candidate from switching anything.
 */
class HealthCandidateSlotTest {
    private fun tree(text: String) = UiTree(1, "instance", 1,
        UiNode("root", "Screen", buildJsonObject { put("title", text) }, emptyList()))

    @Test fun publishedCandidateCompletesExactlyOnce() {
        val slot = HealthCandidateSlot()
        var fires = 0
        val pending = slot.publish(tree("first")) { fires++ }
        assertEquals(1, slot.currentId)
        assertTrue(slot.complete(pending.id))
        assertEquals(1, fires)
        assertFalse("a composed candidate must not complete twice", slot.complete(pending.id))
        assertEquals(1, fires)
        assertEquals(-1L, slot.currentId)
    }

    @Test fun supersededCandidateNeverCompletes() {
        val slot = HealthCandidateSlot()
        var firstFires = 0
        var secondFires = 0
        val first = slot.publish(tree("first")) { firstFires++ }
        val second = slot.publish(tree("second")) { secondFires++ }
        assertTrue(second.id > first.id)
        assertFalse("only the newest commit may be promoted", slot.complete(first.id))
        assertEquals(0, firstFires)
        assertTrue(slot.complete(second.id))
        assertEquals(1, secondFires)
    }

    @Test fun clearedCandidateNeverCompletesAndSlotAcceptsLaterPublishes() {
        val slot = HealthCandidateSlot()
        var fires = 0
        val pending = slot.publish(tree("first")) { fires++ }
        slot.clear()
        assertFalse(slot.complete(pending.id))
        assertEquals(0, fires)
        val next = slot.publish(tree("third")) { fires++ }
        assertTrue(slot.complete(next.id))
        assertEquals(1, fires)
    }

    @Test fun unknownIdNeverCompletes() {
        val slot = HealthCandidateSlot()
        assertFalse(slot.complete(41))
        var fires = 0
        val pending = slot.publish(tree("first")) { fires++ }
        assertFalse(slot.complete(pending.id + 1))
        assertEquals(0, fires)
        assertTrue(slot.complete(pending.id))
    }

    @Test fun concurrentCompletionCallsFireTheCallbackOnce() {
        val slot = HealthCandidateSlot()
        val fires = java.util.concurrent.atomic.AtomicInteger(0)
        val pending = slot.publish(tree("first")) { fires.incrementAndGet() }
        val pool = Executors.newFixedThreadPool(4)
        val latch = CountDownLatch(4)
        val accepted = java.util.concurrent.atomic.AtomicInteger(0)
        repeat(4) {
            pool.submit {
                latch.countDown()
                if (slot.complete(pending.id)) accepted.incrementAndGet()
            }
        }
        latch.await(5, TimeUnit.SECONDS)
        pool.shutdown()
        pool.awaitTermination(5, TimeUnit.SECONDS)
        assertEquals(1, accepted.get())
        assertEquals(1, fires.get())
    }
}
