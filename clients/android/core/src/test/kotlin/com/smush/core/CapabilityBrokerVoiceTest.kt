package com.smush.core

import java.nio.file.Files
import java.nio.file.Path
import java.nio.file.attribute.FileTime
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.spec.ECGenParameterSpec
import java.util.concurrent.CancellationException
import java.util.concurrent.TimeUnit
import kotlin.io.path.createTempDirectory
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.*
import org.junit.Assume.assumeTrue
import org.junit.Test

class CapabilityBrokerVoiceTest {

    private class MemoryStorage : KeyValueStorage {
        override fun get(key: String): String? = null
        override fun set(key: String, value: String) = Unit
        override fun delete(key: String) = Unit
    }

    private data class DictateCall(val appId: String, val prompt: String?, val maxSeconds: Int)
    private data class RecordCall(val appId: String, val destination: Path, val maxSeconds: Int, val maxBytes: Long)

    private class FakeVoiceHostUI(
        var dictateHandler: (DictateCall) -> String? = { "hello world" },
        var recordHandler: (RecordCall) -> RecordResult = { call ->
            Files.write(call.destination, byteArrayOf(1, 2, 3, 4))
            RecordResult(cancelled = false, durationMs = 1234, bytes = 4L)
        },
    ) : CapabilityHostUI {
        val dictateCalls = mutableListOf<DictateCall>()
        val recordCalls = mutableListOf<RecordCall>()

        override fun permissionStatus(kind: String): String = "granted"
        override suspend fun requestPermission(kind: String): String = "granted"
        override suspend fun postNotification(appId: String, title: String, body: String?, atMillis: Long?) = Unit
        override suspend fun showToast(appId: String, message: String, kind: String?) = Unit
        override suspend fun showAlert(appId: String, title: String, message: String?, buttons: List<String>): Int? = null
        override suspend fun navigate(appId: String, action: NavigationAction): JsonObject = JsonObject(emptyMap())
        override suspend fun openApp(appId: String, targetAppId: String, screen: String?, params: JsonObject?) = Unit
        override suspend fun listInstalledApps(): List<InstalledAppSummary> = emptyList()

        override suspend fun dictate(appId: String, prompt: String?, maxSeconds: Int): String? {
            val call = DictateCall(appId, prompt, maxSeconds)
            dictateCalls += call
            return dictateHandler(call)
        }

        override suspend fun record(appId: String, destination: Path, maxSeconds: Int, maxBytes: Long): RecordResult {
            val call = RecordCall(appId, destination, maxSeconds, maxBytes)
            recordCalls += call
            return recordHandler(call)
        }
    }

    private fun androidInfo() = buildJsonObject {
        put("platform", "android")
        put("screenClass", "compact")
        put("runtimeVersion", "1.0.0")
        put("sdkVersion", "1.0.0")
        put("locale", "en-US")
    }

    private fun broker(
        grants: Set<String> = setOf("voice"),
        hostUI: CapabilityHostUI? = FakeVoiceHostUI(),
        serverClient: ServerCapabilityClient? = null,
        appId: String = "dev.smush.voice",
        appUuid: String? = "0a1b2c3d-0e0f-4111-8111-0d1e2f304152",
        voiceRoot: Path? = null,
    ) = CapabilityBroker(
        storage = MemoryStorage(),
        grants = grants,
        deviceInfo = { androidInfo() },
        serverClient = serverClient,
        appId = appId,
        appUuid = appUuid,
        hostUI = hostUI,
        voiceRoot = voiceRoot,
    )

    private fun args(raw: String): JsonObject = Json.parseToJsonElement(raw).jsonObject

    private fun codeOf(block: () -> Any?): String =
        runCatching(block).exceptionOrNull()?.let { (it as? CapabilityException)?.code ?: "OTHER:${it::class.java.simpleName}" }
            ?: "OK"

    private fun sha256Hex(value: String): String =
        MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
            .joinToString("") { "%02x".format(it) }

    private fun startTlsServer(): Pair<MockWebServer, HandshakeCertificates> {
        val leaf = HeldCertificate.Builder().addSubjectAlternativeName("localhost").ecdsa256().build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        val clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        val server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.start()
        return server to clientTls
    }

    private fun newKeyPair() =
        KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()

    @Test fun dictateSuccessCancelDeniedTruncationAndValidation() {
        val ui = FakeVoiceHostUI()
        val subject = broker(hostUI = ui)

        val ok = subject.call("voice.dictate", args("""{"mode":"short","prompt":"Speak","maxSeconds":12}""")).jsonObject
        assertEquals(false, ok["cancelled"]?.jsonPrimitive?.boolean)
        assertEquals("hello world", ok["text"]?.jsonPrimitive?.content)
        assertEquals("native", ok["source"]?.jsonPrimitive?.content)
        assertEquals(DictateCall("dev.smush.voice", "Speak", 12), ui.dictateCalls.single())

        ui.dictateHandler = { null }
        val cancelled = subject.call("voice.dictate", args("""{}""")).jsonObject
        assertEquals(true, cancelled["cancelled"]?.jsonPrimitive?.boolean)
        assertEquals("native", cancelled["source"]?.jsonPrimitive?.content)
        assertNull(cancelled["text"])
        assertEquals(120, ui.dictateCalls.last().maxSeconds)

        ui.dictateHandler = { "x".repeat(32_769) }
        val truncated = subject.call("voice.dictate", args("""{}""")).jsonObject
        assertEquals(32_768, truncated["text"]?.jsonPrimitive?.content?.length)

        ui.dictateHandler = { throw CapabilityException("DENIED", "Microphone permission denied") }
        assertEquals("DENIED", codeOf { subject.call("voice.dictate", args("""{}""")) })

        ui.dictateHandler = { throw CancellationException("dismissed") }
        assertEquals("CANCELLED", codeOf { subject.call("voice.dictate", args("""{}""")) })

        val callsBeforeInvalid = ui.dictateCalls.size
        for (bad in listOf(
            """{"extra":true}""",
            """{"mode":"other"}""",
            """{"mode":1}""",
            """{"mode":null}""",
            """{"prompt":""}""",
            """{"prompt":"${"p".repeat(257)}"}""",
            """{"prompt":null}""",
            """{"maxSeconds":0}""",
            """{"maxSeconds":121}""",
            """{"maxSeconds":1.5}""",
            """{"maxSeconds":null}""",
        )) {
            assertEquals("bad voice.dictate $bad", "INVALID_ARGUMENT", codeOf { subject.call("voice.dictate", args(bad)) })
        }
        assertEquals(callsBeforeInvalid, ui.dictateCalls.size)

        assertEquals("DENIED", codeOf { broker(grants = emptySet(), hostUI = ui).call("voice.dictate", args("""{}""")) })
        assertEquals("UNAVAILABLE", codeOf { broker(grants = setOf("voice"), hostUI = null).call("voice.dictate", args("""{}""")) })
    }

    @Test fun recordSuccessCancelDeniedQuotaAndLayout() {
        val root = createTempDirectory("smush-voice-record")
        try {
            val ui = FakeVoiceHostUI()
            val subject = broker(hostUI = ui, voiceRoot = root)

            val ok = subject.call("voice.record", args("""{"maxSeconds":30}""")).jsonObject
            assertEquals(false, ok["cancelled"]?.jsonPrimitive?.boolean)
            val handle = ok["handle"]?.jsonPrimitive?.content
            assertNotNull(handle)
            assertTrue(Regex("^[A-Za-z0-9_-]{16}$").matches(handle!!))
            assertEquals(1234, ok["durationMs"]?.jsonPrimitive?.int)
            assertEquals(4L, ok["bytes"]?.jsonPrimitive?.long)

            val expectedFile = root.resolve("apps").resolve(sha256Hex("dev.smush.voice")).resolve("voice").resolve("$handle.m4a")
            assertTrue(Files.isRegularFile(expectedFile))
            assertArrayEquals(byteArrayOf(1, 2, 3, 4), Files.readAllBytes(expectedFile))

            ui.recordHandler = { call ->
                Files.write(call.destination, byteArrayOf(9, 9))
                RecordResult(cancelled = true)
            }
            val cancelled = subject.call("voice.record", args("""{}""")).jsonObject
            assertEquals(true, cancelled["cancelled"]?.jsonPrimitive?.boolean)
            assertNull(cancelled["handle"])
            assertFalse(Files.exists(ui.recordCalls.last().destination))

            ui.recordHandler = { throw CapabilityException("DENIED", "Microphone permission denied") }
            assertEquals("DENIED", codeOf { subject.call("voice.record", args("""{}""")) })
            assertFalse(Files.exists(ui.recordCalls.last().destination))

            ui.recordHandler = { call ->
                Files.write(call.destination, ByteArray(10_485_761))
                RecordResult(cancelled = false, durationMs = 2000, bytes = 10_485_761L)
            }
            assertEquals("QUOTA", codeOf { subject.call("voice.record", args("""{}""")) })
            assertFalse(Files.exists(ui.recordCalls.last().destination))

            for (bad in listOf(
                """{"extra":true}""",
                """{"maxSeconds":0}""",
                """{"maxSeconds":121}""",
                """{"maxSeconds":1.5}""",
                """{"maxSeconds":"10"}""",
                """{"maxSeconds":null}""",
            )) {
                assertEquals("bad voice.record $bad", "INVALID_ARGUMENT", codeOf { subject.call("voice.record", args(bad)) })
            }

            assertEquals("DENIED", codeOf { broker(grants = emptySet(), hostUI = ui, voiceRoot = root).call("voice.record", args("""{}""")) })
            assertEquals("UNAVAILABLE", codeOf { broker(grants = setOf("voice"), hostUI = null, voiceRoot = root).call("voice.record", args("""{}""")) })
        } finally {
            root.toFile().deleteRecursively()
        }
    }

    @Test fun transcribeEndToEndMultipartShapeIsolationAndErrors() {
        val root = createTempDirectory("smush-voice-transcribe")
        val (server, clientTls) = startTlsServer()
        try {
            val key = newKeyPair()
            val okClient = OkHttpClient.Builder()
                .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
                .build()
            val api = ApiClient("https://localhost:${server.port}", key, okClient) { System.currentTimeMillis() / 1000 }
            val serverClient = ApiServerCapabilityClient(api) { "fake-access-token" }
            val audioBytes = "fake-m4a-payload".toByteArray(Charsets.UTF_8)
            val ui = FakeVoiceHostUI(
                recordHandler = { call ->
                    Files.write(call.destination, audioBytes)
                    RecordResult(cancelled = false, durationMs = 2345, bytes = audioBytes.size.toLong())
                },
            )
            val appUuid = "0a1b2c3d-0e0f-4111-8111-0d1e2f304152"
            val subject = broker(hostUI = ui, serverClient = serverClient, appId = "dev.smush.voice", appUuid = appUuid, voiceRoot = root)

            val recorded = subject.call("voice.record", args("""{}""")).jsonObject
            val handle = recorded.getValue("handle").jsonPrimitive.content

            server.enqueue(
                MockResponse().setResponseCode(200).setBody(
                    """{"text":"retry the bridge on timeout","language":"en","durationMs":2345}""",
                ),
            )
            val transcribed = subject.call(
                "voice.transcribe",
                args("""{"handle":"$handle","provider":"speech"}"""),
            ).jsonObject
            assertEquals("retry the bridge on timeout", transcribed["text"]?.jsonPrimitive?.content)
            assertEquals("en", transcribed["language"]?.jsonPrimitive?.content)
            assertEquals(2345L, transcribed["durationMs"]?.jsonPrimitive?.long)

            val req = server.takeRequest(5, TimeUnit.SECONDS)!!
            assertEquals("POST", req.method)
            assertEquals("/api/v1/providers/speech/transcribe", req.requestUrl!!.encodedPath)
            assertEquals(appUuid, req.requestUrl!!.queryParameter("app"))
            assertEquals("DPoP fake-access-token", req.getHeader("Authorization"))
            assertFalse(req.getHeader("DPoP").isNullOrEmpty())
            val contentType = req.getHeader("Content-Type")!!
            assertTrue(contentType.startsWith("multipart/form-data; boundary="))
            val bodyText = req.body.readUtf8()
            assertTrue(bodyText.contains("""name="file"; filename="recording.m4a""""))
            assertTrue(bodyText.contains("Content-Type: audio/mp4"))
            assertTrue(bodyText.contains("fake-m4a-payload"))

            // Isolation: another app cannot transcribe the first app's handle.
            val otherApp = broker(hostUI = ui, serverClient = serverClient, appId = "dev.smush.other", appUuid = appUuid, voiceRoot = root)
            assertEquals("NOT_FOUND", codeOf { otherApp.call("voice.transcribe", args("""{"handle":"$handle"}""")) })

            // Missing handle inside own directory -> NOT_FOUND.
            assertEquals("NOT_FOUND", codeOf { subject.call("voice.transcribe", args("""{"handle":"unknown_handle"}""")) })

            // Path-like and invalid handles -> INVALID_ARGUMENT.
            for (bad in listOf(
                """{}""",
                """{"handle":"../secret"}""",
                """{"handle":"subdir/rec_123456"}""",
                """{"handle":"rec_123456.m4a"}""",
                """{"handle":"short"}""",
                """{"handle":"rec_123456\n"}""",
                """{"handle":"$handle","provider":"BAD"}""",
                """{"handle":"$handle","provider":null}""",
                """{"handle":"$handle","extra":true}""",
            )) {
                assertEquals("bad voice.transcribe $bad", "INVALID_ARGUMENT", codeOf { subject.call("voice.transcribe", args(bad)) })
            }

            // Grant and configuration gating.
            assertEquals(
                "DENIED",
                codeOf {
                    broker(grants = emptySet(), hostUI = ui, serverClient = serverClient, voiceRoot = root)
                        .call("voice.transcribe", args("""{"handle":"$handle"}"""))
                },
            )
            assertEquals(
                "UNAVAILABLE",
                codeOf {
                    broker(grants = setOf("voice"), hostUI = ui, serverClient = null, voiceRoot = root)
                        .call("voice.transcribe", args("""{"handle":"$handle"}"""))
                },
            )
            assertEquals(
                "UNAVAILABLE",
                codeOf {
                    broker(grants = setOf("voice"), hostUI = null, serverClient = serverClient, voiceRoot = root)
                        .call("voice.transcribe", args("""{"handle":"$handle"}"""))
                },
            )
            assertEquals(0, server.requestCount - 1)
        } finally {
            server.shutdown()
            root.toFile().deleteRecursively()
        }
    }

    @Test fun voiceStatusRequiresHostUiAndServerClientAppropriately() {
        val fakeServer = object : ServerCapabilityClient {
            override suspend fun call(method: String, args: JsonObject, appId: String, appUuid: String, idempotencyKey: String?): JsonElement =
                JsonObject(emptyMap())
        }
        val fakeUi = FakeVoiceHostUI()

        val noUi = broker(grants = setOf("voice"), hostUI = null, serverClient = fakeServer)
        for (method in listOf("voice.dictate", "voice.record", "voice.transcribe")) {
            val status = noUi.call("capabilities.status", args("""{"method":"$method"}""")).jsonObject
            assertEquals(true, status["supported"]?.jsonPrimitive?.boolean)
            assertEquals(false, status["configured"]?.jsonPrimitive?.boolean)
            assertEquals("not_configured", status["reason"]?.jsonPrimitive?.content)
        }

        val noServer = broker(grants = setOf("voice"), hostUI = fakeUi, serverClient = null)
        assertEquals(true, noServer.call("capabilities.status", args("""{"method":"voice.dictate"}""")).jsonObject["available"]?.jsonPrimitive?.boolean)
        assertEquals(true, noServer.call("capabilities.status", args("""{"method":"voice.record"}""")).jsonObject["available"]?.jsonPrimitive?.boolean)
        val transcribeNoServer = noServer.call("capabilities.status", args("""{"method":"voice.transcribe"}""")).jsonObject
        assertEquals(false, transcribeNoServer["configured"]?.jsonPrimitive?.boolean)
        assertEquals("not_configured", transcribeNoServer["reason"]?.jsonPrimitive?.content)

        val wired = broker(grants = setOf("voice"), hostUI = fakeUi, serverClient = fakeServer)
        for (method in listOf("voice.dictate", "voice.record", "voice.transcribe")) {
            val status = wired.call("capabilities.status", args("""{"method":"$method"}""")).jsonObject
            assertEquals(true, status["available"]?.jsonPrimitive?.boolean)
            assertNull(status["reason"])
        }
    }

    @Test fun symlinkInVoiceDirectoryIsRejectedWithDenied() {
        val root = createTempDirectory("smush-voice-symlink")
        try {
            val appsDir = root.resolve("apps")
            Files.createDirectories(appsDir)
            val outside = createTempDirectory("smush-voice-outside")
            try {
                val appDir = appsDir.resolve(sha256Hex("dev.smush.voice"))
                val linked = runCatching { Files.createSymbolicLink(appDir, outside) }.isSuccess
                assumeTrue("symbolic links are not permitted in this test environment", linked)

                val subject = broker(hostUI = FakeVoiceHostUI(), voiceRoot = root)
                assertEquals("DENIED", codeOf { subject.call("voice.record", args("""{}""")) })
            } finally {
                outside.toFile().deleteRecursively()
            }
        } finally {
            root.toFile().deleteRecursively()
        }
    }

    @Test fun voiceRecordCountsAgainstSharedBudgetCapsMaxBytesAndCleansFailures() {
        val root = createTempDirectory("smush-voice-budget")
        try {
            val appId = "dev.smush.budget"
            var kvDbBytes = 0L
            val maxAppBytes = 100L * 1024 * 1024
            val files = JvmFileStorage(
                root = root,
                appId = appId,
                maxFileBytes = maxAppBytes,
                maxAppBytes = maxAppBytes,
                otherBytes = { kvDbBytes },
            )
            val ui = FakeVoiceHostUI()
            val subject = CapabilityBroker(
                storage = MemoryStorage(),
                grants = setOf("voice", "storage.files"),
                deviceInfo = { androidInfo() },
                files = files,
                appId = appId,
                hostUI = ui,
                voiceRoot = root,
            )

            // Reserve 95 MiB in KV/DB + files (90 MiB KV/DB + 5 MiB file).
            kvDbBytes = 90L * 1024 * 1024
            val fiveMiBFile = "a".repeat(5 * 1024 * 1024)
            subject.call("files.write", args("""{"path":"big.txt","data":"$fiveMiBFile"}"""))
            assertEquals(5L * 1024 * 1024, files.usedBytes())

            // Remaining budget is 5 MiB -> maxBytes passed to ui.record must be capped to 5 MiB.
            ui.recordHandler = { call ->
                assertEquals(5L * 1024 * 1024, call.maxBytes)
                Files.write(call.destination, ByteArray(3 * 1024 * 1024))
                RecordResult(cancelled = false, durationMs = 1000, bytes = 3L * 1024 * 1024)
            }
            subject.call("voice.record", args("""{}"""))
            assertEquals(3L * 1024 * 1024, files.voiceBytes())
            assertEquals(98L * 1024 * 1024, files.appUsedBytes())

            // Retained voice bytes prevent files.write from exceeding the shared 100 MiB budget.
            val threeMiBFile = "b".repeat(3 * 1024 * 1024)
            assertEquals("QUOTA", codeOf {
                subject.call("files.write", args("""{"path":"overflow.txt","data":"$threeMiBFile"}"""))
            })

            // Partial file written before failure is deleted and reservation is released.
            ui.recordHandler = { call ->
                Files.write(call.destination, ByteArray(1024 * 1024))
                throw RuntimeException("recorder crashed")
            }
            assertEquals("INTERNAL", codeOf { subject.call("voice.record", args("""{}""")) })
            assertFalse(Files.exists(ui.recordCalls.last().destination))
            assertEquals(3L * 1024 * 1024, files.voiceBytes())

            // Drop remaining budget below MIN_VOICE_RECORDING_BYTES -> QUOTA before calling ui.record.
            val almostFull = "c".repeat(2 * 1024 * 1024 - 1024)
            subject.call("files.write", args("""{"path":"fill.txt","data":"$almostFull"}"""))
            val callsBeforeQuota = ui.recordCalls.size
            assertEquals("QUOTA", codeOf { subject.call("voice.record", args("""{}""")) })
            assertEquals(callsBeforeQuota, ui.recordCalls.size)

            // Symlinks inside voice directory count as 0 and are never followed during budget accounting.
            val outside = Files.createTempFile("smush-voice-outside", ".m4a")
            try {
                Files.write(outside, ByteArray(4 * 1024 * 1024))
                val voiceDir = root.resolve("apps").resolve(sha256Hex(appId)).resolve("voice")
                val link = voiceDir.resolve("planted.m4a")
                val linked = runCatching { Files.createSymbolicLink(link, outside) }.isSuccess
                assumeTrue("symbolic links are not permitted in this test environment", linked)
                assertEquals(3L * 1024 * 1024, files.voiceBytes())
            } finally {
                Files.deleteIfExists(outside)
            }
        } finally {
            root.toFile().deleteRecursively()
        }
    }

    @Test fun inProgressRecordingReservesBudgetAgainstConcurrentWrites() {
        val root = createTempDirectory("smush-voice-reserve")
        try {
            val appId = "dev.smush.reserve"
            val kvDbBytes = 92L * 1024 * 1024
            val maxAppBytes = 100L * 1024 * 1024
            val files = JvmFileStorage(
                root = root,
                appId = appId,
                maxFileBytes = maxAppBytes,
                maxAppBytes = maxAppBytes,
                otherBytes = { kvDbBytes },
            )
            val started = java.util.concurrent.CountDownLatch(1)
            val release = java.util.concurrent.CountDownLatch(1)
            val ui = FakeVoiceHostUI(
                recordHandler = { call ->
                    started.countDown()
                    release.await(5, TimeUnit.SECONDS)
                    Files.write(call.destination, ByteArray(1024 * 1024))
                    RecordResult(cancelled = false, durationMs = 500, bytes = 1024L * 1024)
                },
            )
            val subject = CapabilityBroker(
                storage = MemoryStorage(),
                grants = setOf("voice", "storage.files"),
                deviceInfo = { androidInfo() },
                files = files,
                appId = appId,
                hostUI = ui,
                voiceRoot = root,
            )
            val pool = java.util.concurrent.Executors.newSingleThreadExecutor()
            try {
                val future = pool.submit<JsonObject> { subject.call("voice.record", args("""{}""")).jsonObject }
                assertTrue(started.await(2, TimeUnit.SECONDS))

                // 8 MiB remaining was reserved for the in-progress recording, so a 1 MiB file write fails with QUOTA.
                val oneMiB = "d".repeat(1024 * 1024)
                assertEquals("QUOTA", codeOf {
                    subject.call("files.write", args("""{"path":"concurrent.txt","data":"$oneMiB"}"""))
                })

                release.countDown()
                val recorded = future.get(5, TimeUnit.SECONDS)
                assertEquals(false, recorded["cancelled"]?.jsonPrimitive?.boolean)
                assertEquals(1024L * 1024, files.voiceBytes())

                // Once finished (only 1 MiB actually used), 7 MiB remain and the 1 MiB file write succeeds.
                subject.call("files.write", args("""{"path":"concurrent.txt","data":"$oneMiB"}"""))
            } finally {
                release.countDown()
                pool.shutdownNow()
            }
        } finally {
            root.toFile().deleteRecursively()
        }
    }

    @Test fun voiceRetentionPrunesMax20AndOlderThan7DaysBeforeNewRecording() {
        val root = createTempDirectory("smush-voice-retention")
        try {
            var clockMs = 1_770_000_000_000L
            val ui = FakeVoiceHostUI()
            val subject = CapabilityBroker(
                storage = MemoryStorage(),
                grants = setOf("voice"),
                deviceInfo = { androidInfo() },
                appId = "dev.smush.retention",
                hostUI = ui,
                nowProvider = { clockMs },
                voiceRoot = root,
            )
            val voiceDir = root.resolve("apps").resolve(sha256Hex("dev.smush.retention")).resolve("voice")
            val handles = mutableListOf<String>()
            repeat(22) { idx ->
                clockMs += 1_000L
                val res = subject.call("voice.record", args("""{}""")).jsonObject
                handles += res.getValue("handle").jsonPrimitive.content
                // Verify count never exceeds 20 after each recording.
                val count = Files.list(voiceDir).use { it.count() }.toInt()
                assertEquals((idx + 1).coerceAtMost(20), count)
            }
            // Oldest 2 were pruned, newest 20 remain.
            assertFalse(Files.exists(voiceDir.resolve("${handles[0]}.m4a")))
            assertFalse(Files.exists(voiceDir.resolve("${handles[1]}.m4a")))
            for (i in 2 until 22) {
                assertTrue("expected ${handles[i]} to remain", Files.exists(voiceDir.resolve("${handles[i]}.m4a")))
            }

            // Advance 6 days: still kept; mark first 5 survivors > 7 days old and record 1 more.
            val sevenDaysMs = 7L * 24 * 60 * 60 * 1000
            clockMs += sevenDaysMs + 1_000L
            // Touch only the last 5 handles so they are recent (1 hour old); the earlier 15 are > 7 days old.
            for (i in 17 until 22) {
                Files.setLastModifiedTime(voiceDir.resolve("${handles[i]}.m4a"), FileTime.fromMillis(clockMs - 3_600_000L))
            }
            subject.call("voice.record", args("""{}"""))
            // 5 recent + 1 new = 6 files remain; all 15 aged > 7 days were pruned.
            assertEquals(6L, Files.list(voiceDir).use { it.count() })
            for (i in 2 until 17) {
                assertFalse("expected aged ${handles[i]} to be pruned", Files.exists(voiceDir.resolve("${handles[i]}.m4a")))
            }
            for (i in 17 until 22) {
                assertTrue("expected recent ${handles[i]} to remain", Files.exists(voiceDir.resolve("${handles[i]}.m4a")))
            }
        } finally {
            root.toFile().deleteRecursively()
        }
    }
}
