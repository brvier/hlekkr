package fr.rvier.hlekkr

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.util.Log
import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.core.mobile.Mobile
import org.json.JSONArray
import org.json.JSONObject
import java.net.NetworkInterface
import java.net.SocketException

/**
 * Reports what the phone is connected to, for the core to judge (SPEC.md
 * §10): what the network costs, and where the other devices may reach this
 * one (Go cannot list the interfaces on Android).
 */
object NetworkMonitor {
    private lateinit var cm: ConnectivityManager
    private var core: Core? = null

    /** The network lost last: Android may name it as the active one a little longer. */
    @Volatile
    private var lost: Network? = null

    @Synchronized
    fun start(context: Context, core: Core) {
        if (this.core != null) return
        cm = context.getSystemService(ConnectivityManager::class.java)
        this.core = core
        report()
        cm.registerDefaultNetworkCallback(Callback())
        // Under a VPN, the Wi-Fi and the cable are not the default network.
        val local = NetworkRequest.Builder()
            .addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
            .addTransportType(NetworkCapabilities.TRANSPORT_ETHERNET)
            .build()
        cm.registerNetworkCallback(local, Callback())
    }

    // The callbacks only say that something changed: each report is made of
    // what Android says at that time, one after the other, so that the last
    // one is right.
    private class Callback : ConnectivityManager.NetworkCallback() {
        override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) = report()
        override fun onLinkPropertiesChanged(network: Network, lp: LinkProperties) = report()
        override fun onLost(network: Network) {
            lost = network
            report()
        }
    }

    /** Reports the networks as they are now (also before a background synchronization). */
    @Synchronized
    fun report() {
        val core = core ?: return
        try {
            core.setNetworks(describe(cm))
        } catch (e: Exception) {
            Log.w(TAG, "network report", e)
        }
    }

    /** Whether the network in use is metered; the core does not have to run. */
    fun metered(context: Context): Boolean =
        Mobile.metered(describe(context.getSystemService(ConnectivityManager::class.java)))

    /** What mobile.SetNetworks takes. */
    private fun describe(cm: ConnectivityManager): String {
        val networks = JSONArray()
        val interfaces = mutableSetOf<String?>()
        val active = cm.activeNetwork
        // Deprecated so that apps wait for callbacks instead of asking again
        // and again; here a callback says when to ask.
        @Suppress("DEPRECATION")
        val all = cm.allNetworks
        for (n in all) {
            val caps = cm.getNetworkCapabilities(n) ?: continue
            val lp = cm.getLinkProperties(n) ?: continue
            interfaces += lp.interfaceName
            if (n == lost) continue
            networks.put(
                JSONObject()
                    .put("default", n == active)
                    .put("internet", caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET))
                    .put("metered", !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED))
                    .put("vpn", caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN))
                    .put("wifi", caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI))
                    .put("ethernet", caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))
                    .put("cellular", caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR))
                    .put("addresses", JSONArray(lp.linkAddresses.map { it.address.hostAddress }))
            )
        }
        return JSONObject().put("networks", networks).put("interfaces", others(interfaces)).toString()
    }

    /** The interfaces that belong to no network: the phone makes one to share its connection. */
    private fun others(known: Set<String?>): JSONArray {
        val out = JSONArray()
        try {
            for (i in NetworkInterface.getNetworkInterfaces()?.toList().orEmpty()) {
                if (i.name in known || !i.isUp) continue
                out.put(
                    JSONObject()
                        .put("multicast", i.supportsMulticast())
                        .put("addresses", JSONArray(i.inetAddresses.toList().map { it.hostAddress }))
                )
            }
        } catch (e: SocketException) {
            Log.w(TAG, "network interfaces", e)
        }
        return out
    }
}
