package com.smush.app

import com.smush.core.ApiClient
import com.smush.core.ApiException
import com.smush.core.ServerPinMismatchException
import java.io.IOException
import java.util.Base64
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * NATIVE-002: what the pairing screen accepts, and what it must say when the answer comes back from
 * a server that does not hold the key the pairing link named. Parsing runs on the JVM, so the shapes
 * below are the ones `internal/pairing/qr.go` really prints.
 */
class PairingLinkTest {
    /** 32 bytes of SHA-256, as the QR carries it: unpadded base64url (`base64.RawURLEncoding`). */
    private val pinBytes = ByteArray(32) { (it * 11 + 3).toByte() }
    private val qrPin = Base64.getUrlEncoder().withoutPadding().encodeToString(pinBytes)
    private val okhttpPin = "sha256/" + Base64.getEncoder().encodeToString(pinBytes)

    @Test
    fun parsesTheQrPayloadTheServerRenders() {
        val link = PairingLink.parse("smush://pair?v=1&url=https%3A%2F%2Fsmush.test&spki=$qrPin")

        assertEquals("https://smush.test", link.server)
        assertEquals(okhttpPin, link.spkiPin)
        // The pin must already be in the one form OkHttp's CertificatePinner takes: a value needing
        // further work would leave this device pairing without meaning to.
        assertEquals(okhttpPin, ApiClient.normalizeSpkiPin(link.spkiPin))
    }

    @Test
    fun parsesAHostWithAPortAndKeepsQueryParameterOrderIrrelevant() {
        val link = PairingLink.parse("smush://pair?spki=$qrPin&url=https%3A%2F%2Fsmush.test%3A8443&v=1")

        assertEquals("https://smush.test:8443", link.server)
        assertEquals(okhttpPin, link.spkiPin)
    }

    @Test
    fun pairingLinkWithoutAPinPairsUnpinned() {
        val link = PairingLink.parse("smush://pair?v=1&url=https%3A%2F%2Fsmush.test")

        assertEquals("https://smush.test", link.server)
        assertNull("a server without a TLS leaf to pin must not invent one", link.spkiPin)
    }

    @Test
    fun plainHttpsUrlStillWorks() {
        assertEquals(PairingLink("https://smush.test", null), PairingLink.parse("  https://smush.test  "))
        assertEquals(PairingLink("https://smush.test:8443/", null), PairingLink.parse("https://smush.test:8443/"))
    }

    @Test
    fun rejectsAnythingThatIsNeitherALinkNorAnHttpsOrigin() {
        for (input in listOf(
            "",
            "   ",
            "not a url at all",
            "http://smush.test",
            "smush://pair",
            "smush://pair?v=2&url=https%3A%2F%2Fsmush.test",
            "smush://pair?v=1&url=http%3A%2F%2Fsmush.test&spki=$qrPin",
            "smush://pair?v=1&url=",
            "smush://unpair?v=1&url=https%3A%2F%2Fsmush.test",
            "smush://pair?v=1&url=https%3A%2F%2Fsmush.test&spki=not%20base64%20%21%21",
            "smush://pair?v=1&url=https%3A%2F%2Fsmush.test&token=secret",
            "https://user@smush.test",
            "https://smush.test/path",
            "https://smush.test?next=1",
            "https://smush.test#frag",
            "ftp://smush.test",
        )) {
            val failure = runCatching { PairingLink.parse(input) }.exceptionOrNull()
            assertTrue("must refuse '$input'", failure is PairingLinkException)
        }
    }

    @Test
    fun anUnusablePinIsRefusedRatherThanIgnored() {
        // Silently dropping the pin is the one outcome that must not happen: the device would pair and
        // then trust any certificate, exactly as if NATIVE-002 had not been implemented.
        for (spki in listOf("!!!", "aGVsbG8", "sha256:zzzz", "")) {
            val failure = runCatching {
                PairingLink.parse("smush://pair?v=1&url=https%3A%2F%2Fsmush.test&spki=$spki")
            }.exceptionOrNull()
            if (spki.isEmpty()) {
                assertTrue("an empty spki is the same as no pin", failure == null)
            } else {
                assertTrue("must refuse spki='$spki'", failure is PairingLinkException)
            }
        }
    }

    @Test
    fun pinMismatchIsRecognisedWhereverItSurfaces() {
        val mismatch = ServerPinMismatchException("smush.test", "Server certificate does not match ${PairingLink.CORE_PIN_TEXT} smush.test", null)

        assertTrue(hasPinMismatch(mismatch))
        assertTrue(hasPinMismatch(IOException("TLS failure", mismatch)))
        assertTrue("OkHttp aggregates dual-stack failures as suppressed", hasPinMismatch(
            IOException("Connect exception").apply { addSuppressed(mismatch) },
        ))
        assertTrue("sync aggregates deployment failures", hasPinMismatch(
            IllegalStateException("2 app deployment(s) failed", mismatch),
        ))
        assertTrue("the message alone must be enough for an aggregated failure", hasPinMismatch(RuntimeException(mismatch.message)))
    }

    @Test
    fun otherFailuresStayThemselves() {
        assertFalse(hasPinMismatch(null))
        assertFalse(hasPinMismatch(ApiException(401, "invalid_token", null, "Token expired")))
        assertFalse(hasPinMismatch(IOException("Connect refused")))
        assertFalse("a server speaking its own mind is not a pin failure", hasPinMismatch(
            IllegalStateException("1 app deployment(s) failed: App did not render a valid UI within 2 seconds"),
        ))
    }

    @Test
    fun theShownMessageIsTheRequiredOne() {
        assertEquals("Server certificate does not match the paired server", PairingLink.PIN_MISMATCH_MESSAGE)
    }

}
