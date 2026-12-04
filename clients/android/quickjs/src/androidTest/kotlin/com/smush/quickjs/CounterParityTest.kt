package com.smush.quickjs

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class CounterParityTest {
    @Test fun rendersSharedCounter() {
        val assets = InstrumentationRegistry.getInstrumentation().context.assets
        fun read(name: String) = assets.open("counter/$name").bufferedReader().use { it.readText() }
        val messages = mutableListOf<JSONObject>()
        QuickJsEngine { messages.add(JSONObject(it)) }.use { engine ->
            engine.eval(read("bundle.js")).join()
            engine.start().join()
            fun reply(method: String, result: JSONObject) {
                val req = messages.last { it.optJSONObject("request")?.optString("method") == method }.getJSONObject("request")
                val response = JSONObject().put("v", 1).put("requestId", req.getString("requestId")).put("ok", true).put("result", result)
                engine.deliver(JSONObject().put("type", "bridge.response").put("response", response).toString()).join()
            }
            fun tree() = messages.last { it.optString("type") == "ui.commit" }.getJSONObject("tree")
            fun compare(expected: String) {
                // Only instanceId is host-generated. Android's org.json has no `similar`, so compare a
                // canonical rendering with sorted object keys.
                val actual = JSONObject(tree().toString()).put("instanceId", "iparity")
                assertEquals(canonical(JSONObject(read(expected))), canonical(actual))
            }
            reply("storage.get", JSONObject().put("found", false))
            compare("expected-tree.json")
            val initial = tree()
            val button = initial.getJSONObject("root").getJSONArray("children").getJSONObject(0).getJSONArray("children").getJSONObject(1)
            val event = JSONObject().put("instanceId", initial.getString("instanceId")).put("revision", initial.getInt("revision"))
                .put("nodeId", button.getString("id")).put("eventType", "press").put("handlerId", button.getJSONObject("props").getString("onPress"))
            engine.deliver(JSONObject().put("type", "ui.event").put("event", event).toString()).join()
            reply("storage.set", JSONObject().put("applied", true))
            compare("expected-tree-after-press.json")
        }
    }

    private fun canonical(value: Any?): String = when (value) {
        is JSONObject -> value.keys().asSequence().sorted()
            .joinToString(",", "{", "}") { JSONObject.quote(it) + ":" + canonical(value.get(it)) }
        is JSONArray -> (0 until value.length()).joinToString(",", "[", "]") { canonical(value.get(it)) }
        is String -> JSONObject.quote(value)
        is Number -> if (value.toDouble() == Math.floor(value.toDouble()) && !value.toDouble().isInfinite()) value.toLong().toString() else value.toString()
        JSONObject.NULL, null -> "null"
        else -> value.toString()
    }
}
