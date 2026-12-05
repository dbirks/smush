package com.smush.app

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

/**
 * AC-11 / RR39-009: the ack-conflict disposition table, run against the shared vector file.
 *
 * `protocol/fixtures/ack-conflict-dispositions.json` is the one table; this module reads a byte-identical
 * copy from its own test resources (so the CI artifact carries it), falling back to the protocol file when
 * the copy is not in the tree. Apple's `AckConflictDispositionVectorsTests` reads the same bytes through
 * its bundle: edit the table on one host and the other host's suite goes red, which is the point.
 *
 * The vectors cover every status a host can report × every status the server can name in
 * `error.details.currentStatus`, plus the two shapes of an unusable status (an absent key and a string that
 * is no deployment status). What is exercised is the pure decision function; the *handling* of each outcome
 * is [AckRobustnessTest] on the JVM and `AckConflictBackoffInstrumentedTest` on a device.
 */
class AckConflictDispositionVectorsTest {

    private val copies = listOf(
        "app/src/test/resources/ack-conflict-dispositions.json",
        "src/test/resources/ack-conflict-dispositions.json",
        "clients/android/app/src/test/resources/ack-conflict-dispositions.json",
    )

    private val upstream = listOf(
        "protocol/fixtures/ack-conflict-dispositions.json",
        "../../../protocol/fixtures/ack-conflict-dispositions.json",
    )

    /** The test-resource copy through the classpath, else the copy in the tree, else null. */
    private fun vectorsJson(): String? =
        javaClass.classLoader?.getResourceAsStream(RESOURCE)
            ?.use { it.readBytes().toString(Charsets.UTF_8) }
            ?: candidateFiles().firstOrNull { it.isFile }?.readText()

    /** Every copy/upstream path, resolved from this directory and each of its ancestors. */
    private fun candidateFiles(): List<File> {
        val roots = ArrayList<File>()
        var dir: File? = File(System.getProperty("user.dir") ?: ".").absoluteFile
        while (dir != null) {
            roots.add(dir)
            dir = dir.parentFile
        }
        return (copies + upstream).flatMap { name -> roots.map { File(it, name) } }
    }

    @Test
    fun sharedDispositionVectorsProduceTheContractedOutcomes() {
        val text = vectorsJson()
        if (text == null) {
            fail("ack-conflict-dispositions.json is neither on the test classpath nor at ${copies.joinToString()}")
            return
        }
        val vectors = parseVectors(text)
        assertTrue("the vector file holds no vectors", vectors.isNotEmpty())
        val seen = mutableSetOf<String>()
        for (vector in vectors) {
            val name = vector.required("name")
            val sent = vector.required("sent")
            val want = vector.required("want")
            assertTrue("duplicate vector '$name'", seen.add(name))
            // An absent key and a JSON null are one shape to a host: no usable current status.
            val current = (vector["currentStatus"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
            assertEquals(
                "vector '$name' (sent=$sent, currentStatus=$current)",
                expected(want, name),
                ackConflictDisposition(sent, current),
            )
        }
    }

    /** Every vector names one of the four outcomes, so a typo in the shared file fails loudly. */
    private fun expected(want: String, name: String): AckDisposition = when (want) {
        "terminal" -> AckDisposition.TERMINAL
        "superseded" -> AckDisposition.SUPERSEDED
        "backoff" -> AckDisposition.BACKOFF
        "unsupported" -> AckDisposition.UNSUPPORTED
        else -> throw AssertionError("vector '$name' wants unknown disposition '$want'")
    }

    private fun parseVectors(text: String): List<JsonObject> {
        val root = Json.parseToJsonElement(text)
        if (root !is JsonArray) throw AssertionError("the vector file is not a JSON array")
        return root.map { element ->
            if (element !is JsonObject) throw AssertionError("a vector is not a JSON object")
            element.jsonObject
        }
    }

    private fun JsonObject.required(key: String): String =
        (this[key] as? JsonPrimitive)?.contentOrNull
            ?: throw AssertionError("a vector has no '$key': $this")

    private companion object {
        const val RESOURCE = "ack-conflict-dispositions.json"
    }
}
