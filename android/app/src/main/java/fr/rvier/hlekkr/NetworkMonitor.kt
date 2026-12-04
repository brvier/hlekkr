package fr.rvier.hlekkr

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.util.Log
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONArray

/**
 * Reports the current network to the core (SPEC.md §10): unmetered,
 * metered or none, with this device's addresses (Go cannot list the
 * interfaces on Android). A metered Wi-Fi counts as mobile data.
 */
object NetworkMonitor {
    private var started = false

    @Synchronized
    fun start(context: Context, core: Core) {
        if (started) return
        started = true
        val cm = context.getSystemService(ConnectivityManager::class.java)
        report(cm, core)
        // The callbacks describe the default network themselves: asking for
        // the active network there races with the change (on a loss, the
        // network going away can still be returned).
        cm.registerDefaultNetworkCallback(object : ConnectivityManager.NetworkCallback() {
            override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) =
                send(core, kind(caps), cm.getLinkProperties(network))
            override fun onLinkPropertiesChanged(network: Network, lp: LinkProperties) =
                send(core, kind(cm.getNetworkCapabilities(network)), lp)
            override fun onLost(network: Network) = send(core, "none", null)
        })
    }

    fun report(context: Context, core: Core) =
        report(context.getSystemService(ConnectivityManager::class.java), core)

    private fun kind(caps: NetworkCapabilities?): String = when {
        caps == null || !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) -> "none"
        caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED) -> "unmetered"
        else -> "metered"
    }

    /** Reports the active network (at start, and before a background synchronization). */
    private fun report(cm: ConnectivityManager, core: Core) {
        val network = cm.activeNetwork
        send(core, kind(network?.let { cm.getNetworkCapabilities(it) }), network?.let { cm.getLinkProperties(it) })
    }

    private fun send(core: Core, kind: String, lp: LinkProperties?) {
        val addrs = JSONArray()
        lp?.linkAddresses?.forEach { la ->
            la.address.hostAddress?.substringBefore('%')?.let { addrs.put(it) }
        }
        try {
            core.setNetwork(kind, addrs.toString())
        } catch (e: Exception) {
            Log.w(TAG, "network report", e)
        }
    }
}
