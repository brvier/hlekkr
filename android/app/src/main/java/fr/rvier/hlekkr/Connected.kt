package fr.rvier.hlekkr

import android.app.Notification
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import androidx.core.content.edit
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * "Stay connected" (D46), off by default: a foreground service keeps the
 * process, and so the core, running between two wakes. The other devices
 * reach the phone at any time, and what they change arrives at once instead
 * of at the next wake. The periodic wake (D34) goes on beside it: it
 * rescans this phone's folders, and starts the service again if Android
 * stopped it.
 */
object Connected {
    const val OFF = "off"
    const val WIFI = "wifi"
    const val ALWAYS = "always"
    private const val PREFS = "connected"
    private const val KEY_MODE = "mode"
    private const val RESUME = "connected-resume"

    private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    fun mode(context: Context): String = prefs(context).getString(KEY_MODE, OFF) ?: OFF

    /** Changes the option and applies it at once. */
    fun set(context: Context, mode: String) {
        prefs(context).edit { putString(KEY_MODE, mode) }
        WorkManager.getInstance(context).cancelUniqueWork(RESUME)
        context.stopService(Intent(context, ConnectedService::class.java))
        ensure(context)
    }

    /**
     * Starts the service when the option asks for it: always, or on an
     * unmetered network only. Android refuses a foreground service started
     * from the background without the battery exemption: the periodic wakes
     * then go on alone.
     */
    fun ensure(context: Context) {
        when (mode(context)) {
            OFF -> return
            WIFI -> if (metered(context)) {
                resumeOnWifi(context)
                return
            }
        }
        try {
            ContextCompat.startForegroundService(context, Intent(context, ConnectedService::class.java))
        } catch (e: Exception) {
            Log.w(TAG, "stay connected: service refused: ${e.message}")
        }
    }

    /** On mobile data with "Wi-Fi only": the service starts again with the Wi-Fi. */
    fun resumeOnWifi(context: Context) {
        val req = OneTimeWorkRequestBuilder<ResumeWorker>()
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.UNMETERED).build())
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(RESUME, ExistingWorkPolicy.REPLACE, req)
    }

    fun metered(caps: NetworkCapabilities?): Boolean =
        caps != null && caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) &&
            !caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED)

    private fun metered(context: Context): Boolean {
        val cm = context.getSystemService(ConnectivityManager::class.java)
        return metered(cm.activeNetwork?.let { cm.getNetworkCapabilities(it) })
    }
}

/** Starts the service again once the Wi-Fi is back. */
class ResumeWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result {
        Connected.ensure(applicationContext)
        return Result.success()
    }
}

class ConnectedService : Service() {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private var callback: ConnectivityManager.NetworkCallback? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        ServiceCompat.startForeground(
            this, NOTIFICATION_ID, notification(),
            if (Build.VERSION.SDK_INT >= 34) ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE else 0,
        )
        scope.launch {
            runCatching { withContext(Dispatchers.IO) { CoreHolder.get(this@ConnectedService) } }
                .onFailure {
                    Log.w(TAG, "stay connected: core not started", it)
                    stopSelf()
                    return@launch
                }
            // Files to receive: a synchronization keeps the phone awake for
            // the transfer, and shows it.
            CoreHolder.events.collect { e ->
                if (e.optString("type") == "folder-state" && e.optString("message") == "syncing") {
                    Scheduler.syncNow(this@ConnectedService)
                }
            }
        }
        if (Connected.mode(this) == Connected.WIFI) {
            val cm = getSystemService(ConnectivityManager::class.java)
            val cb = object : ConnectivityManager.NetworkCallback() {
                override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) {
                    if (Connected.metered(caps)) {
                        Connected.resumeOnWifi(this@ConnectedService)
                        stopSelf()
                    }
                }
            }
            cm.registerDefaultNetworkCallback(cb)
            callback = cb
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (Connected.mode(this) == Connected.OFF) {
            stopSelf()
            return START_NOT_STICKY
        }
        // Killed for memory: Android starts it again.
        return START_STICKY
    }

    override fun onDestroy() {
        callback?.let { getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(it) }
        scope.cancel()
        super.onDestroy()
    }

    private fun notification(): Notification {
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return Notification.Builder(this, App.CHANNEL_CONNECTED)
            .setContentTitle(getString(R.string.notif_connected))
            .setContentText(getString(R.string.notif_connected_text))
            .setSmallIcon(R.drawable.ic_notification)
            .setContentIntent(open)
            .setOngoing(true)
            .build()
    }

    companion object {
        // SyncWorker's transfer notification is 1.
        const val NOTIFICATION_ID = 2
    }
}
