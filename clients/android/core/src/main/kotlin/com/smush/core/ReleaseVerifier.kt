package com.smush.core

import com.google.crypto.tink.subtle.Ed25519Verify
import java.util.Base64
import kotlinx.serialization.json.Json

class ReleaseVerifier(private val keys: Map<String, ByteArray>) {
    fun verify(release: SignedRelease): Manifest {
        require(release.alg == "Ed25519")
        val key = requireNotNull(keys[release.keyId]) { "Unknown signing key" }
        Ed25519Verify(key).verify(Base64.getDecoder().decode(release.signature), release.manifest.toByteArray(Charsets.UTF_8))
        return Json.decodeFromString<Manifest>(release.manifest)
    }
}
