package com.smush.app

import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.security.keystore.KeyInfo
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.KeyFactory
import java.security.spec.ECGenParameterSpec

object DeviceKey {
    data class Result(val pair: KeyPair, val securityLevel: String)
    internal fun securityLevel(api: Int, level: Int, insideHardware: Boolean): String =
        if (api >= 31) when (level) {
            KeyProperties.SECURITY_LEVEL_STRONGBOX -> "strongbox"
            KeyProperties.SECURITY_LEVEL_TRUSTED_ENVIRONMENT -> "trusted_environment"
            KeyProperties.SECURITY_LEVEL_SOFTWARE -> "software"
            else -> "unknown"
        } else if (insideHardware) "secure_hardware" else "software"
    fun getOrCreate(alias: String): Result {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        fun result(pair: KeyPair): Result {
            val info = KeyFactory.getInstance(pair.private.algorithm, "AndroidKeyStore").getKeySpec(pair.private, KeyInfo::class.java)
            val level = securityLevel(Build.VERSION.SDK_INT, if (Build.VERSION.SDK_INT >= 31) info.securityLevel else -1, if (Build.VERSION.SDK_INT < 31) info.isInsideSecureHardware else false)
            return Result(pair, level)
        }
        if (store.containsAlias(alias)) return result(KeyPair(store.getCertificate(alias).publicKey, store.getKey(alias, null) as java.security.PrivateKey))
        fun generate(strong: Boolean): KeyPair {
            val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore")
            val builder = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN).setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1")).setDigests(KeyProperties.DIGEST_SHA256)
            if (Build.VERSION.SDK_INT >= 28 && strong) builder.setIsStrongBoxBacked(true)
            generator.initialize(builder.build()); return generator.generateKeyPair()
        }
        // StrongBox is optional hardware. Its absence surfaces as StrongBoxUnavailableException, a
        // java.security.ProviderException (a RuntimeException, not a GeneralSecurityException), so both
        // must fall back to the TEE key; catching only GeneralSecurityException made key creation throw on
        // every device without StrongBox (found by AckConflictBackoffInstrumentedTest on the CI emulator).
        if (Build.VERSION.SDK_INT >= 28) try { return result(generate(true)) } catch (_: java.security.GeneralSecurityException) { } catch (_: java.security.ProviderException) { }
        runCatching { store.deleteEntry(alias) } // a failed StrongBox attempt can leave a partial entry
        return result(generate(false))
    }
}
