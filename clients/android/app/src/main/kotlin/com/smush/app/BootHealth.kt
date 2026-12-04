package com.smush.app

import com.smush.core.TreeValidator
import com.smush.core.UiTree
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.serialization.json.*

internal class BootHealth(private val render: ((UiTree, () -> Unit) -> Unit)?) {
    private val rendered = CountDownLatch(1)
    private val failed = AtomicBoolean(false)
    fun fail() { failed.set(true); rendered.countDown() }
    fun message(message: String) {
        runCatching {
            val obj = Json.parseToJsonElement(message).jsonObject
            when (obj["type"]?.jsonPrimitive?.content) {
                "fatal" -> fail()
                "ui.commit" -> {
                    val tree = Json.decodeFromJsonElement<UiTree>(obj.getValue("tree"))
                    if (TreeValidator.validate(tree)) render?.invoke(tree) { rendered.countDown() }
                }
            }
        }
    }
    fun await(nanos: Long): Boolean = rendered.await(nanos.coerceAtLeast(0), TimeUnit.NANOSECONDS) && !failed.get()
}

/**
 * Pure state behind the off-screen boot-health surface (NATIVE-003).
 *
 * `BootHealth` accepts a validated `ui.commit` as a real UI commit only once the host has composed
 * it, so a candidate has to enter composition somewhere. `MainActivity.HealthCandidateSurface` does
 * that in an isolated, invisible and non-interactive subtree; this slot is the bookkeeping around it:
 * at most one candidate is current, the host callback fires exactly once for it, and a candidate that
 * was superseded by a newer commit or cleared (sync finished, candidate failed) can never complete.
 * That is what makes a promotion switch the active app once and nothing else: an unfired callback
 * leaves `BootHealth.await` unsatisfied, so the journal pointer — and therefore the running release —
 * stays where it was and the app the user is looking at keeps running.
 */
internal class HealthCandidateSlot {
    /** Candidate published to the surface; [id] distinguishes it from later publishes. */
    class Pending(val id: Long, val tree: UiTree)

    private var nextId = 0L
    private var current: Pair<Long, () -> Unit>? = null

    /** Id of the current candidate, or -1 when the surface holds nothing pending composition. */
    val currentId: Long @Synchronized get() = current?.first ?: -1L

    /** Publish [tree] for isolated composition; a previous candidate is dropped uncompleted. */
    @Synchronized fun publish(tree: UiTree, onComposed: () -> Unit): Pending {
        nextId += 1
        current = nextId to onComposed
        return Pending(nextId, tree)
    }

    /**
     * Record that candidate [id] composed, invoking its host callback. Returns true only when this
     * call is the one that completed it: false for a superseded, cleared or already-completed id.
     */
    @Synchronized fun complete(id: Long): Boolean {
        val (currentId, onComposed) = current ?: return false
        if (id != currentId) return false
        current = null
        onComposed()
        return true
    }

    /** Drop the current candidate without completing it. */
    @Synchronized fun clear() { current = null }
}
