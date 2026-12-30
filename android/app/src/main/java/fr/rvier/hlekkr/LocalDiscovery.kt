package fr.rvier.hlekkr

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.util.Log
import fr.rvier.hlekkr.core.mobile.Core

/**
 * Finds devices on the local network with NsdManager (Go's multicast
 * discovery cannot run on Android) and reports them to the core. It runs
 * only while the app is visible or a background synchronization runs.
 * The instance name is the device ID, as its TXT record says (core/discovery).
 */
class LocalDiscovery(context: Context, private val core: Core) {
    private val app = context.applicationContext
    private val nsd = context.getSystemService(NsdManager::class.java)
    private var listener: NsdManager.DiscoveryListener? = null

    fun start() {
        if (listener != null) return
        val l = object : NsdManager.DiscoveryListener {
            override fun onDiscoveryStarted(serviceType: String) {}
            override fun onDiscoveryStopped(serviceType: String) {}
            override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {
                Log.w(TAG, "local discovery failed: $errorCode")
            }
            override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {}
            override fun onServiceFound(info: NsdServiceInfo) = Resolver.resolve(app, info, ::found)
            override fun onServiceLost(info: NsdServiceInfo) {}
        }
        listener = l
        nsd.discoverServices(CoreHolder.brand.getString("mdnsService"), NsdManager.PROTOCOL_DNS_SD, l)
    }

    fun stop() {
        listener?.let {
            try {
                nsd.stopServiceDiscovery(it)
            } catch (_: IllegalArgumentException) {
                // already stopped
            }
        }
        listener = null
    }

    private fun found(info: NsdServiceInfo) {
        val id = info.attributes["id"]?.let { String(it) } ?: return
        if (!info.serviceName.startsWith(id, ignoreCase = true)) return
        @Suppress("DEPRECATION")
        val host = info.host?.hostAddress?.substringBefore('%') ?: return
        runCatching { core.deviceFound(id, host, info.port.toLong()) }
            .onFailure { Log.d(TAG, "found ${info.serviceName}: ${it.message}") }
    }
}

/**
 * Asks for the address of the services found, one at a time for the whole
 * app: older Android versions refuse a second request. A device that has just
 * left does not answer, and Android would wait for it without end: it is
 * given [ANSWER_MS], then comes the next one.
 */
private object Resolver {
    private const val ANSWER_MS = 10_000L

    private val queue = ArrayDeque<Request>()
    private var current: Request? = null
    private var nsd: NsdManager? = null
    private val timer = Handler(Looper.getMainLooper())

    @Synchronized
    fun resolve(app: Context, info: NsdServiceInfo, found: (NsdServiceInfo) -> Unit) {
        if (queue.any { it.info.serviceName == info.serviceName }) return
        queue.addLast(Request(app, info, found))
        if (current == null) next()
    }

    @Synchronized
    private fun next() {
        val r = queue.removeFirstOrNull()
        current = r
        if (r == null) return
        val nsd = nsd ?: r.app.getSystemService(NsdManager::class.java).also { nsd = it }
        @Suppress("DEPRECATION")
        nsd.resolveService(r.info, r)
        timer.postDelayed({ giveUp(r) }, ANSWER_MS)
    }

    @Synchronized
    private fun over(r: Request) {
        if (r === current) next()
    }

    @Synchronized
    private fun giveUp(r: Request) {
        if (r !== current) return
        if (Build.VERSION.SDK_INT >= 34) {
            try {
                nsd?.stopServiceResolution(r)
            } catch (_: IllegalArgumentException) {
                // it has just answered
            }
        } else {
            // It cannot be stopped, and Android refuses the next one from the
            // same client: each context has its own.
            nsd = r.app.createAttributionContext(null).getSystemService(NsdManager::class.java)
        }
        next()
    }

    private class Request(val app: Context, val info: NsdServiceInfo, private val found: (NsdServiceInfo) -> Unit) : NsdManager.ResolveListener {
        override fun onResolveFailed(info: NsdServiceInfo, errorCode: Int) = over(this)

        override fun onServiceResolved(info: NsdServiceInfo) {
            found(info) // even late
            over(this)
        }
    }
}
