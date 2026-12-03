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
    fun getOrCreate(alias: String): Result {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        fun result(pair: KeyPair): Result {
            val info = KeyFactory.getInstance(pair.private.algorithm, "AndroidKeyStore").getKeySpec(pair.private, KeyInfo::class.java)
            val level = if (Build.VERSION.SDK_INT >= 31) when (info.securityLevel) {
                KeyProperties.SECURITY_LEVEL_STRONGBOX -> "strongbox"
                KeyProperties.SECURITY_LEVEL_TRUSTED_ENVIRONMENT -> "trusted_environment"
                KeyProperties.SECURITY_LEVEL_SOFTWARE -> "software"
                else -> "unknown"
            } else if (info.isInsideSecureHardware) "secure_hardware" else "software"
            return Result(pair, level)
        }
        if (store.containsAlias(alias)) return result(KeyPair(store.getCertificate(alias).publicKey, store.getKey(alias, null) as java.security.PrivateKey))
        fun generate(strong: Boolean): KeyPair {
            val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore")
            val builder = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN).setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1")).setDigests(KeyProperties.DIGEST_SHA256)
            if (Build.VERSION.SDK_INT >= 28 && strong) builder.setIsStrongBoxBacked(true)
            generator.initialize(builder.build()); return generator.generateKeyPair()
        }
        if (Build.VERSION.SDK_INT >= 28) try { return result(generate(true)) } catch (_: java.security.GeneralSecurityException) { }
        return result(generate(false))
    }
}
