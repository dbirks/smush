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
import java.util.concurrent.atomic.AtomicReference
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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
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
 * [ApiClient] (DPoP proof, the 409 → `ApiException` mapping, `error.details.currentStatus` extraction
 * and the NATIVE-002 SPKI pin all on the path), answering against an in-process TLS MockWebServer bound
 * to loopback: nothing leaves the device and no wall-clock sleep is taken — the backoff windows are
 * walked with the injectable host clock ([HostDeps.clock]).
 *
 * CI run 47492808397 failed all four cases with zero ack requests: the per-test logcat showed exactly
 * one `TrafficStats: tagSocket` line — MockWebServer's listening socket, the only inet socket
 * `BlockGuardOs.socket()` tags on a run that never connected — and no accepted connection, so the sync
 * died *before* the client socket existed. Two JVM-mirror-invisible platform steps sit that early: the
 * address lookup of the server host, delegated to the system resolver for a hostname (a numeric literal
 * is parsed in place and never leaves the process), and the policy `StrictMode.initThreadDefaults`
 * installs for an app target of this kind — `detectNetwork` + `penaltyDeathOnNetwork`, enforced by
 * `BlockGuardOs` in that same resolver step. Either throws before a byte is sent, exactly the shape of
 * the failure, and neither can be reproduced on a JVM, so both are removed here: the record carries the
 * numeric loopback URL, and every sync runs on its own worker thread ([sync]) — what production does,
 * since `MainActivity.sync()` wraps `repository.sync()` in `thread { }`. Every assertion now also prints
 * the sync exception tree and the requests the server answered, so a surviving cause names itself
 * instead of an ack count of zero.
 *
 * The offered release is the signed `recovery/a1` asset the other device tests install, so the release
 * verifies under the trust root in the pairing record. The three conflict cases below all fail at the
 * first ack, so their assertions also pin that the refused release is never downloaded and never
 * becomes the active install; the fourth case shows a retained ack being accepted once the server stops
 * conflicting. The only seams swapped out are the pairing record, the preference mirror, the host
 * clock, and the per-install KV store plus (in the completing case only) the guest, so that this test
 * leaves no state behind for the other device tests and no engine-boot timing decides an ack
 * assertion.
 *
 * The release is refused with a 409 CONFLICT whose `error.details.currentStatus` is
 * [missing][conflictWithoutCurrentStatusKeepsTheAckAndRetriesItAfterTheJournaledWindow] (an older
 * server), [`failed`][conflictWithFailedCurrentStatusClosesTheSequenceWithoutRetry] (the server closed
 * the row) or [unrecognised][conflictWithUnrecognisedCurrentStatusBehavesLikeNoCurrentStatus]; the
 * fourth case shows the retained intent is not merely retried but lands once the server stops
 * conflicting (ADR-0032 fail-closed behaviour, AND-ACK-001..005). The
 * [fifth][wrongRecordedPinFailsTheTlsHandshakeAndSendsNoRequestAtAll] case is the negative TLS pin case
 * RR39-010 asked for: with a deliberately wrong recorded pin the sync must die in the handshake, so a
 * regression that dropped the pin from [com.smush.core.ApiClient.pinnedClient] cannot keep this class
 * green.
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
    /** Every `"METHOD path -> status"` the test server answered, in arrival order. */
    private lateinit var requests: MutableList<String>
    /** Host diagnostics of the repository under test, so the journal decisions can be asserted literally. */
    private lateinit var hostLogs: MutableList<String>
    /** The `status` of every ack the server saw, including the refused ones, in arrival order. */
    private lateinit var ackStatuses: MutableList<String>
    /**
     * The `spkiPin` the pairing record carries, when a case overrides it. Null uses the real pin of the
     * test leaf; the RR39-010 negative TLS case sets it to that pin with one byte flipped, which is the
     * only way a *recorded* pin can be wrong on a device (a re-pair, a corrupted record, an attacker).
     */
    @Volatile private var recordedPin: String? = null
    private lateinit var filesDir: Path
    private lateinit var release: JsonElement
    private lateinit var bundle: ByteArray
    /**
     * `https://127.0.0.1:<port>`: the URL the pairing record carries. The address is numeric because
     * that is the only shape the device can be relied on to answer — see [startTestServer].
     */
    private lateinit var serverBase: String
    /** The controllable host clock behind [HostDeps.clock]; the backoff journal is stamped from it. */
    private val now = AtomicLong(0L)

    /** What the ack route answers. */
    private enum class AckOutcome { CONFLICT, ACCEPT }

    /** Read by the test server thread, so volatile. */
    @Volatile private var ackOutcome = AckOutcome.CONFLICT
    /** The `error.details` object of the CONFLICT; null answers without one, as an older server does. */
    @Volatile private var conflictDetails: JsonObject? = null

    @Before fun startTestServer() {
        context = InstrumentationRegistry.getInstrumentation().targetContext
        val assets = InstrumentationRegistry.getInstrumentation().context.assets
        bundle = assets.open(BUNDLE_ASSET).use { it.readBytes() }
        release = Json.parseToJsonElement(assets.open(RELEASE_ASSET).bufferedReader().use { it.readText() })
        requests = CopyOnWriteArrayList()
        hostLogs = CopyOnWriteArrayList()
        ackStatuses = CopyOnWriteArrayList()
        // A throwaway self-signed leaf: exactly the LAN case, and the reason the client below trusts it
        // explicitly instead of the platform store. It carries both loopback names; the record below uses
        // the numeric one, the only address shape whose first step is the same on a JVM and on a device —
        // a numeric literal is parsed in place, while a hostname is handed to the platform resolver (see
        // the class comment for why that step is the prime suspect for CI run 47492808397, in which not
        // one request reached this server). The pin and certificate check then apply to `127.0.0.1`,
        // which is the NATIVE-002 path unchanged.
        leaf = HeldCertificate.Builder()
            .commonName("smush-ac11-test")
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName(LOOPBACK)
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
        serverBase = "https://$LOOPBACK:${server.port}"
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

        assertSync(sync(repo), expectSuccess = false, "an unusable conflict must fail the sync retryably")
        assertCount("one ack attempt per un-suppressed sync", 1, ackCalls())
        assertCount("one sync poll per sync", 1, syncCalls())
        assertText("the intent is journaled, never accepted", "downloading\nfalse", journal("ack-1"))
        assertText("the first backoff window is one second from the stamp", "$t0\n1000", journal("ack-backoff-1"))
        assertCount("nothing may be downloaded behind an unusable conflict", 0, downloadCalls())
        assertNull("the refused release must not become the active install${evidence()}", repo.bundle(APP_UUID))
        assertTrue(
            "the host journals why the sequence is parked${evidence()}",
            hostLogs.any { it.contains("conflicted without usable current status") },
        )

        // Inside the window (one millisecond before the deadline) the sequence is not touched at all.
        now.set(t0 + 999)
        assertSync(sync(repo), expectSuccess = true, "a backoff-skipped sequence is not a sync failure")
        assertCount("no ack inside the window", 1, ackCalls())
        assertCount("the sync itself ran: the sequence was skipped, not the request lost", 2, syncCalls())
        assertCount("no download inside the window", 0, downloadCalls())
        assertText("the window is not shortened by a skipped sync", "$t0\n1000", journal("ack-backoff-1"))

        // At the deadline the retained intent goes out again; the conflict re-arms a doubled window.
        now.set(t0 + 1_000)
        assertSync(sync(repo), expectSuccess = false, "the retained ack is retried at the deadline")
        assertCount("the retry sent the ack", 2, ackCalls())
        assertText("the window doubles", "${t0 + 1_000}\n2000", journal("ack-backoff-1"))

        now.set(t0 + 2_999)
        assertSync(sync(repo), expectSuccess = true, "the doubled window is still skipped")
        assertCount("no ack inside the doubled window", 2, ackCalls())

        now.set(t0 + 3_000)
        assertSync(sync(repo), expectSuccess = false, "the third window ends in another attempt")
        assertCount("the third attempt went out", 3, ackCalls())
        assertCount("five syncs ran", 5, syncCalls())
        assertText("the window doubles again", "${t0 + 3_000}\n4000", journal("ack-backoff-1"))
        assertText("the ack was retained across every window, never dropped", "downloading\nfalse", journal("ack-1"))
        assertCount("still nothing downloaded", 0, downloadCalls())
        assertText("every window re-sent the same retained state", listOf("downloading", "downloading", "downloading").toString(), ackStatuses.toString())
        assertNull("the refused release never became the active install${evidence()}", repo.bundle(APP_UUID))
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

        assertSync(sync(repo), expectSuccess = true, "a terminal conflict is not a sync failure")
        assertCount("the closing conflict was one ack attempt", 1, ackCalls())
        assertText("the journal records the closed sequence", "terminal\nfalse", journal("ack-1"))
        assertText("a closed sequence gets no backoff window", null, journal("ack-backoff-1"))
        assertCount("a closed sequence downloads nothing", 0, downloadCalls())
        assertNull("the refused release must not become the active install${evidence()}", repo.bundle(APP_UUID))
        assertTrue("the host says why the sequence closed${evidence()}", hostLogs.any { it.contains("closed on the server") })

        // A minute later the closed sequence is still closed: no re-ack, no download, no error.
        now.set(t0 + 60_000)
        assertSync(sync(repo), expectSuccess = true, "the next sync of a closed sequence succeeds")
        assertCount("a closed sequence never re-acks", 1, ackCalls())
        assertCount("the second sync ran", 2, syncCalls())
        assertCount("no download after the close", 0, downloadCalls())
        assertText("a closed sequence never acks again", listOf("downloading").toString(), ackStatuses.toString())
        assertText("the journal still says terminal", "terminal\nfalse", journal("ack-1"))
    }

    /**
     * An unrecognised `currentStatus` is as unusable as no status at all: the sequence is parked behind
     * the same 1 s → 2 s ladder rather than being closed on a status the host does not know.
     */
    @Test fun conflictWithUnrecognisedCurrentStatusBehavesLikeNoCurrentStatus() {
        conflictDetails = buildJsonObject { put("currentStatus", "provisioning") }
        val repo = repository()
        val t0 = now.get()

        assertSync(sync(repo), expectSuccess = false, "an unrecognised current status fails the sync retryably")
        assertCount("one ack attempt per un-suppressed sync", 1, ackCalls())
        assertText("the intent is journaled, never accepted", "downloading\nfalse", journal("ack-1"))
        assertText("the same one second window is journaled", "$t0\n1000", journal("ack-backoff-1"))
        assertCount("nothing is downloaded behind an unusable status", 0, downloadCalls())
        assertNull("the refused release must not become the active install${evidence()}", repo.bundle(APP_UUID))

        now.set(t0 + 999)
        assertSync(sync(repo), expectSuccess = true, "the window suppresses the sequence")
        assertCount("no ack inside the window", 1, ackCalls())

        now.set(t0 + 1_000)
        assertSync(sync(repo), expectSuccess = false, "the retained ack is retried at the deadline")
        assertCount("the retry sent the ack", 2, ackCalls())
        assertCount("three syncs ran", 3, syncCalls())
        assertText("the window doubles", "${t0 + 1_000}\n2000", journal("ack-backoff-1"))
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

        assertSync(sync(repo), expectSuccess = false, "the first ack conflicts")
        assertCount("one ack attempt", 1, ackCalls())
        assertText("the intent is journaled, never accepted", "downloading\nfalse", journal("ack-1"))
        assertText("the conflict armed a window", "$t0\n1000", journal("ack-backoff-1"))
        assertCount("nothing is downloaded while the ack is refused", 0, downloadCalls())

        ackOutcome = AckOutcome.ACCEPT
        now.set(t0 + 1_000)
        assertSync(sync(repo), expectSuccess = true, "the retried sync must complete the deployment")

        assertText("the accepted sequence is journalled healthy", "healthy\ntrue", journal("ack-1"))
        assertCount("the bundle was downloaded once the ack was accepted", 1, downloadCalls())
        assertCount("two syncs ran", 2, syncCalls())
        assertText(
            "the retained intent, then the rest of the sequence",
            listOf("downloading", "downloading", "activating", "healthy").toString(),
            ackStatuses.toString(),
        )
        assertText("the install is the new bundle", String(bundle, Charsets.UTF_8), repo.bundle(APP_UUID))
    }

    /**
     * RR39-010: the negative TLS case the four conflict cases cannot cover. The pairing record names the
     * test leaf's SPKI digest with one byte flipped, so the client is pinned to a key the server does not
     * present while the injected trust anchor still accepts the certificate itself — the pin check, not
     * the chain build, is what has to refuse.
     *
     * Every AC-11 case above runs with the *correct* recorded pin, so a regression that dropped the pin
     * from [com.smush.core.ApiClient.pinnedClient] (or normalised it into oblivion) would keep them all
     * green: the handshake would still succeed on the test CA and the sync would behave as before. Here
     * such a regression makes the sync *succeed*, which is exactly what this case forbids — and it also
     * pins that the refusal happens before the request, so a pin failure never reaches the server as an answered request.
     */
    @Test fun wrongRecordedPinFailsTheTlsHandshakeAndSendsNoRequestAtAll() {
        val real = spkiPin()
        recordedPin = flippedPin(real)
        assertTrue(
            "the flipped pin must stay a valid 32-byte digest shape${evidence()}",
            flippedPin(real) != real && flippedPin(real).length == real.length,
        )
        val repo = repository()

        val result = sync(repo)
        assertSync(result, expectSuccess = false, "a wrong recorded pin must fail the sync")
        val tree = result.exceptionOrNull()?.treeText() ?: "sync succeeded with no exception"
        assertTrue(
            "the sync must fail with the pin check, not some other TLS or HTTP error: $tree${evidence()}",
            tree.contains("ServerPinMismatchException") || tree.contains("SSLPeerUnverifiedException"),
        )
        // The handshake never completed, so the test server never parsed a request: nothing to answer.
        assertCount("a pin failure answered no request", 0, requests.size)
        assertCount("MockWebServer parsed no request at all", 0, server.requestCount)
        assertCount("no sync poll was sent", 0, syncCalls())
        assertCount("no ack was sent", 0, ackCalls())
        assertCount("no object was downloaded", 0, downloadCalls())
        assertText("nothing was journalled: the sequence was never offered", null, journal("ack-1"))
        assertNull("nothing may be installed behind a refused handshake${evidence()}", repo.bundle(APP_UUID))
    }

    /** [spkiPin] with its first digest byte XORed by 1: the same length and shape, the wrong value. */
    private fun flippedPin(pin: String): String {
        val digest = Base64.getUrlDecoder().decode(pin)
        digest[0] = (digest[0].toInt() xor 0x01).toByte()
        return Base64.getUrlEncoder().withoutPadding().encodeToString(digest)
    }

    // ---- Device-level server + host harness ----

    /**
     * One production sync, on a worker thread, as its outcome.
     *
     * The worker is what production does (`MainActivity` syncs inside `thread { }`) and it keeps the
     * platform's main-thread network policy out of the test's way: that policy is enforced inside
     * `libcore.io.BlockGuardOs` at the first step of a request, so a sync on the instrumentation thread
     * can die before the client socket exists and the test server therefore answers nothing. Starting
     * and joining the worker is also what makes the writes the test makes between syncs (`now` and
     * [ackOutcome]) visible to it.
     */
    private fun sync(repo: HostRepository): Result<Unit> {
        val outcome = AtomicReference<Result<Unit>?>()
        val worker = Thread({ outcome.set(runCatching { repo.sync() }) }, "smush-ac11-sync")
        worker.start()
        worker.join(SYNC_JOIN_TIMEOUT_MS)
        if (worker.isAlive) {
            worker.interrupt()
            fail("sync did not finish within $SYNC_JOIN_TIMEOUT_MS ms${evidence()}")
        }
        return checkNotNull(outcome.get()) { "the sync worker recorded no outcome${evidence()}" }
    }

    /** The failure-message tail: every request the test server answered, in order, plus host diagnostics. */
    private fun evidence(): String = buildString {
        append("\n  server base      : ").append(serverBase)
        append("\n  requests answered: ").append(requests)
        append("\n  ack statuses     : ").append(ackStatuses)
        append("\n  host diagnostics : ").append(hostLogs.takeLast(12))
        append("\n  journal ack-1    : ").append(journal("ack-1"))
        append("\n  journal backoff  : ").append(journal("ack-backoff-1"))
    }

    /** `Class: message` of this throwable and of every cause and suppressed exception below it. */
    private fun Throwable.treeText(): String {
        val lines = mutableListOf<String>()
        val pending = ArrayDeque<Pair<String, Throwable>>()
        pending.addLast("threw " to this)
        while (pending.isNotEmpty() && lines.size < 16) {
            val (prefix, node) = pending.removeFirst()
            lines += "$prefix${node.javaClass.name}: ${node.message}"
            node.stackTrace.firstOrNull()?.let { lines += "          at $it" }
            node.cause?.takeIf { it !== node }?.let { pending.addLast("  caused by " to it) }
            node.suppressed.forEach { pending.addLast("  suppressed " to it) }
        }
        return lines.joinToString("\n")
    }

    /** Asserts the sync result, naming the exception tree when it is not what the case expects. */
    private fun assertSync(result: Result<Unit>, expectSuccess: Boolean, what: String) {
        if (result.isSuccess == expectSuccess) return
        val describe = result.exceptionOrNull()?.let { "it ${it.treeText()}" } ?: "it succeeded"
        fail("$what: expected sync to ${if (expectSuccess) "succeed" else "fail retryably"}, but $describe${evidence()}")
    }

    private fun assertCount(what: String, expected: Int, actual: Int) =
        assertTrue("$what: expected <$expected> but was <$actual>${evidence()}", expected == actual)

    private fun assertText(what: String, expected: String?, actual: String?) =
        assertTrue("$what: expected <$expected> but was <$actual>${evidence()}", expected == actual)

    /** Ack requests the server answered, in order (the sync endpoint is polled by every sync). */
    private fun ackCalls(): Int = requests.count { it.startsWith("POST $ACK_PATH ") }

    /** Sync polls that were answered: proof that a backoff-suppressed sync reached the server at all. */
    private fun syncCalls(): Int = requests.count { it.startsWith("GET $SYNC_PATH ") }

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
     *
     * A failure to build the client — bad pin shape, unexpected `ApiClient` signature, an unusable
     * trust anchor — is recorded in [hostLogs] before it propagates, so the evidence in a failing
     * message separates "the client never got built" from "the server answered N".
     */
    private fun hostApi(serverBase: String, spkiPin: String?): HostApi {
        val client = runCatching { trustAnchoredClient(serverBase, spkiPin) }.getOrElse { failure ->
            hostLogs.add("test client construction failed for $serverBase (pin=$spkiPin): ${failure.treeText()}")
            throw failure
        }
        return object : HostApi {
            override fun refresh(refreshToken: String) = client.refresh(refreshToken)
            override fun sync(accessToken: String) = client.sync(accessToken)
            override fun ack(accessToken: String, body: JsonObject) = client.ack(accessToken, body)
            override fun objectBytes(accessToken: String, hash: String, expectedBytes: Long) =
                client.objectBytes(accessToken, hash, expectedBytes)
            override fun replay(accessToken: String, item: OutboxItem) = client.replay(accessToken, item)
        }
    }

    /** The production [ApiClient] on a client whose only substitution is the TLS trust anchor. */
    private fun trustAnchoredClient(serverBase: String, spkiPin: String?): ApiClient {
        val trustAnchored = OkHttpClient.Builder()
            .followRedirects(false)
            .followSslRedirects(false)
            .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
            .build()
        return newApiClient(serverBase, deviceKey(), ApiClient.pinnedClient(serverBase, spkiPin, trustAnchored))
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
        } ?: error(
            "ApiClient no longer has a (base, key, OkHttpClient, clock) constructor: update this test seam. " +
                "Public constructors: ${ApiClient::class.java.constructors.joinToString { it.toString() }}",
        )
        return constructor.newInstance(base, key, client, { System.currentTimeMillis() / 1000 }) as ApiClient
    }

    /** The production device key, under a test alias so the paired key stays untouched. */
    private fun deviceKey(): KeyPair = DeviceKey.getOrCreate("smush.ac11-test-key").pair

    private fun credentialsJson(): String = buildJsonObject {
        put("server", serverBase)
        put("serverId", SERVER_ID)
        put("spkiPin", recordedPin ?: spkiPin())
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
        val (code, body, contentType) = when {
            path == SYNC_PATH -> Triple(200, syncResponse().toString(), "application/json")
            path == ACK_PATH && request.method == "POST" -> {
                val ackBody = runCatching { Json.parseToJsonElement(request.body.peek().readUtf8()) }.getOrNull()
                ackStatuses.add(ackBody?.jsonObject?.get("status")?.jsonPrimitive?.contentOrNull ?: "?")
                if (ackOutcome == AckOutcome.ACCEPT) Triple(200, "{}", "application/json") else Triple(409, conflictBody(), "application/json")
            }
            path.startsWith(OBJECT_PREFIX) -> Triple(200, String(bundle, Charsets.UTF_8), "application/octet-stream")
            else -> Triple(404, """{"error":{"code":"NOT_FOUND","message":"no such route"}}""", "application/json")
        }
        requests.add("${request.method} $path -> $code")
        return json(code, body, contentType)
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
        /** The numeric loopback literal the test server is addressed by, and pinned/verified as. */
        private const val LOOPBACK = "127.0.0.1"
        /** A sync that cannot finish this long is hung, not slow: the guest boot it may run has its own 2 s deadline. */
        private const val SYNC_JOIN_TIMEOUT_MS = 60_000L
    }
}
