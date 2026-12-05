package com.smush.app

import android.app.Activity
import android.content.Intent
import android.os.Bundle
import android.speech.RecognitionListener
import android.speech.RecognizerIntent
import android.speech.SpeechRecognizer
import com.smush.core.CapabilityException
import java.util.concurrent.CancellationException
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred

// Split out of AndroidHostUI.kt as a pure move refactor; AndroidHostUI.kt holds the owning
// class and all of its state.
// Split out of AndroidHostUI.kt as a pure move refactor; see that file for the owning class.
// Dictation: the SpeechRecognizer fast path, the RecognizerIntent fallback, and the intents
// both use.

internal fun AndroidHostUI.buildSpeechIntent(prompt: String?): Intent = Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH).apply {
    putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
    putExtra(RecognizerIntent.EXTRA_PARTIAL_RESULTS, true)
    putExtra(RecognizerIntent.EXTRA_MAX_RESULTS, 1)
    if (!prompt.isNullOrBlank()) putExtra(RecognizerIntent.EXTRA_PROMPT, prompt)
}

internal fun AndroidHostUI.canFallbackToRecognizerIntent(): Boolean =
    speechLauncherRef.get()?.get() != null &&
        buildSpeechIntent(null).resolveActivity(appContext.packageManager) != null

internal suspend fun AndroidHostUI.dictateWithSpeechRecognizer(prompt: String?, maxSeconds: Int): String? {
    val deferred = CompletableDeferred<String?>()
    val recognizerRef = AtomicReference<SpeechRecognizer?>(null)
    val speechStarted = AtomicBoolean(false)
    val latestPartial = AtomicReference<String?>(null)
    var stopFuture: ScheduledFuture<*>? = null
    var graceFuture: ScheduledFuture<*>? = null

    val cancelAction: () -> Unit = {
        mainHandler.post {
            runCatching { recognizerRef.get()?.cancel() }
            deferred.cancel(CancellationException("Host activity destroyed"))
        }
    }
    activeSpeechCancel.getAndSet(cancelAction)?.invoke()

    mainHandler.post {
        try {
            val recognizer = SpeechRecognizer.createSpeechRecognizer(appContext)
            recognizerRef.set(recognizer)
            recognizer.setRecognitionListener(object : RecognitionListener {
                override fun onReadyForSpeech(params: Bundle?) = Unit
                override fun onBeginningOfSpeech() {
                    speechStarted.set(true)
                }
                override fun onRmsChanged(rmsdB: Float) = Unit
                override fun onBufferReceived(buffer: ByteArray?) = Unit
                override fun onEndOfSpeech() = Unit
                override fun onEvent(eventType: Int, params: Bundle?) = Unit
                override fun onPartialResults(partialResults: Bundle?) {
                    partialResults?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                        ?.firstOrNull()
                        ?.takeIf { it.isNotEmpty() }
                        ?.let { latestPartial.set(it) }
                }
                override fun onResults(results: Bundle?) {
                    val text = results?.getStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION)
                        ?.firstOrNull()
                        ?.takeIf { it.isNotEmpty() }
                        ?: latestPartial.get()
                    deferred.complete(text)
                }
                override fun onError(error: Int) {
                    when (error) {
                        SpeechRecognizer.ERROR_INSUFFICIENT_PERMISSIONS ->
                            deferred.completeExceptionally(CapabilityException("DENIED", "Microphone permission denied"))
                        SpeechRecognizer.ERROR_NO_MATCH,
                        SpeechRecognizer.ERROR_SPEECH_TIMEOUT ->
                            deferred.complete(latestPartial.get())
                        else -> if (!speechStarted.get() && canFallbackToRecognizerIntent()) {
                            deferred.completeExceptionally(AndroidHostUI.FallbackToIntentException())
                        } else {
                            deferred.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition failed ($error)"))
                        }
                    }
                }
            })
            recognizer.startListening(buildSpeechIntent(prompt))
        } catch (_: SecurityException) {
            deferred.completeExceptionally(CapabilityException("DENIED", "Microphone permission denied"))
        } catch (_: Exception) {
            if (canFallbackToRecognizerIntent()) {
                deferred.completeExceptionally(AndroidHostUI.FallbackToIntentException())
            } else {
                deferred.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition is unavailable"))
            }
        }
    }

    stopFuture = scheduler.schedule(
        { mainHandler.post { runCatching { recognizerRef.get()?.stopListening() } } },
        maxSeconds * 1000L,
        TimeUnit.MILLISECONDS,
    )
    graceFuture = scheduler.schedule(
        {
            mainHandler.post {
                runCatching { recognizerRef.get()?.cancel() }
                deferred.complete(latestPartial.get())
            }
        },
        maxSeconds * 1000L + 1500L,
        TimeUnit.MILLISECONDS,
    )

    return try {
        deferred.await()
    } finally {
        stopFuture.cancel(false)
        graceFuture.cancel(false)
        activeSpeechCancel.compareAndSet(cancelAction, null)
        mainHandler.post {
            runCatching { recognizerRef.getAndSet(null)?.destroy() }
        }
    }
}

internal suspend fun AndroidHostUI.dictateWithRecognizerIntent(prompt: String?, maxSeconds: Int): String? {
    val activity = activeActivity() ?: throw CapabilityException("UNAVAILABLE", "Host UI is unavailable for voice.dictate")
    val launcher = speechLauncherRef.get()?.get()
        ?: throw CapabilityException("UNAVAILABLE", "Speech recognition is unavailable")
    val intent = buildSpeechIntent(prompt)
    if (intent.resolveActivity(appContext.packageManager) == null) {
        throw CapabilityException("UNAVAILABLE", "Speech recognition is unavailable")
    }
    val deferred = CompletableDeferred<String?>()
    return AndroidHostUI.awaitSpeechActivityResult(
        pending = pendingSpeechActivity,
        deferred = deferred,
        scheduler = scheduler,
        timeoutMs = maxSeconds * 1000L,
    ) {
        activity.runOnUiThread {
            runCatching { launcher.launch(intent) }
                .onFailure {
                    pendingSpeechActivity.getAndSet(null)
                        ?.completeExceptionally(CapabilityException("UNAVAILABLE", "Speech recognition is unavailable"))
                }
        }
    }
}
