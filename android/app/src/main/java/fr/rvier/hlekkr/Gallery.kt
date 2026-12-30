package fr.rvier.hlekkr

import android.content.Context
import android.media.MediaScannerConnection
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import java.io.File
import java.util.concurrent.atomic.AtomicInteger
import kotlin.coroutines.resume
import kotlin.system.measureTimeMillis

/**
 * Tells Android of the files the core received, replaced or deleted. Written
 * under a hidden name first, they would otherwise be missing from the
 * gallery, or stay in it, until Android goes through the whole storage (at
 * its next start).
 */
object Gallery {
    // Beyond this, Android goes through the folder faster than through the list.
    private const val MANY = 500
    private const val GROUPED_MS = 2000L

    private val waiting = mutableMapOf<String, MutableSet<String>>() // names, by folder
    private val news = Channel<Unit>(Channel.CONFLATED)
    private val scanning = Mutex()

    /** Files of a folder changed; the core waits for the answer. */
    fun changed(root: String, names: List<String>) {
        synchronized(waiting) {
            val known = waiting.getOrPut(root) { mutableSetOf() }
            if (known.size <= MANY) known += names
        }
        news.trySend(Unit)
    }

    /**
     * Scans what changes, many files at a time, for as long as the app runs,
     * with as much rest as work: a whole folder may take hours to arrive.
     */
    suspend fun follow(context: Context) {
        var rest = GROUPED_MS
        while (true) {
            news.receive()
            delay(rest)
            rest = measureTimeMillis { flush(context) }.coerceAtLeast(GROUPED_MS)
        }
    }

    /** Scans what changed until now, and returns once it is done. */
    suspend fun flush(context: Context) = scanning.withLock {
        for (root in synchronized(waiting) { waiting.keys.toList() }) {
            // One folder at a time: an interrupted run leaves the others to the next one.
            val names = synchronized(waiting) { waiting.remove(root) }.orEmpty()
            // Scanning a directory goes through all it holds: a new one comes with its files.
            val paths = if (names.size > MANY) listOf(root) else names.map { "$root/$it" }.filterNot { File(it).isDirectory }
            if (paths.isNotEmpty()) scan(context, paths)
        }
    }

    private suspend fun scan(context: Context, paths: List<String>): Unit = suspendCancellableCoroutine { done ->
        val left = AtomicInteger(paths.size)
        MediaScannerConnection.scanFile(context, paths.toTypedArray(), null) { _, _ ->
            if (left.decrementAndGet() == 0) done.resume(Unit)
        }
    }
}
