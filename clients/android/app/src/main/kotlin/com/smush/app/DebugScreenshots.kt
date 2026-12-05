package com.smush.app

import android.app.Activity
import android.graphics.Bitmap
import android.graphics.Rect
import android.os.Handler
import android.os.Looper
import android.view.PixelCopy
import android.view.Window
import android.view.WindowManager
import androidx.core.graphics.createBitmap
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleOwner
import com.smush.core.AppScreenshotSource
import com.smush.core.DebugCommandException
import com.smush.core.DebugErrorCode
import com.smush.core.DebugSessionClient
import com.smush.core.RenderedScreenshot
import java.io.ByteArrayOutputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

/**
 * App-owned surface capture via [PixelCopy.request] against the activity's own [Window] (AC-23,
 * W-03). Requires an attached, resumed, non-FLAG_SECURE window with a drawn frame; refuses with
 * [DebugErrorCode.UNAVAILABLE] otherwise without allocating bitmaps.
 *
 * Separate dialog windows (e.g. an open Compose `Dialog` for a `Modal` node) are outside the
 * activity window's surface and are intentionally excluded from this first-cut capture.
 */
class WindowScreenshotCapture(
    private val activityProvider: () -> Activity?,
    private val surfaceRectProvider: () -> Rect? = { DebugTargets.surfaceRectInWindow },
) : AppScreenshotSource {
    internal val bitmapAllocations = AtomicInteger(0)
    internal val lastCaptureRect = AtomicReference<Rect?>(null)

    @Throws(DebugCommandException::class)
    override fun capture(maxBytes: Int): RenderedScreenshot {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Screenshot capture requires a background thread")
        }
        val activity = activityProvider()
            ?: throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "No active window")
        ensureForeground(activity)

        val prep = prepareWindowOnMain(activity)
        lastCaptureRect.set(Rect(prep.srcRect))

        return DebugSessionClient.downscaleToFit(
            initialWidth = prep.srcRect.width(),
            initialHeight = prep.srcRect.height(),
            maxBytes = maxBytes,
        ) { dstWidth, dstHeight ->
            copyWindowRectToPng(activity, prep.window, prep.srcRect, dstWidth, dstHeight)
        }
    }

    private data class PreparedWindow(val window: Window, val srcRect: Rect)

    private fun ensureForeground(activity: Activity) {
        if (activity.isFinishing || activity.isDestroyed) {
            throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Activity is finishing or destroyed")
        }
        if (activity is LifecycleOwner && !activity.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
            throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "App is not in foreground")
        }
    }

    private fun prepareWindowOnMain(activity: Activity): PreparedWindow {
        val windowRef = AtomicReference<Window?>()
        val rectRef = AtomicReference<Rect?>()
        val errorRef = AtomicReference<DebugCommandException?>()
        val drawLatch = CountDownLatch(1)
        val mainHandler = Handler(Looper.getMainLooper())

        fun inspectAndWaitDraw() {
            try {
                ensureForeground(activity)
                val window = activity.window
                    ?: throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Activity has no window")
                if ((window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0) {
                    throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Window has FLAG_SECURE set")
                }
                val decorView = window.decorView
                if (!decorView.isAttachedToWindow || decorView.width <= 0 || decorView.height <= 0) {
                    throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Window surface is not attached")
                }
                val windowBounds = Rect(0, 0, decorView.width, decorView.height)
                val requested = surfaceRectProvider()
                    ?: throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "App surface bounds unavailable")
                val clamped = Rect(requested).also {
                        if (!it.intersect(windowBounds)) {
                            it.setEmpty()
                        }
                    }
                if (clamped.width() <= 0 || clamped.height() <= 0) {
                    throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "App surface bounds are empty")
                }
                windowRef.set(window)
                rectRef.set(clamped)

                drawLatch.countDown()
            } catch (e: DebugCommandException) {
                errorRef.set(e)
                drawLatch.countDown()
            } catch (e: Exception) {
                errorRef.set(DebugCommandException(DebugErrorCode.UNAVAILABLE, e.message ?: "Window unavailable"))
                drawLatch.countDown()
            }
        }

        if (Looper.myLooper() == Looper.getMainLooper()) {
            inspectAndWaitDraw()
        } else {
            mainHandler.post { inspectAndWaitDraw() }
        }

        if (!drawLatch.await(1_500L, TimeUnit.MILLISECONDS)) {
            throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Timed out waiting for drawn frame")
        }
        errorRef.get()?.let { throw it }

        // Re-check foreground + FLAG_SECURE after waiting for the frame, before allocating any bitmap.
        ensureForeground(activity)
        val window = windowRef.get()
            ?: throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Window unavailable")
        if ((window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0) {
            throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Window has FLAG_SECURE set")
        }
        val srcRect = rectRef.get()
            ?: throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "App surface bounds unavailable")
        return PreparedWindow(window, srcRect)
    }

    private fun copyWindowRectToPng(
        activity: Activity,
        window: Window,
        srcRect: Rect,
        dstWidth: Int,
        dstHeight: Int,
    ): ByteArray {
        var lastCode = PixelCopy.ERROR_UNKNOWN
        for (attempt in 0..MAX_NO_DATA_RETRIES) {
            ensureForeground(activity)
            if ((window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0) {
                throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Window has FLAG_SECURE set")
            }

            bitmapAllocations.incrementAndGet()
            val bitmap = createBitmap(dstWidth, dstHeight, Bitmap.Config.ARGB_8888)
            val bitmapLock = Any()
            var abandoned = false
            var completed = false
            try {
                val callbackHandler = Handler(Looper.getMainLooper())
                val latch = CountDownLatch(1)
                val copyCode = AtomicInteger(PixelCopy.ERROR_UNKNOWN)
                callbackHandler.post {
                    try {
                        ensureForeground(activity)
                        if ((window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE) != 0) {
                            synchronized(bitmapLock) {
                                completed = true
                                if (abandoned) bitmap.recycle()
                            }
                            latch.countDown()
                        } else {
                            PixelCopy.request(window, srcRect, bitmap, { result ->
                                copyCode.set(result)
                                synchronized(bitmapLock) {
                                    completed = true
                                    if (abandoned) bitmap.recycle()
                                }
                                latch.countDown()
                            }, callbackHandler)
                        }
                    } catch (_: Exception) {
                        synchronized(bitmapLock) {
                            completed = true
                            if (abandoned) bitmap.recycle()
                        }
                        latch.countDown()
                    }
                }

                if (!latch.await(5_000L, TimeUnit.MILLISECONDS)) {
                    throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "PixelCopy timed out")
                }

                lastCode = copyCode.get()
                if (lastCode == PixelCopy.SUCCESS) {
                    val out = ByteArrayOutputStream()
                    if (!bitmap.compress(Bitmap.CompressFormat.PNG, 100, out)) {
                        throw DebugCommandException(DebugErrorCode.INTERNAL, "Failed to encode screenshot as PNG")
                    }
                    return out.toByteArray()
                }
                if (lastCode != PixelCopy.ERROR_SOURCE_NO_DATA || attempt == MAX_NO_DATA_RETRIES) {
                    throw DebugCommandException(
                        DebugErrorCode.UNAVAILABLE,
                        "PixelCopy failed (code=$lastCode)",
                    )
                }
            } finally {
                synchronized(bitmapLock) {
                    abandoned = true
                    if (completed) bitmap.recycle()
                }
            }
            try {
                Thread.sleep(50L)
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "Screenshot capture interrupted")
            }
        }
        throw DebugCommandException(DebugErrorCode.UNAVAILABLE, "PixelCopy failed (code=$lastCode)")
    }

    companion object {
        private const val MAX_NO_DATA_RETRIES = 3
    }
}
