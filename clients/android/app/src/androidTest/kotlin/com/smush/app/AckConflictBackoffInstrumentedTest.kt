package com.smush.app

import android.content.Context
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import com.smush.core.ApiClient
import com.smush.core.OutboxItem
import java.nio.file.Files
import java.nio.file.Path
import java.security.KeyPair
import java.security.MessageDigest
import java.util.Base64
import java.util.UUID
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicLong
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith

/**
 * AC-11(a) / RR28-001 on a real Android host: the acknowledgement-conflict backoff, driven through the
 * production sync path. The JVM [AckRobustnessTest] proves the same three transitions on the host
 * runtime, but rereview-32 closed RR28-001 on lint plus unit evidence only — no device test had ever
 * shown a conflicted ack being *retained* and retried after a journaled window, which is exactly the
 * symptom the repair addressed. Here the deployment loop is the real
 * [HostRepository.sync] over the real [AckProgress] journal, [com.smush.core.RealCacheIo] and the real
 * [ApiClient] (DPoP proof, the 409 → `ApiException` mapping, `error.details.currentStatus` extraction and
 * the NATIVE-002 SPKI pin all on the path), answering against an in-process TLS MockWebServer bound to
 * loopback: nothing leaves the device and no wall-clock sleep is taken — the backoff windows are walked
 * with the injectable host clock ([HostDeps.clock]).
 *
 * The offered release is the signed `recovery/a1` asset the other device tests install, so the release
 * verifies under the trust root in the pairing record. The three conflict cases below all fail at the
 * first ack, so their assertions also pin that the refused release is never downloaded and never
 * becomes the active install; the fourth case shows a retained ack being accepted once the server stops
 * conflicting. The sync loop is exercised from the instrumentation thread; the only seams swapped out
 * are the pairing record, the preference mirror, the host clock, and the per-install KV store plus (in
 * the completing case only) the guest, so that this test leaves no state behind for the other device
 * tests and no engine-boot timing decides an ack assertion.
 *
 * The release is refused with a 409 CONFLICT whose `error.details.currentStatus` is
 * [missing][conflictWithoutCurrentStatusKeepsTheAckAndRetriesItAfterTheJournaledWindow] (an older
 * server), [`failed`][conflictWithFailedCurrentStatusClosesTheSequenceWithoutRetry] (the server closed
 * the row) or [unrecognised][conflictWithUnrecognisedCurrentStatusBehavesLikeNoCurrentStatus]; the
 * fourth case shows the retained intent is not merely retried but lands once the server stops
 * conflicting (ADR-0032 fail-closed behaviour, AND-ACK-001..005).
 *
 * This class runs on the CI emulator lane only (`android.yml` `emulator` job); it cannot be executed
 * locally because this environment has no emulator image.
 */
@RunWith(AndroidJUnit4::class)
class AckConflictBackoffInstrumentedTest {

    private lateinit var context: Context
    private lateinit var server: MockWebServer
    private lateinit var leaf: HeldCertificate
    private lateinit var clientTls: HandshakeCertificates
    /** Every `"METHOD path"` the test server answered, in arrival order. */
    private lateinit var requests: MutableList<String>
    /** Host diagnostics of the repository under test, so the journal decisions can be asserted literally. */
    private lateinit var hostLogs: MutableList<String>
    /** The `status` of every ack the server saw, including the refused ones, in arrival order. */
    private lateinit var ackStatuses: MutableList<String>
    private lateinit var filesDir: Path
    private lateinit var release: JsonElement
    private lateinit var bundle: ByteArray
    /** The controllable host clock behind [HostDeps.clock]; the backoff journal is stamped from it. */
    private val now = AtomicLong(0L)

    /** What the ack route answers. */
    private enum class AckOutcome { CONFLICT, ACCEPT }

    private var ackOutcome = AckOutcome.CONFLICT
    /** The `error.details` object of the CONFLICT; null answers without one, as an older server does. */
    private var conflictDetails: JsonObject? = null

    @Before fun startTestServer() {
        context = InstrumentationRegistry.getInstrumentation().targetContext
        val assets = InstrumentationRegistry.getInstrumentation().context.assets
        bundle = assets.open(BUNDLE_ASSET).use { it.readBytes() }
        release = Json.parseToJsonElement(assets.open(RELEASE_ASSET).bufferedReader().use { it.readText() })
        requests = CopyOnWriteArrayList()
        hostLogs = CopyOnWriteArrayList()
        ackStatuses = CopyOnWriteArrayList()
        // A throwaway self-signed leaf: exactly the LAN case, and the reason the client below trusts it
        // explicitly instead of the platform store.
        leaf = HeldCertificate.Builder()
            .commonName("smush-ac11-test")
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName("127.0.0.1")
            .ecdsa256()
            .build()
        val serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse = answer(request)
        }
        server.start()
        filesDir = context.cacheDir.toPath().resolve("ac11-ack-conflict-" + UUID.randomUUID())
        // Start from the real wall clock: the journal rejects a stamp in the future, and this is the
        // stamp shape a device produces.
        now.set(System.currentTimeMillis())
    }

    @After fun stopTestServer() {
        try { server.shutdown() } catch (_: Exception) { /* already gone */ }
        filesDir.toFile().deleteRecursively()
    }

    // ---- Cases ----

    /**
     * A CONFLICT with no usable `currentStatus` is ambiguous: the journaled `downloading` intent stays
     * unaccepted, the sequence is skipped (without a request and without a sync error) for the whole
     * journaled window, and at the deadline the *same* state is sent again — with the next window
     * doubled. Nothing is downloaded and the release never becomes active in between.
     */
    @Test fun conflictWithoutCurrentStatusKeepsTheAckAndRetriesItAfterTheJournaledWindow() {
        val repo = repository()
        val t0 = now.get()

        assertTrue("an unusable conflict must fail the sync retryably", runCatching { repo.sync() }.isFailure)
        assertEquals("one ack attempt per un-suppressed sync", 1, ackCalls())
        assertEquals(1, syncCalls())
        assertEquals("the intent is journaled, never accepted", "downloading\nfalse", journal("ack-1"))
        assertEquals("$t0\n1000", journal("ack-backoff-1"))
        assertEquals("nothing may be downloaded behind an unusable conflict", 0, downloadCalls())
        assertNull("the refused release must not become the active install", repo.bundle(APP_UUID))
        assertTrue(
            "the host journals why the sequence is parked: $hostLogs",
            hostLogs.any { it.contains("conflicted without usable current status") },
        )

        // Inside the window (one millisecond before the deadline) the sequence is not touched at all.
        now.set(t0 + 999)
        assertTrue("a backoff-skipped sequence is not a sync failure", runCatching { repo.sync() }.isSuccess)
        assertEquals(1, ackCalls())
        assertEquals("the sync itself ran: the sequence was skipped, not the request lost", 2, syncCalls())
        assertEquals(0, downloadCalls())
        assertEquals("$t0\n1000", journal("ack-backoff-1"))

        // At the deadline the retained intent goes out again; the conflict re-arms a doubled window.
        now.set(t0 + 1_000)
        assertTrue(runCatching { repo.sync() }.isFailure)
        assertEquals(2, ackCalls())
        assertEquals("${t0 + 1_000}\n2000", journal("ack-backoff-1"))

        now.set(t0 + 2_999)
        assertTrue(runCatching { repo.sync() }.isSuccess)
        assertEquals(2, ackCalls())

        now.set(t0 + 3_000)
        assertTrue(runCatching { repo.sync() }.isFailure)
        assertEquals(3, ackCalls())
        assertEquals(5, syncCalls())
        assertEquals("${t0 + 3_000}\n4000", journal("ack-backoff-1"))
        assertEquals("the ack was retained across every window, never dropped", "downloading\nfalse", journal("ack-1"))
        assertEquals(0, downloadCalls())
        assertEquals("every window re-sent the same retained state", listOf("downloading", "downloading", "downloading"), ackStatuses)
        assertNull(repo.bundle(APP_UUID))
    }

    /**
     * `currentStatus: "failed"` says the server closed the row: the sequence is terminal, so the ack is
     * dropped (not parked behind a backoff window), the sync succeeds, and no later sync re-acks it. A
     * re-deploy opens a new sequence, which is why closing silently is the right behaviour (AND-ACK-001).
     */
    @Test fun conflictWithFailedCurrentStatusClosesTheSequenceWithoutRetry() {
        conflictDetails = buildJsonObject { put("currentStatus", "failed") }
        val repo = repository()
        val t0 = now.get()

        assertTrue("a terminal conflict is not a sync failure", runCatching { repo.sync() }.isSuccess)
        assertEquals(1, ackCalls())
        assertEquals("terminal\nfalse", journal("ack-1"))
        assertNull("a closed sequence gets no backoff window", journal("ack-backoff-1"))
        assertEquals(0, downloadCalls())
        assertNull(repo.bundle(APP_UUID))
        assertTrue("the host says why: $hostLogs", hostLogs.any { it.contains("closed on the server") })

        // A minute later the closed sequence is still closed: no re-ack, no download, no error.
        now.set(t0 + 60_000)
        assertTrue(runCatching { repo.sync() }.isSuccess)
        assertEquals(1, ackCalls())
        assertEquals(2, syncCalls())
        assertEquals(0, downloadCalls())
        assertEquals("a closed sequence never acks again", listOf("downloading"), ackStatuses)
        assertEquals("terminal\nfalse", journal("ack-1"))
    }

    /**
     * An unrecognised `currentStatus` is as unusable as no status at all: the sequence is parked behind
     * the same 1 s → 2 s ladder rather than being closed on a status the host does not know.
     */
    @Test fun conflictWithUnrecognisedCurrentStatusBehavesLikeNoCurrentStatus() {
        conflictDetails = buildJsonObject { put("currentStatus", "provisioning") }
        val repo = repository()
        val t0 = now.get()

        assertTrue(runCatching { repo.sync() }.isFailure)
        assertEquals(1, ackCalls())
        assertEquals("downloading\nfalse", journal("ack-1"))
        assertEquals("$t0\n1000", journal("ack-backoff-1"))
        assertEquals(0, downloadCalls())
        assertNull(repo.bundle(APP_UUID))

        now.set(t0 + 999)
        assertTrue(runCatching { repo.sync() }.isSuccess)
        assertEquals(1, ackCalls())

        now.set(t0 + 1_000)
        assertTrue(runCatching { repo.sync() }.isFailure)
        assertEquals(2, ackCalls())
        assertEquals(3, syncCalls())
        assertEquals("${t0 + 1_000}\n2000", journal("ack-backoff-1"))
    }

    /**
     * The retained ack is not a permanent park: once the window has passed and the server accepts the
     * journaled state again, the same sequence completes — the retained `downloading` intent is re-sent
     * and accepted, the bundle is downloaded over the production object route and staged, the
     * deployment is activated and reported `healthy`, and the install is the new bundle.
     *
     * The guest is a stub that commits one valid UI tree rather than the real QuickJS engine, so a cold
     * engine boot under CI load cannot decide an ack assertion; the boot of this same release on this
     * same surface is device evidence in `ReleaseRecoveryTest`. Everything from the ack journal through
     * the release cache and the HTTP client stays production.
     */
    @Test fun retainedAckCompletesTheDeploymentOnceTheServerStopsConflicting() {
        val repo = repository(committingGuest = true)
        val t0 = now.get()

        assertTrue(runCatching { repo.sync() }.isFailure)
        assertEquals(1, ackCalls())
        assertEquals("downloading\nfalse", journal("ack-1"))
        assertEquals("$t0\n1000", journal("ack-backoff-1"))
        assertEquals(0, downloadCalls())

        ackOutcome = AckOutcome.ACCEPT
        now.set(t0 + 1_000)
        assertTrue("the retried sync must complete the deployment", runCatching { repo.sync() }.isSuccess)

        assertEquals("healthy\ntrue", journal("ack-1"))
        assertEquals(1, downloadCalls())
        assertEquals(2, syncCalls())
        assertEquals(listOf("downloading", "downloading", "activating", "healthy"), ackStatuses)
        assertEquals(String(bundle, Charsets.UTF_8), repo.bundle(APP_UUID))
    }

    // ---- Device-level server + host harness ----

    /** Ack requests the server answered, in order (the sync endpoint is polled by every sync). */
    private fun ackCalls(): Int = requests.count { it == "POST $ACK_PATH" }

    /** Sync polls that were answered: proof that a backoff-suppressed sync reached the server at all. */
    private fun syncCalls(): Int = requests.count { it == "GET $SYNC_PATH" }

    /** Object downloads: a conflict that stops the install must never reach this route. */
    private fun downloadCalls(): Int = requests.count { it.startsWith("GET $OBJECT_PREFIX") }

    /** The journaled bytes of one file in the install's release directory, or null when it is absent. */
    private fun journal(name: String): String? = runCatching {
        String(Files.readAllBytes(AppConfigCache.releaseDir(filesDir, APP_UUID).resolve(name)), Charsets.UTF_8)
    }.getOrNull()

    /** A repository on the production host deps; only the clock, root, pairing record, prefs and guest are swapped. */
    private fun repository(committingGuest: Boolean = false): HostRepository {
        val base = HostRepository.defaultDeps(context)
        val engineFactory: ((String) -> Unit) -> JsEngine =
            if (committingGuest) { onPost -> CommitEngine(onPost) } else base.engineFactory
        val deps = base.copy(
            credentials = MemoryCredentials(credentialsJson()),
            // Not the production preference file: this sync response names one app, and sync prunes the
            // grants of every app it does not name, which would disturb the other device tests.
            prefs = MemoryHostPrefs(),
            filesDir = { filesDir },
            apiFactory = ::hostApi,
            generations = ConcurrentHashMap(),
            clock = { now.get() },
            engineFactory = engineFactory,
            // The per-install KV store is production `AppStorage` on the real app database directory,
            // keyed by app id; keep this test's install out of it. The guest never touches storage here.
            storageFactory = { MemoryAppStorage() },
            serverCapabilityClient = { null },
            hostUI = { null },
            hostLog = { message ->
                hostLogs.add(message)
                // The production default logs the same lines to logcat; keep them there for the CI lane.
                try { android.util.Log.w("SmushAc11Test", message) } catch (_: Exception) { }
            },
        )
        return HostRepository(deps) { _, rendered -> rendered() }
    }

    /**
     * The production client for one paired server. The record carries the test leaf's SPKI pin, so the
     * handshake is checked by the production pin path (NATIVE-002) as well as by the TLS stack.
     */
    private fun hostApi(serverBase: String, spkiPin: String?): HostApi {
        val trustAnchored = OkHttpClient.Builder()
            .followRedirects(false)
            .followSslRedirects(false)
            .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
            .build()
        val client = newApiClient(serverBase, deviceKey(), ApiClient.pinnedClient(serverBase, spkiPin, trustAnchored))
        return object : HostApi {
            override fun refresh(refreshToken: String) = client.refresh(refreshToken)
            override fun sync(accessToken: String) = client.sync(accessToken)
            override fun ack(accessToken: String, body: JsonObject) = client.ack(accessToken, body)
            override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long) =
                client.objectBytes(accessToken, hash, expectedBytes)
            override fun replay(accessToken: String, item: OutboxItem) = client.replay(accessToken, item)
        }
    }

    /**
     * `ApiClient`'s client-taking constructor — the one [ApiClient.create] itself uses — is `internal`
     * to the `core` module, so a test in another module cannot name it; it is reached reflectively here
     * and nowhere else. Only the TLS trust anchor is substituted: the request construction, the DPoP
     * proof, and the response → `ApiException` mapping this test asserts on all stay production code.
     */
    private fun newApiClient(base: String, key: KeyPair, client: OkHttpClient): ApiClient {
        val constructor = ApiClient::class.java.constructors.singleOrNull {
            it.parameterTypes.size == 4 &&
                it.parameterTypes[0] == String::class.java &&
                it.parameterTypes[1] == KeyPair::class.java &&
                it.parameterTypes[2] == OkHttpClient::class.java
        } ?: error("ApiClient no longer has a (base, key, OkHttpClient, clock) constructor: update this test seam")
        return constructor.newInstance(base, key, client, { System.currentTimeMillis() / 1000 }) as ApiClient
    }

    /** The production device key, under a test alias so the paired key stays untouched. */
    private fun deviceKey(): KeyPair = DeviceKey.getOrCreate("smush.ac11-test-key").pair

    private fun credentialsJson(): String = buildJsonObject {
        put("server", "https://localhost:${server.port}")
        put("serverId", SERVER_ID)
        put("spkiPin", spkiPin())
        put("credentials", buildJsonObject {
            put("accessToken", "fake-access")
            put("refreshToken", "fake-refresh")
            put("deviceId", "fake-device")
            put("serverId", SERVER_ID)
            put("pairingServerId", SERVER_ID)
            put("trustRoot", buildJsonArray {
                add(buildJsonObject {
                    put("keyId", KEY_ID)
                    put("publicKey", TRUST_PUBLIC_KEY)
                    put("status", "active")
                })
            })
        })
    }.toString()

    /** The leaf's SPKI digest as the pairing QR carries it: unpadded base64url (internal/pairing/qr.go). */
    private fun spkiPin(): String = Base64.getUrlEncoder().withoutPadding()
        .encodeToString(MessageDigest.getInstance("SHA-256").digest(leaf.certificate.publicKey.encoded))

    private fun answer(request: RecordedRequest): MockResponse {
        val path = request.path ?: "/"
        requests.add("${request.method} $path")
        return when {
            path == SYNC_PATH -> json(200, syncResponse().toString())
            path == ACK_PATH && request.method == "POST" -> {
                val ackBody = runCatching { Json.parseToJsonElement(request.body.peek().readUtf8()) }.getOrNull()
                ackStatuses.add(ackBody?.jsonObject?.get("status")?.jsonPrimitive?.contentOrNull ?: "?")
                if (ackOutcome == AckOutcome.ACCEPT) json(200, "{}") else json(409, conflictBody())
            }
            path.startsWith(OBJECT_PREFIX) -> json(200, String(bundle, Charsets.UTF_8), "application/octet-stream")
            else -> json(404, """{"error":{"code":"NOT_FOUND","message":"no such route"}}""")
        }
    }

    private fun json(code: Int, body: String, contentType: String = "application/json") = MockResponse()
        .setResponseCode(code)
        .setHeader("Content-Type", contentType)
        .setBody(body)

    /** The CONFLICT the server answers with, carrying (or not carrying) `error.details.currentStatus`. */
    private fun conflictBody(): String {
        val details = conflictDetails
        val tail = if (details == null) "" else ",\"details\":$details"
        return """{"error":{"code":"CONFLICT","message":"deployment cannot move to the reported state"$tail}}"""
    }

    /** One deployment offered for the `recovery/a1` install, at `queued`, as `device/sync` reports it. */
    private fun syncResponse(): JsonObject = buildJsonObject {
        put("protocol", 1)
        put("serverId", SERVER_ID)
        put("apps", buildJsonArray {
            add(buildJsonObject {
                put("appUuid", APP_UUID)
                put("isLauncher", false)
                put("deployment", buildJsonObject {
                    put("sequence", SEQUENCE)
                    put("desiredGeneration", SEQUENCE)
                    put("status", "queued")
                })
                put("release", release)
            })
        })
        put("grants", buildJsonArray { })
    }

    // ---- Seams that must not disturb the app's own state ----

    private class MemoryCredentials(initial: String) : CredentialStorage {
        private var value = initial
        override fun read(): String? = value
        override fun write(value: String) { this.value = value }
    }

    /** The [HostPrefs] shape of `defaultDeps`, backed by a map instead of the app's preference file. */
    private class MemoryHostPrefs : HostPrefs {
        private val data = ConcurrentHashMap<String, Any>()
        override fun allKeys(): Set<String> = data.keys.toSet()
        override fun getString(key: String, default: String?): String? = data[key] as? String ?: default
        @Suppress("UNCHECKED_CAST")
        override fun getStringSet(key: String, default: Set<String>): Set<String> =
            (data[key] as? Set<String>)?.toSet() ?: default
        override fun getLong(key: String, default: Long): Long = (data[key] as? Number)?.toLong() ?: default
        override fun edit(): HostPrefs.Editor {
            val editor = ConcurrentHashMap<String, Any>()
            val removals = mutableSetOf<String>()
            return object : HostPrefs.Editor {
                override fun remove(key: String) = apply { removals.add(key); editor.remove(key) }
                override fun putStringSet(key: String, values: Set<String>) =
                    apply { removals.remove(key); editor[key] = values.toSet() }
                override fun commit(): Boolean {
                    removals.forEach(data::remove)
                    data.putAll(editor)
                    return true
                }
            }
        }
    }

    /** Guest that answers `start()` with one valid `ui.commit`; only the completing case runs with it. */
    private class CommitEngine(private val onPost: (String) -> Unit) : JsEngine {
        override fun eval(source: String): CompletableFuture<Unit> = CompletableFuture.completedFuture(Unit)
        override fun start(): CompletableFuture<Unit> = CompletableFuture.supplyAsync { onPost(COMMIT_JSON) }
        override fun deliver(json: String): CompletableFuture<Unit> = CompletableFuture.completedFuture(Unit)
        override fun close() = Unit
        companion object {
            private const val COMMIT_JSON =
                """{"type":"ui.commit","tree":{"protocol":1,"instanceId":"ac11-instance","revision":1,"root":{"id":"root","type":"Text","props":{"text":"ac11"},"children":[]}}}"""
        }
    }

    private class MemoryAppStorage : AppKeyValueStorage {
        private val data = ConcurrentHashMap<String, String>()
        override fun get(key: String) = data[key]
        override fun set(key: String, value: String) { data[key] = value }
        override fun delete(key: String) { data.remove(key) }
        override fun wipe() = data.clear()
        override fun close() = Unit
    }

    companion object {
        /** The signed counter release and its bundle, the same assets `ReleaseRecoveryTest` installs. */
        private const val RELEASE_ASSET = "recovery/a1.json"
        private const val BUNDLE_ASSET = "recovery/a1.js"
        private const val APP_UUID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
        private const val KEY_ID = "f61sDfThDglWx5_JbjL60w"
        private const val TRUST_PUBLIC_KEY = "1CZt8pXs7SneIcj8CiumMUBiQjjRZSLscdpZfOfGHbw="
        private const val SEQUENCE = 1L
        private const val SERVER_ID = "srv-ac11-test"
        private const val SYNC_PATH = "/api/v1/device/sync"
        private const val ACK_PATH = "/api/v1/device/ack"
        private const val OBJECT_PREFIX = "/api/v1/objects/"
    }
}
