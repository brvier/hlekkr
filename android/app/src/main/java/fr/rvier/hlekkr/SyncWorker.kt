package fr.rvier.hlekkr

import android.app.Notification
import android.content.Context
import android.content.pm.ServiceInfo
import android.provider.MediaStore
import android.util.Log
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.ForegroundInfo
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import org.json.JSONArray
import java.time.Duration

/**
 * A background synchronization (SPEC.md §10): starts the core if needed,
 * dials every device, rescans, and returns once what can be exchanged with
 * the devices reached is settled. Started by a new photo or video (with a
 * foreground notification for the transfer) or on demand.
 */
class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result {
        val media = inputData.getBoolean(KEY_MEDIA, false)
        val core = withContext(Dispatchers.IO) { CoreHolder.get(applicationContext) }
        NetworkMonitor.report(applicationContext, core)
        if (media) {
            // The next change starts the next run, once this one is over.
            withContext(Dispatchers.IO) { Scheduler.armMedia(applicationContext, core, ExistingWorkPolicy.APPEND_OR_REPLACE) }
            runCatching { setForeground(foregroundInfo()) }
                .onFailure { Log.w(TAG, "transfer notification refused: ${it.message}") }
        }
        val discovery = LocalDiscovery(applicationContext, core)
        discovery.start()
        val result = try {
            withContext(Dispatchers.IO) { core.syncOnce(TIMEOUT_SECONDS) }
        } finally {
            discovery.stop()
        }
        Log.i(TAG, "background synchronization: $result")
        return Result.success()
    }

    private fun foregroundInfo(): ForegroundInfo {
        val n = Notification.Builder(applicationContext, App.CHANNEL_SYNC)
            .setContentTitle(applicationContext.getString(R.string.notif_sync))
            .setSmallIcon(android.R.drawable.stat_notify_sync)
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

object Scheduler {
    private const val MEDIA = "media"
    private const val NOW = "now"

    /**
     * Arms the MediaStore trigger: a new photo or video starts a
     * synchronization, on any network if a folder allows it, otherwise only
     * on an unmetered one (the core holds Wi-Fi only folders either way).
     */
    fun armMedia(context: Context, core: Core, policy: ExistingWorkPolicy) {
        val folders = JSONArray(core.call("GET", "/folders", ""))
        var some = false
        var anyNetwork = false
        for (i in 0 until folders.length()) {
            val f = folders.getJSONObject(i)
            if (f.optString("type") == "vault" || f.optJSONArray("devices")?.length() == 0) continue
            some = true
            if (f.optString("network") != "wifi-only") anyNetwork = true
        }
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
            .build()
        WorkManager.getInstance(context).enqueueUniqueWork(NOW, ExistingWorkPolicy.KEEP, req)
    }
}
