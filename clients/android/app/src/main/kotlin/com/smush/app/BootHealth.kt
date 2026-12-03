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
