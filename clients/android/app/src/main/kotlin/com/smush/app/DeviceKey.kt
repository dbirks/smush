package com.smush.app

import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.spec.ECGenParameterSpec

object DeviceKey {
    data class Result(val pair: KeyPair, val strongBoxRequested: Boolean)
    fun getOrCreate(alias: String): Result {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        if (store.containsAlias(alias)) return Result(KeyPair(store.getCertificate(alias).publicKey, store.getKey(alias, null) as java.security.PrivateKey), false)
        fun generate(strong: Boolean): KeyPair {
            val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore")
            val builder = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN).setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1")).setDigests(KeyProperties.DIGEST_SHA256)
            if (Build.VERSION.SDK_INT >= 28 && strong) builder.setIsStrongBoxBacked(true)
            generator.initialize(builder.build()); return generator.generateKeyPair()
        }
        if (Build.VERSION.SDK_INT >= 28) try { return Result(generate(true), true) } catch (_: java.security.GeneralSecurityException) { }
        return Result(generate(false), false)
    }
}
