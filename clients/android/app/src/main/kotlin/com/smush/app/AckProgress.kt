package com.smush.app

import com.smush.core.CacheIo
import java.nio.file.Files
import java.nio.file.Path

/** Record intent before sending and acceptance afterwards; retries repeat only the same state. */
internal class AckProgress(private val root: Path, private val io: CacheIo) {
    private val states = listOf("downloading", "activating", "healthy")
    private fun path(sequence: Long) = root.resolve("ack-$sequence")
    private fun record(sequence: Long): List<String> = runCatching {
        String(Files.readAllBytes(path(sequence)), Charsets.UTF_8).split('\n')
    }.getOrDefault(emptyList())
    fun rank(sequence: Long): Int = states.indexOf(record(sequence).firstOrNull())
    private fun write(sequence: Long, state: String, accepted: Boolean) {
        io.directories(root)
        val temp = io.tempFile(root, ".ack-")
        io.write(temp, "$state\n$accepted".toByteArray())
        io.sync(temp)
        io.move(temp, path(sequence), replace = true)
        io.sync(root, directory = true)
    }
    fun send(sequence: Long, state: String, send: () -> Unit) {
        val next = states.indexOf(state)
        val previous = record(sequence)
        val old = states.indexOf(previous.firstOrNull())
        if (next < old || (next == old && previous.getOrNull(1) == "true")) return
        if (next > old) write(sequence, state, false)
        send()
        write(sequence, state, true)
    }
}
