package com.smush.app

import android.graphics.BitmapFactory
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * Dispatcher an `Image` node's asset is read and decoded on (NATIVE-014). Release verification and disk
 * I/O are never performed on the main thread by the renderer.
 */
internal val AssetIoDispatcher: CoroutineDispatcher = Dispatchers.IO

/** Load state of an `Image` node's asset (NATIVE-014). */
internal sealed interface AssetImage {
    /** The asset is being read and decoded on [AssetIoDispatcher]. */
    data object Loading : AssetImage

    /** No such asset, it failed verification, or it is not a decodable image: show the error placeholder. */
    data object Missing : AssetImage

    /** Decoded off the main thread and ready to draw. */
    data class Ready(val bitmap: ImageBitmap) : AssetImage
}

/** Decodes asset bytes to a bitmap; null when the bytes are not a decodable image. */
internal val DefaultAssetDecode: (ByteArray) -> ImageBitmap? =
    { bytes -> BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.asImageBitmap() }

/**
 * Read asset [path] through [asset] and decode it on [dispatcher] (NATIVE-014). The callback never runs on
 * the calling (composition) thread. A missing asset, a verification failure and an undecodable payload all
 * become [AssetImage.Missing] instead of crashing the host; coroutine cancellation still propagates, and so
 * do [VirtualMachineError]s, which the host's fatal-frame handling reports properly.
 */
internal suspend fun loadImageAsset(
    path: String,
    asset: (String) -> ByteArray?,
    dispatcher: CoroutineDispatcher = AssetIoDispatcher,
    decode: (ByteArray) -> ImageBitmap? = DefaultAssetDecode,
): AssetImage = try {
    withContext(dispatcher) { asset(path)?.let { decode(it) }?.let { AssetImage.Ready(it) } ?: AssetImage.Missing }
} catch (cancelled: CancellationException) {
    throw cancelled
} catch (failure: Exception) {
    AssetImage.Missing
} catch (linkage: LinkageError) {
    AssetImage.Missing
}

/**
 * Composition state of an `Image` node's asset: [AssetImage.Loading] while [loadImageAsset] runs off the
 * main thread, then [AssetImage.Ready] or [AssetImage.Missing]. The load restarts when [path] changes; a
 * new [asset] lambda identity alone does not restart it, and the latest one is the one that runs.
 */
@Composable
internal fun rememberAssetImage(
    path: String,
    asset: (String) -> ByteArray?,
    dispatcher: CoroutineDispatcher = AssetIoDispatcher,
    decode: (ByteArray) -> ImageBitmap? = DefaultAssetDecode,
): AssetImage {
    val currentAsset by rememberUpdatedState(asset)
    val state = produceState<AssetImage>(AssetImage.Loading, path) {
        value = AssetImage.Loading
        value = loadImageAsset(path, { currentAsset(it) }, dispatcher, decode)
    }
    return state.value
}
