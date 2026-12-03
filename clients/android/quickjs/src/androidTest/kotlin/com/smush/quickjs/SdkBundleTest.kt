package com.smush.quickjs

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class SdkBundleTest {
    @Test fun sdkCounterStartsAndIncrements() {
        val source = InstrumentationRegistry.getInstrumentation().context.assets.open("bundle.js").bufferedReader().use { it.readText() }
        val messages = mutableListOf<JSONObject>()
        QuickJsEngine { messages.add(JSONObject(it)) }.use { engine ->
            engine.eval(source).join()
            engine.start().join()
            fun reply(method: String, result: JSONObject) {
                val request = messages.last { it.optJSONObject("request")?.optString("method") == method }.getJSONObject("request")
                val response = JSONObject().put("v", 1).put("requestId", request.getString("requestId")).put("ok", true).put("result", result)
                engine.deliver(JSONObject().put("type", "bridge.response").put("response", response).toString()).join()
            }
            reply("storage.get", JSONObject().put("found", false))
            fun tree() = messages.last { it.optString("type") == "ui.commit" }.getJSONObject("tree")
            fun children(root: JSONObject) = root.getJSONArray("children")
            val initial = tree()
            val stack = children(initial.getJSONObject("root")).getJSONObject(0)
            assertEquals("0", children(stack).getJSONObject(0).getJSONObject("props").getString("text"))
            val button = children(stack).getJSONObject(1)
            val event = JSONObject().put("instanceId", initial.getString("instanceId")).put("revision", initial.getInt("revision"))
                .put("nodeId", button.getString("id")).put("eventType", "press").put("handlerId", button.getJSONObject("props").getString("onPress"))
            engine.deliver(JSONObject().put("type", "ui.event").put("event", event).toString()).join()
            reply("storage.set", JSONObject())
            assertEquals("1", children(children(tree().getJSONObject("root")).getJSONObject(0)).getJSONObject(0).getJSONObject("props").getString("text"))
        }
    }
}
