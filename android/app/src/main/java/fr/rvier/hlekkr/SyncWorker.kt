package fr.rvier.hlekkr

import android.annotation.SuppressLint
import android.app.AlarmManager
import android.app.Notification
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.SystemClock
import android.provider.MediaStore
import android.util.Log
import androidx.core.content.edit
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.ForegroundInfo
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONArray
import java.time.Duration

/**
 * A background synchronization (SPEC.md §10): starts the core if needed,
 * dials every device, rescans, and returns once what can be exchanged with
 * the devices reached is settled. Started by a new photo or video, every
 * 15 minutes to receive, or on demand. The transfer notification (a
 * foreground service) shows only while files move: from the start for a
 * photo, once the core reports a transfer otherwise.
 */
class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result {
        val media = inputData.getBoolean(KEY_MEDIA, false)
        val timed = Scheduler.PERIODIC in tags || Scheduler.WAKE in tags
        if (timed && Scheduler.ranRecently(applicationContext)) {
            Log.i(TAG, "background synchronization skipped: another one just ran")
            return Result.success()
        }
        Scheduler.started(applicationContext)
        // "Stay connected": started again if Android stopped it (D46).
        Connected.ensure(applicationContext)
        val core = withContext(Dispatchers.IO) { CoreHolder.get(applicationContext) }
        NetworkMonitor.report(applicationContext, core)
        var foreground = false
        val showTransfer = suspend {
            if (!foreground) {
                foreground = true
                runCatching { setForeground(foregroundInfo()) }
                    .onFailure { Log.w(TAG, "transfer notification refused: ${it.message}") }
            }
        }
        if (media) {
            // The next change starts the next run, once this one is over.
            withContext(Dispatchers.IO) { Scheduler.armMedia(applicationContext, core, ExistingWorkPolicy.APPEND_OR_REPLACE) }
            showTransfer()
        }
        val discovery = LocalDiscovery(applicationContext, core)
        discovery.start()
        val result = try {
            coroutineScope {
                val watch = launch {
                    while (isActive && !foreground) {
                        if (core.transferring()) showTransfer()
                        delay(2000)
                    }
                }
                try {
                    withContext(Dispatchers.IO) { core.syncOnce(TIMEOUT_SECONDS) }
                } finally {
                    watch.cancel()
                }
            }
        } finally {
            discovery.stop()
        }
        Log.i(TAG, "background synchronization (${if (media) "media" else tags.firstOrNull { it != SyncWorker::class.java.name }}): $result")
        return Result.success()
    }

    private fun foregroundInfo(): ForegroundInfo {
        val n = Notification.Builder(applicationContext, App.CHANNEL_SYNC)
            .setContentTitle(applicationContext.getString(R.string.notif_sync))
            .setSmallIcon(R.drawable.ic_notification)
            .setOngoing(true)
            .build()
        return ForegroundInfo(NOTIFICATION_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
    }

    companion object {
        const val KEY_MEDIA = "media"
        // Under WorkManager's 10 minutes for a run.
        const val TIMEOUT_SECONDS = 9L * 60
        const val NOTIFICATION_ID = 1
    }
}

/**
 * The wake alarm (D34): starts a synchronization in deep Doze too, where
 * WorkManager's periodic work waits for a maintenance window (an hour and
 * more) because its delay alarm is not allowed while idle, even for an app
 * exempted from battery optimization.
 */
class WakeReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        Scheduler.wake(context)
    }
}

object Scheduler {
    private const val MEDIA = "media"
    const val PERIODIC = "periodic"
    const val WAKE = "wake"
    private const val NOW = "now"
    private const val PREFS = "scheduler"
    private const val KEY_ARMED = "armed"
    private const val KEY_ANY_NETWORK = "anyNetwork"
    private const val KEY_LAST_RUN = "lastRun"
    private val PERIOD = Duration.ofMinutes(15)
    // An inexact alarm may go off up to 3/4 of its delay late: under 18 minutes.
    private val INEXACT = Duration.ofMinutes(10)
    // A timed run this soon after another one is skipped.
    private val RECENT = Duration.ofMinutes(5)

    private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    /** The folders that exchange anything, and whether one allows metered networks. */
    private fun policy(core: Core): Pair<Boolean, Boolean> {
        val folders = JSONArray(core.call("GET", "/folders", ""))
        var some = false
        var anyNetwork = false
        for (i in 0 until folders.length()) {
            val f = folders.getJSONObject(i)
            if (f.optString("type") == "vault" || f.optJSONArray("devices")?.length() == 0 || f.optBoolean("paused")) continue
            some = true
            if (f.optString("network") != "wifi-only") anyNetwork = true
        }
        return some to anyNetwork
    }

    /** Arms every background trigger after a change of folders or policies. */
    fun armAll(context: Context, core: Core) {
        armMedia(context, core, ExistingWorkPolicy.KEEP)
        armPeriodic(context, core)
    }

    /**
     * The periodic wake (SPEC.md §10): every 15 minutes, on any network if a
     * folder allows it, otherwise on an unmetered one. Two triggers: the wake
     * alarm, which deep Doze lets through, and WorkManager's periodic work,
     * which outlives a reboot; a run soon after another one is skipped.
     */
    fun armPeriodic(context: Context, core: Core) {
        val (some, anyNetwork) = policy(core)
        val wm = WorkManager.getInstance(context)
        prefs(context).edit { putBoolean(KEY_ARMED, some).putBoolean(KEY_ANY_NETWORK, anyNetwork) }
        if (!some) {
            wm.cancelUniqueWork(PERIODIC)
            wm.cancelUniqueWork(WAKE)
            context.getSystemService(AlarmManager::class.java).cancel(wakeIntent(context))
            return
        }
        armAlarm(context)
        val network = if (anyNetwork) NetworkType.CONNECTED else NetworkType.UNMETERED
        val req = PeriodicWorkRequestBuilder<SyncWorker>(Duration.ofMinutes(15))
            .setConstraints(Constraints.Builder().setRequiredNetworkType(network).build())
            .addTag(PERIODIC)
            .build()
        // UPDATE keeps the schedule and changes the constraint.
        wm.enqueueUniquePeriodicWork(PERIODIC, ExistingPeriodicWorkPolicy.UPDATE, req)
    }

    private fun wakeIntent(context: Context): PendingIntent = PendingIntent.getBroadcast(
        context, 0, Intent(context, WakeReceiver::class.java),
        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
    )

    /**
     * Sets the wake alarm, allowed while idle: exact, 15 minutes from now, if
     * Android lets this app set exact alarms (it does once the app is
     * exempted from battery optimization), otherwise inexact.
     *
     * Lint asks for SCHEDULE_EXACT_ALARM: this app does not declare it, and
     * sets an exact alarm only when canScheduleExactAlarms() says the
     * battery exemption allows it.
     */
    @SuppressLint("MissingPermission")
    private fun armAlarm(context: Context) {
        val am = context.getSystemService(AlarmManager::class.java)
        val exact = Build.VERSION.SDK_INT < Build.VERSION_CODES.S || am.canScheduleExactAlarms()
        val at = SystemClock.elapsedRealtime() + (if (exact) PERIOD else INEXACT).toMillis()
        if (exact) {
            am.setExactAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, wakeIntent(context))
        } else {
            am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, wakeIntent(context))
        }
    }

    /** The wake alarm went off: the next one, and a synchronization now. */
    fun wake(context: Context) {
        val p = prefs(context)
        if (!p.getBoolean(KEY_ARMED, false)) return
        armAlarm(context)
        val network = if (p.getBoolean(KEY_ANY_NETWORK, true)) NetworkType.CONNECTED else NetworkType.UNMETERED
        val req = OneTimeWorkRequestBuilder<SyncWorker>()
            .setConstraints(Constraints.Builder().setRequiredNetworkType(network).build())
            .addTag(WAKE)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(WAKE, ExistingWorkPolicy.KEEP, req)
    }

    /**
     * A synchronization starts: the wake alarm moves to 15 minutes from now
     * (which also sets it again after a reboot, where WorkManager's periodic
     * work goes on but alarms are lost).
     */
    fun started(context: Context) {
        val p = prefs(context)
        p.edit { putLong(KEY_LAST_RUN, System.currentTimeMillis()) }
        if (p.getBoolean(KEY_ARMED, false)) armAlarm(context)
    }

    fun ranRecently(context: Context): Boolean {
        val last = prefs(context).getLong(KEY_LAST_RUN, 0)
        val age = System.currentTimeMillis() - last
        return age in 0 until RECENT.toMillis()
    }

    /**
     * Arms the MediaStore trigger: a new photo or video starts a
     * synchronization, on any network if a folder allows it, otherwise only
     * on an unmetered one (the core holds Wi-Fi only folders either way).
     */
    fun armMedia(context: Context, core: Core, policy: ExistingWorkPolicy) {
        val (some, anyNetwork) = policy(core)
        val wm = WorkManager.getInstance(context)
        if (!some) {
            wm.cancelUniqueWork(MEDIA)
            return
        }
        val network = if (anyNetwork) NetworkType.CONNECTED else NetworkType.UNMETERED
        var p = policy
        if (p == ExistingWorkPolicy.KEEP) {
            // A trigger armed under another policy is replaced while it waits
            // (never while it runs).
            val waiting = wm.getWorkInfosForUniqueWork(MEDIA).get().firstOrNull { it.state == WorkInfo.State.ENQUEUED }
            if (waiting != null && waiting.constraints.requiredNetworkType != network) p = ExistingWorkPolicy.REPLACE
        }
        val constraints = Constraints.Builder()
            .addContentUriTrigger(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, true)
            .addContentUriTrigger(MediaStore.Video.Media.EXTERNAL_CONTENT_URI, true)
            .setTriggerContentUpdateDelay(Duration.ofSeconds(5))
            .setTriggerContentMaxDelay(Duration.ofSeconds(60))
            .setRequiredNetworkType(network)
            .build()
        val req = OneTimeWorkRequestBuilder<SyncWorker>()
            .setConstraints(constraints)
            .setInputData(workDataOf(SyncWorker.KEY_MEDIA to true))
            .build()
        wm.enqueueUniqueWork(MEDIA, p, req)
    }

    /** A synchronization now, on any network. */
    fun syncNow(context: Context) {
        val req = OneTimeWorkRequestBuilder<SyncWorker>()
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .addTag(NOW)
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(NOW, ExistingWorkPolicy.KEEP, req)
    }
}
