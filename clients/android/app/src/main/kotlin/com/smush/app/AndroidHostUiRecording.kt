package com.smush.app

import android.media.MediaRecorder
import android.os.Build
import com.smush.core.CapabilityBroker
import com.smush.core.CapabilityException
import com.smush.core.RecordResult
import java.nio.file.Files
import java.nio.file.Path
import java.util.concurrent.CancellationException
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.sync.withLock

// Split out of AndroidHostUI.kt as a pure move refactor; AndroidHostUI.kt holds the owning
// class and all of its state.
// Split out of AndroidHostUI.kt as a pure move refactor; see that file for the owning class.
// `voice.record`: MediaRecorder setup, the host recording overlay handshake and teardown. The overlay
// state is never written here: `publishRecording`, `clearPendingRecordingState`, `failPendingRecording`
// and `resolvePendingRecording` on AndroidHostUI publish the slot and the `MutableStateFlow` together on
// the main thread (RR38-001/RR38-003).

internal suspend fun AndroidHostUI.recordToDestination(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult {
    activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.record")
    ensureMicrophonePermission()
    return voiceMutex.withLock {
        activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.record")
        val boundedSeconds = maxSeconds.coerceIn(1, CapabilityBroker.MAX_VOICE_SECONDS)
        val boundedBytes = maxBytes.coerceIn(1L, CapabilityBroker.MAX_VOICE_BYTES)
        destination.parent?.let { Files.createDirectories(it) }
        val recorder = createMediaRecorder()
        val id = nextRecordingId.incrementAndGet()
        val deferred = CompletableDeferred<Boolean>()
        val pending = AndroidHostUI.PendingRecording(id, deferred)
        var timeoutFuture: ScheduledFuture<*>? = null
        var startedAtMs = System.currentTimeMillis()
        var started = false
        try {
            recorder.setAudioSource(MediaRecorder.AudioSource.MIC)
            recorder.setOutputFormat(MediaRecorder.OutputFormat.MPEG_4)
            recorder.setAudioEncoder(MediaRecorder.AudioEncoder.AAC)
            recorder.setAudioSamplingRate(AndroidHostUI.RECORD_SAMPLE_RATE_HZ)
            recorder.setAudioChannels(1)
            recorder.setAudioEncodingBitRate(AndroidHostUI.RECORD_BIT_RATE)
            recorder.setMaxDuration(boundedSeconds * 1000)
            recorder.setMaxFileSize(boundedBytes)
            recorder.setOutputFile(destination.toAbsolutePath().toString())
            recorder.setOnInfoListener { _, what, _ ->
                if (what == MediaRecorder.MEDIA_RECORDER_INFO_MAX_DURATION_REACHED ||
                    what == MediaRecorder.MEDIA_RECORDER_INFO_MAX_FILESIZE_REACHED
                ) {
                    resolvePendingRecording(cancelled = false, recordingId = id)
                }
            }
            recorder.setOnErrorListener { _, what, _ ->
                // Identity-checked inside one publish block: a failure of *this* recorder may not
                // resolve (or hide) an overlay a newer recording has taken over.
                failPendingRecording(id, "Audio recording failed ($what)")
            }
            recorder.prepare()
            recorder.start()
            started = true
            startedAtMs = System.currentTimeMillis()
            // Slot swap and visible publish happen as one step on the UI thread (RR38-001).
            publishRecording(pending, HostRecordingState(id = id, appId = appId, maxSeconds = boundedSeconds))
            timeoutFuture = scheduler.schedule(
                { resolvePendingRecording(cancelled = false, recordingId = id) },
                boundedSeconds * 1000L + 500L,
                TimeUnit.MILLISECONDS,
            )
            val cancelled = deferred.await()
            val durationMs = (System.currentTimeMillis() - startedAtMs)
                .coerceIn(0L, CapabilityBroker.MAX_VOICE_DURATION_MS.toLong())
                .toInt()
            runCatching { recorder.stop() }
            if (cancelled) {
                runCatching { Files.deleteIfExists(destination) }
                return@withLock RecordResult(cancelled = true)
            }
            val bytes = if (Files.isRegularFile(destination)) Files.size(destination) else 0L
            RecordResult(cancelled = false, durationMs = durationMs, bytes = bytes)
        } catch (e: CapabilityException) {
            runCatching { Files.deleteIfExists(destination) }
            throw e
        } catch (e: CancellationException) {
            runCatching { Files.deleteIfExists(destination) }
            throw e
        } catch (_: SecurityException) {
            runCatching { Files.deleteIfExists(destination) }
            throw CapabilityException("DENIED", "Microphone permission denied")
        } catch (_: Exception) {
            runCatching { Files.deleteIfExists(destination) }
            throw CapabilityException(
                if (started) "INTERNAL" else "UNAVAILABLE",
                "Audio recording failed",
            )
        } finally {
            timeoutFuture?.cancel(false)
            clearPendingRecordingState(id)
            if (started) runCatching { recorder.stop() }
            runCatching { recorder.release() }
        }
    }
}

@Suppress("DEPRECATION")
internal fun AndroidHostUI.createMediaRecorder(): MediaRecorder =
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) MediaRecorder(appContext) else MediaRecorder()
