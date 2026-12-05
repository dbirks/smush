package com.smush.app

import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asCoroutineDispatcher
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * NATIVE-014, Robolectric-free: the `Image` node's asset load must run on the injected dispatcher (the
 * renderer's default is [Dispatchers.IO]) and never on the thread that composes the tree, and no failure
 * shape may escape as an exception. The Compose-level counterpart — that the placeholder renders and a real
 * bitmap reaches `Image` — runs on the emulator in `ImageAssetMainThreadInstrumentedTest`.
 */
class RendererAssetImageTest {

    @Test fun defaultDispatcherIsIo() {
        assertSame(Dispatchers.IO, AssetIoDispatcher)
    }

    @Test fun assetCallbackRunsOnTheGivenDispatcherNotTheCallerThread() = runBlocking {
        val thread = AtomicReference<String>()
        val caller = Thread.currentThread().name
        val result = loadImageAsset("img/a", { path ->
            thread.set("${path}@${Thread.currentThread().name}")
            null
        }, dispatcher = Executors.newSingleThreadExecutor { r -> Thread(r, "asset-io-stub").apply { isDaemon = true } }.asCoroutineDispatcher())
        assertEquals(AssetImage.Missing, result)
        assertTrue("asset callback was never invoked: $thread", thread.get().startsWith("img/a@"))
        // kotlinx-coroutines appends " @coroutine#N" to the running thread's name.
        val invokedOn = thread.get().removePrefix("img/a@").substringBefore(" @")
        assertEquals("the callback must run on the dispatcher's thread", "asset-io-stub", invokedOn)
        assertNotEquals(caller, invokedOn)
    }

    @Test fun defaultDispatchMovesTheCallbackOffTheCallingThread() = runBlocking {
        val seen = AtomicReference<Pair<String, Thread>?>(null)
        val callerThread = Thread.currentThread()
        val result = loadImageAsset("img/a", asset = { path ->
            seen.set(Pair(path, Thread.currentThread()))
            null
        })
        assertEquals(AssetImage.Missing, result)
        val (path, invokedOn) = requireNotNull(seen.get()) { "asset callback never ran" }
        assertEquals("img/a", path)
        assertNotEquals(callerThread, invokedOn)
        assertNotEquals("main", invokedOn.name.substringBefore(" @"))
    }

    @Test fun absentAssetIsMissingAndNotACrash() = runBlocking {
        assertEquals(AssetImage.Missing, loadImageAsset("img/gone", asset = { null }))
    }

    @Test fun throwingAssetCallbackIsMissingAndNotACrash() = runBlocking {
        assertEquals(AssetImage.Missing, loadImageAsset("img/a", asset = { error("capability refused") }))
        assertEquals(AssetImage.Missing, loadImageAsset("img/a", asset = { throw IllegalStateException("release verification failed") }))
    }

    @Test fun undecodableBytesAreMissingAndNotACrash() = runBlocking {
        assertEquals(AssetImage.Missing, loadImageAsset("img/a", { ByteArray(4) }, decode = { error("not an image") }))
        assertEquals(AssetImage.Missing, loadImageAsset("img/a", { ByteArray(4) }, decode = { null }))
    }
}
