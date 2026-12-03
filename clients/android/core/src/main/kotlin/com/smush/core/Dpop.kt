package com.smush.core

import java.security.KeyPair
import java.security.MessageDigest
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.util.Base64
import java.util.UUID
import kotlinx.serialization.json.*

object Dpop {
    private fun b64(b: ByteArray) = Base64.getUrlEncoder().withoutPadding().encodeToString(b)
    private fun coord(v: java.math.BigInteger): String { val b = v.toByteArray(); return b64(ByteArray(32).also { b.copyInto(it, 32 - minOf(32, b.size), maxOf(0, b.size - 32)) }) }
    fun jwk(key: ECPublicKey): JsonObject = buildJsonObject { put("crv", "P-256"); put("kty", "EC"); put("x", coord(key.w.affineX)); put("y", coord(key.w.affineY)) }
    fun thumbprint(key: ECPublicKey): String = b64(MessageDigest.getInstance("SHA-256").digest(jwk(key).toString().toByteArray()))
    fun proof(pair: KeyPair, method: String, uri: String, accessToken: String? = null, now: Long = System.currentTimeMillis() / 1000, nonce: String? = null): String {
        val url = java.net.URI(uri); require(url.scheme == "https" && url.host != null)
        val htu = java.net.URI(url.scheme, null, url.host, url.port, url.path.ifEmpty { "/" }, null, null).toASCIIString()
        val header = buildJsonObject { put("typ", "dpop+jwt"); put("alg", "ES256"); put("jwk", jwk(pair.public as ECPublicKey)) }
        val claims = buildJsonObject { put("jti", UUID.randomUUID().toString()); put("htm", method.uppercase()); put("htu", htu); put("iat", now); if (accessToken != null) put("ath", b64(MessageDigest.getInstance("SHA-256").digest(accessToken.toByteArray()))); if (!nonce.isNullOrBlank()) put("nonce", nonce) }
        val input = b64(header.toString().toByteArray()) + "." + b64(claims.toString().toByteArray())
        val sig = Signature.getInstance("SHA256withECDSA"); sig.initSign(pair.private); sig.update(input.toByteArray())
        return input + "." + b64(derToRaw(sig.sign()))
    }
    internal fun derToRaw(der: ByteArray): ByteArray {
        require(der.size in 8..72 && der[0] == 0x30.toByte() && der[1].toInt() == der.size - 2 && der[2] == 0x02.toByte())
        val rlen = der[3].toInt(); val s = 4 + rlen; require(rlen in 1..33 && s + 2 <= der.size && der[s] == 0x02.toByte())
        val slen = der[s + 1].toInt(); require(slen in 1..33 && s + 2 + slen == der.size)
        val out = ByteArray(64)
        fun copy(start: Int, len: Int, dest: Int) { if (len == 33) require(der[start] == 0.toByte()); val count = minOf(len, 32); der.copyInto(out, dest + 32 - count, start + len - count, start + len) }
        copy(4, rlen, 0); copy(s + 2, slen, 32); return out
    }
}
