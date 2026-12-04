package fr.rvier.hlekkr

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.util.Log
import fr.rvier.hlekkr.core.mobile.Core

/**
 * Finds devices on the local network with NsdManager (Go's multicast
 * discovery cannot run on Android) and reports them to the core. It runs
 * only while the app is visible or a background synchronization runs.
 * The instance name is the device ID, as its TXT record says (core/discovery).
 */
class LocalDiscovery(context: Context, private val core: Core) {
    private val nsd = context.getSystemService(NsdManager::class.java)
    private val queue = ArrayDeque<NsdServiceInfo>()
    private var resolving = false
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
            override fun onServiceFound(info: NsdServiceInfo) = enqueue(info)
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

    @Synchronized
    private fun enqueue(info: NsdServiceInfo) {
        queue.addLast(info)
        if (!resolving) next()
    }

    // One resolution at a time: older Android versions refuse a second one.
    @Synchronized
    private fun next() {
        val info = queue.removeFirstOrNull()
        if (info == null) {
            resolving = false
            return
        }
        resolving = true
        @Suppress("DEPRECATION")
        nsd.resolveService(info, object : NsdManager.ResolveListener {
            override fun onResolveFailed(i: NsdServiceInfo, errorCode: Int) = next()
            override fun onServiceResolved(i: NsdServiceInfo) {
                found(i)
                next()
            }
        })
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
