package com.smush.core

import java.io.IOException
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import javax.net.ssl.SSLPeerUnverifiedException
import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.After
import org.junit.Assert.*
import org.junit.Before
import org.junit.Test

/**
 * NATIVE-002: the Android client must be able to pin the server SPKI it learned at pairing instead of
 * trusting any platform-valid certificate. Exercised against a real TLS MockWebServer with a self-signed
 * leaf, as a self-signed server is exactly the Smush LAN case.
 */
class ApiClientPinTest {
    private lateinit var server: MockWebServer
    private lateinit var leaf: HeldCertificate
    private lateinit var serverTls: HandshakeCertificates
    private lateinit var clientTls: HandshakeCertificates

    @Before
    fun startTlsServer() {
        leaf = HeldCertificate.Builder()
            .commonName("smush-test")
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName("127.0.0.1")
            .ecdsa256()
            .build()
        serverTls = HandshakeCertificates.Builder().heldCertificate(leaf).build()
        clientTls = HandshakeCertificates.Builder().addTrustedCertificate(leaf.certificate).build()
        server = MockWebServer()
        server.useHttps(serverTls.sslSocketFactory(), false)
        server.start()
    }

    @After
    fun stopTlsServer() {
        server.shutdown()
    }

    private fun pair() = KeyPairGenerator.getInstance("EC").apply { initialize(ECGenParameterSpec("secp256r1")) }.generateKeyPair()

    /** Self-signed certificates are not platform-trusted, so the test client trusts this leaf only. */
    private fun trustClient(): OkHttpClient = OkHttpClient.Builder()
        .followRedirects(false)
        .followSslRedirects(false)
        .sslSocketFactory(clientTls.sslSocketFactory(), clientTls.trustManager)
        .build()

    private fun base(): String = "https://localhost:${server.port}"

    private fun pinnedApi(pin: String?): ApiClient =
        ApiClient(base(), pair(), ApiClient.pinnedClient(base(), pin, trustClient())) { 0 }

    /** SHA-256 of the DER SubjectPublicKeyInfo, which is what X509Certificate.publicKey.encoded holds. */
    private fun spkiDigest(certificate: X509Certificate) =
        MessageDigest.getInstance("SHA-256").digest(certificate.publicKey.encoded)

    private fun paddedPin(certificate: X509Certificate) = Base64.getEncoder().encodeToString(spkiDigest(certificate))

    /** How the pairing QR encodes the same digest: unpadded base64url (internal/pairing/qr.go). */
    private fun qrPin(certificate: X509Certificate) = Base64.getUrlEncoder().withoutPadding().encodeToString(spkiDigest(certificate))

    private fun ok() = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json").setBody("""{"protocol":1}""")

    private fun Throwable.tree(): List<Throwable> {
        val out = mutableListOf<Throwable>()
        val pending = ArrayDeque(listOf(this))
        while (pending.isNotEmpty() && out.size < 32) {
            val node = pending.removeFirst()
            out += node
            node.cause?.let { if (it !== node) pending.add(it) }
            node.suppressed.forEach { pending.add(it) }
        }
        return out
    }

    /** A pin failure can arrive as a cause or, with OkHttp's dual-stack fast fallback, as a suppressed exception. */
    private fun Throwable.hasPinFailure() = tree().any { it is SSLPeerUnverifiedException }

    private fun Throwable.hasTlsFailure() = tree().any { it is javax.net.ssl.SSLException }

    @Test fun correctPinAllowsRequest() {
        server.enqueue(ok())
        assertEquals(1, pinnedApi(paddedPin(leaf.certificate)).sync("fake-access-token").getValue("protocol").jsonPrimitive.int)
    }

    @Test fun pairingQrPinFormatIsAcceptedUnchanged() {
        val qr = qrPin(leaf.certificate)
        server.enqueue(ok())
        assertTrue(pinnedApi(qr).sync("fake-access-token").containsKey("protocol"))
        val expected = "sha256/" + paddedPin(leaf.certificate)
        assertEquals(expected, ApiClient.normalizeSpkiPin(qr))
        assertEquals(expected, ApiClient.normalizeSpkiPin("$qr="))
        assertEquals(expected, ApiClient.normalizeSpkiPin(paddedPin(leaf.certificate)))
        assertEquals(expected, ApiClient.normalizeSpkiPin("sha256:" + paddedPin(leaf.certificate)))
        assertEquals(expected, ApiClient.normalizeSpkiPin(spkiDigest(leaf.certificate).joinToString("") { "%02x".format(it) }))
    }

    @Test fun wrongPinFailsWithTypedListError() {
        server.enqueue(ok())
        val rogue = HeldCertificate.Builder().commonName("rogue").addSubjectAlternativeName("localhost").ecdsa256().build()
        val failure = runCatching { pinnedApi(paddedPin(rogue.certificate)).sync("fake-access-token") }.exceptionOrNull()
        assertTrue("expected ServerPinMismatchException, got $failure", failure is ServerPinMismatchException)
        val mismatch = failure as ServerPinMismatchException
        assertEquals("localhost", mismatch.hostname)
        assertTrue("the transport failure is kept as the cause", mismatch.cause is IOException)
        assertTrue("the cause tree must carry the OkHttp pin failure", mismatch.hasPinFailure())
    }

    @Test fun absentPinLeavesClientUnchangedAndBehaviourIsSame() {
        val unpinned = trustClient()
        assertSame(unpinned, ApiClient.pinnedClient(base(), null, unpinned))
        assertSame(unpinned, ApiClient.pinnedClient(base(), "   ", unpinned))
        server.enqueue(ok())
        // Same client, same trust manager, no pin: the request behaves exactly as before this change.
        assertEquals(1, ApiClient(base(), pair(), unpinned) { 0 }.sync("fake-access-token").getValue("protocol").jsonPrimitive.int)
    }

    @Test fun malformedPinIsRejectedAtConstruction() {
        for (bad in listOf("not-a-pin", "sha256/short", "sha256/" + "A".repeat(44), "sha256:!!!!")) {
            assertTrue(bad, runCatching { ApiClient.normalizeSpkiPin(bad) }.exceptionOrNull() is IllegalArgumentException)
        }
        assertTrue(runCatching { ApiClient(base(), pair(), "!!!") }.exceptionOrNull() is IllegalArgumentException)
        assertNull(ApiClient.normalizeSpkiPin(null))
        assertNull(ApiClient.normalizeSpkiPin(""))
        assertNull(ApiClient.normalizeSpkiPin("  "))
    }

    @Test fun httpBaseUrlIsRejectedEvenWithPin() {
        val http = "http://localhost:${server.port}"
        val pin = paddedPin(leaf.certificate)
        assertTrue(runCatching { ApiClient(http, pair()) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { ApiClient(http, pair(), pin) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { ApiClient.create(http, pair(), pin) }.exceptionOrNull() is IllegalArgumentException)
        assertTrue(runCatching { ApiClient("$http/x", pair(), pin) }.exceptionOrNull() is IllegalArgumentException)
    }

    @Test fun redirectsAreStillNotFollowedWhenPinned() {
        server.enqueue(MockResponse().setResponseCode(302).setHeader("Location", "https://localhost:${server.port}/api/v1/elsewhere").setBody(""))
        server.enqueue(ok())
        val failure = runCatching { pinnedApi(paddedPin(leaf.certificate)).sync("fake-access-token") }.exceptionOrNull()
        assertTrue("expected ApiException, got $failure", failure is ApiException)
        assertEquals(302, (failure as ApiException).status)
        assertEquals("only the original request may reach the server", 1, server.requestCount)
    }

    @Test fun factoryInstallsPinAndLeavesPlatformTrustAlone() {
        server.enqueue(ok())
        val api = ApiClient.create(base(), pair(), qrPin(leaf.certificate))
        val failure = runCatching { api.sync("fake-access-token") }.exceptionOrNull()
        // The factory adds pinning but does not touch platform trust, so the self-signed leaf still fails TLS.
        assertTrue("expected a TLS failure, got $failure", failure is IOException && failure.hasTlsFailure())
        assertTrue("a TLS trust failure must not be reported as a pin failure", failure != null && !failure.hasPinFailure())
        assertTrue(ApiClient.pinnedClient(base(), qrPin(leaf.certificate)).certificatePinner.pins.isNotEmpty())
        assertTrue(ApiClient.pinnedClient(base(), null).certificatePinner.pins.isEmpty())
    }
}
