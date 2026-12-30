package fr.rvier.hlekkr

import android.app.Application
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Build
import android.os.Environment
import android.provider.Settings
import android.util.Log
import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.core.mobile.Mobile
import fr.rvier.hlekkr.core.mobile.StorageAccess
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONException
import org.json.JSONObject
import java.io.File
import java.util.TimeZone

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
        // The phone may travel while the core runs.
        registerReceiver(object : BroadcastReceiver() {
            override fun onReceive(context: Context, intent: Intent) = CoreHolder.giveTimeZone()
        }, IntentFilter(Intent.ACTION_TIMEZONE_CHANGED))
        CoroutineScope(Dispatchers.IO).launch {
            runCatching { Scheduler.resume(this@App) }.onFailure { Log.w(TAG, "photo trigger not armed", it) }
        }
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
    @Volatile
    private var core: Core? = null
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val flow = MutableSharedFlow<JSONObject>(extraBufferCapacity = 64)
    val events: SharedFlow<JSONObject> = flow

    /** Something happened since the background wakes were last armed. */
    private val news = Channel<Unit>(Channel.CONFLATED)

    /** Names from core/brand: name, displayName, urlScheme, mdnsService, port. */
    val brand: JSONObject by lazy { JSONObject(Mobile.brand()) }

    @Synchronized
    fun get(context: Context): Core {
        core?.let { return it }
        val app = context.applicationContext
        giveTimeZone()
        val secrets = KeystoreSecretStore(app)
        val c = try {
            Mobile.start(
                File(app.filesDir, "config").path,
                File(app.filesDir, "state").path,
                deviceName(app),
                secrets,
                SharedStorage(app),
                ::received,
            )
        } catch (e: Exception) {
            throw if (secrets.lost) IllegalStateException(app.getString(R.string.keys_lost), e) else e
        }
        core = c
        NetworkMonitor.start(app, c)
        scope.launch { followFolders(app, c) }
        scope.launch { Gallery.follow(app) }
        return c
    }

    /** The core does not see by itself in which time zone the phone is. */
    fun giveTimeZone() {
        runCatching { Mobile.setTimeZone(TimeZone.getDefault().id) }.onFailure { Log.w(TAG, "time zone", it) }
    }

    /**
     * The app is on the screen again, maybe after a visit to Android's
     * settings: what they decide is looked at anew.
     */
    fun foreground() {
        val c = core ?: return
        scope.launch {
            NetworkMonitor.report()
            c.checkStorage()
        }
    }

    /** An event of the core, which waits for the answer; an exception would end the app. */
    private fun received(json: String) {
        try {
            val e = JSONObject(json)
            if (e.optString("type") == "files-applied") {
                val names = e.getJSONArray("names")
                Gallery.changed(e.getString("root"), List(names.length(), names::getString))
                return
            }
            flow.tryEmit(e)
            news.trySend(Unit)
        } catch (e: JSONException) {
            Log.w(TAG, "event not understood", e)
        }
    }

    /**
     * Keeps the background wakes in step with the folders, whatever changed
     * them: a screen, a restored sheet, another device.
     */
    private suspend fun followFolders(app: Context, core: Core) {
        var armed = ""
        while (true) {
            val policy = core.backgroundPolicy()
            if (policy != armed) {
                runCatching { Scheduler.armAll(app, policy) }
                    .onSuccess { armed = policy }
                    .onFailure { Log.w(TAG, "background wakes not armed", it) }
            }
            news.receive()
            delay(1000) // events come in bursts
        }
    }

    private fun deviceName(context: Context): String =
        Settings.Global.getString(context.contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL
}

/**
 * Whether Android shows this app every file of a directory: always in its
 * own ones, elsewhere only with the all-files access. The core asks before
 * each use of a folder (mobile.StorageAccess).
 */
private class SharedStorage(context: Context) : StorageAccess {
    private val own = context.getExternalFilesDirs(null).filterNotNull() + context.dataDir

    override fun granted(path: String): Boolean =
        own.any { File(path).startsWith(it) } ||
            // It throws on a state it does not know, which would end the app.
            runCatching { Environment.isExternalStorageManager() }.getOrDefault(false)
}

/** Calls the core's local API off the main thread; errors carry its message. */
suspend fun Core.api(method: String, path: String, body: JSONObject? = null): String =
    withContext(Dispatchers.IO) { call(method, path, body?.toString() ?: "") }
