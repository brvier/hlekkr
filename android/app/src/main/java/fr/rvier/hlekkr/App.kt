package fr.rvier.hlekkr

import android.app.Application
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.os.Build
import android.provider.Settings
import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.core.mobile.EventListener
import fr.rvier.hlekkr.core.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.withContext
import org.json.JSONObject
import java.io.File

/** Log tag of the app (the project's name stays in core/brand). */
const val TAG = "SyncApp"

class App : Application() {
    override fun onCreate() {
        super.onCreate()
        val nm = getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_SYNC, getString(R.string.channel_sync), NotificationManager.IMPORTANCE_LOW)
        )
        // "Stay connected" (D46): silent, at the bottom of the shade.
        nm.createNotificationChannel(
            NotificationChannel(CHANNEL_CONNECTED, getString(R.string.channel_connected), NotificationManager.IMPORTANCE_MIN)
        )
    }

    companion object {
        const val CHANNEL_SYNC = "sync"
        const val CHANNEL_CONNECTED = "connected"
    }
}

/**
 * The running core: one per process, started on first use, by the activity
 * or by background work. Everything goes through the local API's JSON
 * contract (docs/API.md); events arrive on [events].
 */
object CoreHolder {
    private var core: Core? = null
    private val flow = MutableSharedFlow<JSONObject>(extraBufferCapacity = 64)
    val events: SharedFlow<JSONObject> = flow

    /** Names from core/brand: name, displayName, urlScheme, mdnsService, port. */
    val brand: JSONObject by lazy { JSONObject(Mobile.brand()) }

    @Synchronized
    fun get(context: Context): Core {
        core?.let { return it }
        val app = context.applicationContext
        val c = Mobile.start(
            File(app.filesDir, "config").path,
            File(app.filesDir, "state").path,
            deviceName(app),
            KeystoreSecretStore(app),
            object : EventListener {
                override fun onEvent(json: String) {
                    try {
                        flow.tryEmit(JSONObject(json))
                    } catch (_: Exception) {
                        // not an object: ignored
                    }
                }
            },
        )
        core = c
        NetworkMonitor.start(app, c)
        return c
    }

    private fun deviceName(context: Context): String =
        Settings.Global.getString(context.contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL
}

/** Calls the core's local API off the main thread; errors carry its message. */
suspend fun Core.api(method: String, path: String, body: JSONObject? = null): String =
    withContext(Dispatchers.IO) { call(method, path, body?.toString() ?: "") }
