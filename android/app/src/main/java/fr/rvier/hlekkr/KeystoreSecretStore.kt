package fr.rvier.hlekkr

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.system.Os
import android.system.OsConstants
import fr.rvier.hlekkr.core.mobile.SecretStore
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.security.KeyStore
import javax.crypto.AEADBadTagException
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * The core's secrets (identity, folder keys), each in its own file
 * encrypted with AES-256-GCM under a non-exportable Android Keystore key
 * (docs/CRYPTO.md §1): 12-byte nonce, then ciphertext and tag; the secret's
 * name is the associated data.
 */
class KeystoreSecretStore(context: Context) : SecretStore {
    private val dir = File(context.noBackupFilesDir, "secrets").apply { mkdirs() }

    /** The Keystore no longer has the key of the secrets stored here: no one will read them. */
    @Volatile
    var lost = false
        private set

    /**
     * The key of the secrets, made for the first of them. It is not made
     * again once there are secrets: they would stay unreadable, with nothing
     * left to say that a key was lost.
     */
    private fun key(): SecretKey {
        val ks = KeyStore.getInstance(KEYSTORE).apply { load(null) }
        (ks.getKey(ALIAS, null) as? SecretKey)?.let { return it }
        if (dir.list().orEmpty().any { !it.startsWith(".") }) {
            lost = true
            throw IOException("the Keystore key of the secrets is gone")
        }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        gen.init(
            KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build()
        )
        return gen.generateKey()
    }

    private fun file(name: String): File {
        require(name.isNotEmpty() && !name.startsWith(".") && File(name).name == name) { "invalid secret name" }
        return File(dir, name)
    }

    @Synchronized
    override fun load(name: String): ByteArray? {
        val f = file(name)
        if (!f.exists()) return null
        val b = f.readBytes()
        require(b.size > NONCE + TAG_BYTES) { "secret $name is truncated" }
        val c = Cipher.getInstance(TRANSFORMATION)
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BYTES * 8, b, 0, NONCE))
        c.updateAAD(name.toByteArray())
        try {
            return c.doFinal(b, NONCE, b.size - NONCE)
        } catch (e: AEADBadTagException) {
            lost = true
            throw IOException("secret $name was stored under another key", e)
        }
    }

    @Synchronized
    override fun save(name: String, data: ByteArray?) {
        val f = file(name)
        if (data == null || data.isEmpty()) {
            check(!f.exists() || f.delete()) { "cannot delete secret $name" }
            return
        }
        val c = Cipher.getInstance(TRANSFORMATION)
        c.init(Cipher.ENCRYPT_MODE, key())
        c.updateAAD(name.toByteArray())
        val sealed = c.doFinal(data)
        val nonce = c.iv
        check(nonce.size == NONCE) { "unexpected nonce size ${nonce.size}" }
        val tmp = File(dir, ".$name.tmp")
        FileOutputStream(tmp).use {
            it.write(nonce)
            it.write(sealed)
            it.fd.sync()
        }
        check(tmp.renameTo(f)) { "cannot store secret $name" }
        // The new name too must outlive a power cut.
        val d = Os.open(dir.path, OsConstants.O_RDONLY, 0)
        try {
            Os.fsync(d)
        } finally {
            Os.close(d)
        }
    }

    private companion object {
        const val KEYSTORE = "AndroidKeyStore"
        const val ALIAS = "secrets-v1"
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val NONCE = 12
        const val TAG_BYTES = 16
    }
}
