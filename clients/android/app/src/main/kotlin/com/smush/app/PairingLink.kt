package com.smush.app

import com.smush.core.ApiClient
import java.net.URI
import java.net.URLDecoder
import java.util.Locale

/** Pasted pairing text is unusable; the message is safe to show in the pairing screen. */
internal class PairingLinkException(message: String) : IllegalArgumentException(message)

/**
 * What the host needs from a pairing hand-off (NATIVE-002, AC-22): the HTTPS origin to enroll
 * against and the server SPKI pin to require from that origin, if the hand-off carried one.
 *
 * The console renders `smush://pair?v=1&url=<urlencoded https base URL>&spki=<base64url>`
 * (`internal/pairing/qr.go`); the pin is absent when the server has no TLS leaf to pin, and the
 * whole link is optional — pasting the bare HTTPS URL still pairs, without a pin (TOFU is not
 * implemented on this host).
 */
internal data class PairingLink(val server: String, val spkiPin: String?) {
    companion object {
        /** Scheme of the pairing link the console prints (`QRScheme` in `internal/pairing/qr.go`). */
        const val SCHEME = "smush"

        /** Only `v=1` links exist; anything else is refused rather than guessed at. */
        const val VERSION = "1"

        /** Shown for [com.smush.core.ServerPinMismatchException] in place of a generic error. */
        const val PIN_MISMATCH_MESSAGE = "Server certificate does not match the paired server"

        /** Fragment of the message `ApiClient` puts on a pin failure; asserted by tests so the two stay in sync. */
        const val CORE_PIN_TEXT = "does not match the pinned server SPKI"

        /**
         * Parse pairing text: a `smush://pair` link, or a plain HTTPS base URL. Throws
         * [PairingLinkException] with a user-presentable reason for anything else, including an
         * `spki` value [ApiClient.normalizeSpkiPin] rejects.
         */
        @JvmStatic
        fun parse(raw: String): PairingLink {
            val text = raw.trim()
            if (text.isEmpty()) throw PairingLinkException("Enter the pairing link or the HTTPS server URL")
            if (!text.startsWith("$SCHEME://", ignoreCase = true)) return PairingLink(httpsServer(text), null)

            val link = runCatching { URI(text) }.getOrElse { throw PairingLinkException("Malformed pairing link") }
            if (!link.scheme.equals(SCHEME, ignoreCase = true)) throw PairingLinkException("Malformed pairing link")
            val target = (link.host ?: link.path.trim('/')).lowercase(Locale.ROOT)
            if (target != "pair") throw PairingLinkException("Pairing link must start with $SCHEME://pair")

            val params = linkedMapOf<String, String>()
            for (part in (link.rawQuery ?: "").split('&')) {
                if (part.isEmpty()) continue
                val name = part.substringBefore('=').trim().lowercase(Locale.ROOT)
                if (name.isEmpty() || params.containsKey(name)) continue
                params[name] = part.substringAfter('=', "")
            }
            params["v"]?.let { version ->
                if (version.trim() != VERSION) throw PairingLinkException("Unsupported pairing link version '${version.trim()}'")
            }
            (params.keys - setOf("v", "url", "spki")).firstOrNull()?.let {
                throw PairingLinkException("Pairing link carries unknown parameter '$it'")
            }
            val url = params["url"]?.let { decodePercent(it) }
                ?: throw PairingLinkException("Pairing link carries no server URL")
            val pin = params["spki"]?.takeIf { it.isNotBlank() }?.let { value ->
                runCatching { ApiClient.normalizeSpkiPin(value) }
                    .getOrElse { throw PairingLinkException("Pairing link carries an unusable SPKI pin") }
            }
            return PairingLink(httpsServer(url), pin)
        }

        /** Base URL [ApiClient] will accept: HTTPS, host, no credentials, query, fragment or subpath. */
        private fun httpsServer(raw: String): String {
            val value = raw.trim()
            val uri = runCatching { URI(value) }.getOrElse { throw PairingLinkException("'$value' is not an HTTPS server URL") }
            val path = uri.path ?: ""
            if (uri.scheme?.lowercase(Locale.ROOT) != "https" || uri.host.isNullOrEmpty() ||
                uri.userInfo != null || uri.query != null || uri.fragment != null ||
                !(path.isEmpty() || path == "/")
            ) {
                throw PairingLinkException("'$value' is not an HTTPS server URL")
            }
            return value
        }

        /** `url=` is percent-encoded by the server (`url.QueryEscape`); `%` errors keep the raw text. */
        private fun decodePercent(value: String): String =
            runCatching { URLDecoder.decode(value, Charsets.UTF_8.name()) }.getOrDefault(value)
    }
}

/**
 * True when [failure] is, wraps, suppresses, or aggregates a
 * [com.smush.core.ServerPinMismatchException]. A [com.smush.core.ApiException] can never produce a
 * trustworthy body, so the pairing/sync screen must say the server is not the paired one rather than
 * echoing a transport error; deployments that failed for the pin reason arrive inside the
 * aggregated `IllegalStateException` [com.smush.app.HostRepository.sync] throws, hence the text match.
 */
internal fun hasPinMismatch(failure: Throwable?): Boolean {
    val pending = ArrayDeque(listOf(failure))
    var seen = 0
    while (pending.isNotEmpty() && seen < 32) {
        val node = pending.removeFirst() ?: continue
        seen++
        if (node is com.smush.core.ServerPinMismatchException) return true
        val message = node.message
        if (message != null &&
            (message.contains(PairingLink.PIN_MISMATCH_MESSAGE) || message.contains(PairingLink.CORE_PIN_TEXT))
        ) return true
        node.cause?.let { if (it !== node) pending.add(it) }
        node.suppressed.forEach { pending.add(it) }
    }
    return false
}
