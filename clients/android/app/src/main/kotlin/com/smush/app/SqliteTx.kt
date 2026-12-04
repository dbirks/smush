package com.smush.app

import android.database.sqlite.SQLiteDatabase

/**
 * Runs [block] in a write transaction. SQLite rolls a transaction back on its own after some
 * errors (SQLITE_FULL, SQLITE_IOERR, ...); the later `endTransaction()` rollback then fails with
 * "cannot rollback - no transaction is active". That secondary error must not replace the real
 * cause, so it is attached as suppressed and the original exception propagates.
 */
internal inline fun <T> SQLiteDatabase.inTransactionKeepingCause(block: () -> T): T {
    beginTransaction()
    var failure: Throwable? = null
    try {
        val result = block()
        setTransactionSuccessful()
        return result
    } catch (t: Throwable) {
        failure = t
        throw t
    } finally {
        try {
            endTransaction()
        } catch (end: Throwable) {
            val cause = failure
            if (cause != null) cause.addSuppressed(end) else throw end
        }
    }
}
