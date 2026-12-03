package com.smush.app

/** Persist an attempt before starting JS so an interrupted process is also recoverable. */
internal class LauncherRecovery(private val read: () -> Int, private val write: (Int) -> Unit) {
    val mayAutoLaunch: Boolean get() = read() == 0
    fun begin() { write((read() + 1).coerceAtMost(2)) }
    fun healthy() { write(0) }
    fun failed(fatal: Boolean): Boolean {
        if (fatal) write(2)
        return read() >= 2
    }
}
