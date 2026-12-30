package fr.rvier.hlekkr

import android.annotation.SuppressLint
import android.app.AlarmManager
import android.app.Notification
import android.app.PendingIntent
import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.BroadcastReceiver
import android.content.ComponentName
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
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.time.Duration

/**
 * A background synchronization (SPEC.md §10): starts the core if needed,
 * dials every device, rescans, and returns once what can be exchanged with
 * the devices reached is settled. Started by a new photo or video, every
 * 15 minutes to receive, or on demand. The transfer notification (a
 * foreground service) shows only while files move, once the core reports a
 * transfer.
 */
class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result {
        val timed = Scheduler.PERIODIC in tags || Scheduler.WAKE in tags
        if (timed && Scheduler.ranRecently(applicationContext)) {
            Log.i(TAG, "background synchronization skipped: another one just ran")
            return Result.success()
        }
        // The next wake first: whatever happens below, it goes off.
        Scheduler.started(applicationContext)
        // "Stay connected": started again if Android stopped it (D46).
        Connected.ensure(applicationContext)
        val core = try {
            withContext(Dispatchers.IO) { CoreHolder.get(applicationContext) }
        } catch (e: Exception) {
            currentCoroutineContext().ensureActive()
            Log.w(TAG, "background synchronization: core not started", e)
            // Storage full, Keystore not ready: another try, later.
            return if (runAttemptCount < RETRIES) Result.retry() else Result.failure()
        }
        Scheduler.ran(applicationContext)
        withContext(Dispatchers.IO) { NetworkMonitor.report() }
        val sync = core.newSync()
        val discovery = LocalDiscovery(applicationContext, core)
        discovery.start()
        val result = try {
            coroutineScope {
                val watch = launch {
                    try {
                        while (!sync.transferring()) delay(1000)
                        runCatching { setForeground(foregroundInfo()) }
                            .onFailure { Log.w(TAG, "transfer notification refused: ${it.message}") }
                        awaitCancellation()
                    } finally {
                        // Over, or Android takes back the time it gave: the
                        // core is not cancelled with this coroutine.
                        sync.stop()
                    }
                }
                try {
                    withContext(Dispatchers.IO) { sync.run(TIMEOUT_SECONDS) }
                } finally {
                    watch.cancel()
                }
            }
        } finally {
            discovery.stop()
        }
        // While Android still lets this process run.
        withTimeoutOrNull(GALLERY_MS) { Gallery.flush(applicationContext) }
        Log.i(TAG, "background synchronization (${tags.firstOrNull { it != SyncWorker::class.java.name }}): $result")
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
        // Under WorkManager's 10 minutes for a run.
        const val TIMEOUT_SECONDS = 9L * 60
        const val GALLERY_MS = 30_000L
        const val RETRIES = 3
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

/**
 * New photos or videos: Android starts this job, in a new process if need be.
 * WorkManager has the same trigger, but in a new process it may set its jobs
 * again, which cancels the one that has just started: the photo would only
 * leave with the next wake.
 */
@SuppressLint("SpecifyJobSchedulerIdRange") // see Scheduler.PHOTO_JOB
class PhotoTrigger : JobService() {
    override fun onStartJob(params: JobParameters): Boolean {
        CoroutineScope(Dispatchers.IO).launch {
            val done = runCatching { Scheduler.photosTaken(applicationContext) }
                .onFailure { Log.w(TAG, "photo trigger", it) }
            jobFinished(params, done.isFailure) // Android starts it again for the same photos
        }
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean = true
}

/**
 * The triggers of the background synchronizations: a new photo, the periodic
 * wake and, on demand, now. [armAll] arms them; the core's events call it when
 * the folders ask for other wakes (CoreHolder).
 */
object Scheduler {
    private const val PHOTOS = "photos"
    const val PERIODIC = "periodic"
    const val WAKE = "wake"
    private const val NOW = "now"
    private const val PREFS = "scheduler"
    private const val KEY_POLICY = "policy"
    private const val KEY_LAST_RUN = "lastRun"
    // WorkManager counts its own jobs from 0.
    private const val PHOTO_JOB = Int.MAX_VALUE

    // Policies, from the core (mobile.BackgroundPolicy): no wake, wakes on an
    // unmetered network only, or on any network.
    private const val NONE = "none"
    private const val UNMETERED = "unmetered"
    private const val ANY = "any"

    private val PERIOD = Duration.ofMinutes(15)
    // An inexact alarm may go off up to 3/4 of its delay late: under 18 minutes.
    private val INEXACT = Duration.ofMinutes(10)
    // A timed run this soon after another one is skipped.
    private val RECENT = Duration.ofMinutes(5)

    private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    /** The policy last armed. Until then, a wake that came is a wake that was wanted. */
    private fun policy(context: Context): String = prefs(context).getString(KEY_POLICY, null) ?: ANY

    private fun network(policy: String) = if (policy == UNMETERED) NetworkType.UNMETERED else NetworkType.CONNECTED

    fun armAll(context: Context, core: Core) = armAll(context, core.backgroundPolicy())

    /**
     * Arms every background trigger as [policy] says, or none; not on the
     * main thread. The periodic wake (SPEC.md §10) has two: the wake alarm,
     * which deep Doze lets through, and WorkManager's periodic work, which
     * outlives a reboot; a run soon after another one is skipped.
     */
    fun armAll(context: Context, policy: String) {
        prefs(context).edit { putString(KEY_POLICY, policy) }
        val wm = WorkManager.getInstance(context)
        if (policy == NONE) {
            for (name in listOf(PHOTOS, PERIODIC, WAKE)) wm.cancelUniqueWork(name)
            context.getSystemService(JobScheduler::class.java).cancel(PHOTO_JOB)
            context.getSystemService(AlarmManager::class.java).cancel(wakeIntent(context))
            return
        }
        armAlarm(context)
        waitForPhotos(context)
        val network = network(policy)
        val periodic = PeriodicWorkRequestBuilder<SyncWorker>(PERIOD)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(network).build())
            .addTag(PERIODIC)
            .build()
        // UPDATE keeps the schedule and changes the constraint.
        wm.enqueueUniquePeriodicWork(PERIODIC, ExistingPeriodicWorkPolicy.UPDATE, periodic)
        update(wm, PHOTOS, network)
        update(wm, WAKE, network)
    }

    /**
     * Gives the works that already wait under [name] the network of the new
     * policy: they would hold back the next ones until the former network
     * returns. One that runs is not disturbed.
     */
    private fun update(wm: WorkManager, name: String, network: NetworkType) {
        for (w in wm.getWorkInfosForUniqueWork(name).get()) {
            val waits = w.state == WorkInfo.State.ENQUEUED || w.state == WorkInfo.State.BLOCKED
            if (waits && w.constraints.requiredNetworkType != network) {
                wm.updateWork(request(name, network).setId(w.id).build()).get()
            }
        }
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

    /** One synchronization; its [tag] says what asked for it. */
    private fun request(tag: String, network: NetworkType) = OneTimeWorkRequestBuilder<SyncWorker>()
        .setConstraints(Constraints.Builder().setRequiredNetworkType(network).build())
        .addTag(tag)

    /** The wake alarm went off: the next one, and a synchronization now. */
    fun wake(context: Context) {
        val policy = policy(context)
        if (policy == NONE) return
        armAlarm(context)
        WorkManager.getInstance(context).enqueueUniqueWork(WAKE, ExistingWorkPolicy.KEEP, request(WAKE, network(policy)).build())
    }

    /** The process starts: Android forgets the photo trigger, unlike WorkManager's works, when the phone restarts. */
    fun resume(context: Context) {
        if (prefs(context).getString(KEY_POLICY, NONE) != NONE) waitForPhotos(context)
    }

    /** Waits for new photos and videos, unless it does: setting the job again would stop the one that runs. */
    private fun waitForPhotos(context: Context) {
        if (context.getSystemService(JobScheduler::class.java).getPendingJob(PHOTO_JOB) == null) setPhotoJob(context)
    }

    private fun setPhotoJob(context: Context) {
        val job = JobInfo.Builder(PHOTO_JOB, ComponentName(context, PhotoTrigger::class.java))
            .setTriggerContentUpdateDelay(5_000)
            .setTriggerContentMaxDelay(60_000)
        for (uri in listOf(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, MediaStore.Video.Media.EXTERNAL_CONTENT_URI)) {
            job.addTriggerContentUri(JobInfo.TriggerContentUri(uri, JobInfo.TriggerContentUri.FLAG_NOTIFY_FOR_DESCENDANTS))
        }
        context.getSystemService(JobScheduler::class.java).schedule(job.build())
    }

    /**
     * Photos or videos were taken: a synchronization starts (the core holds
     * back the Wi-Fi only folders on any other network), after the one that
     * runs, which may have looked at the folders already. Not on the main
     * thread.
     */
    fun photosTaken(context: Context) {
        val policy = policy(context)
        if (policy == NONE) return
        val wm = WorkManager.getInstance(context)
        val states = wm.getWorkInfosForUniqueWork(PHOTOS).get().map { it.state }
        // One that has yet to start will see them.
        if (WorkInfo.State.ENQUEUED !in states && WorkInfo.State.BLOCKED !in states) {
            wm.enqueueUniqueWork(PHOTOS, ExistingWorkPolicy.APPEND_OR_REPLACE, request(PHOTOS, network(policy)).build()).result.get()
        }
        // Last, as it ends the job that runs; what is taken meanwhile starts the next one.
        setPhotoJob(context)
    }

    /**
     * A synchronization starts: the wake alarm moves to 15 minutes from now
     * (which also sets it again after a reboot, where WorkManager's periodic
     * work goes on but alarms are lost).
     */
    fun started(context: Context) {
        if (policy(context) != NONE) armAlarm(context)
    }

    /** The core runs for a synchronization: a timed one soon after is of no use. */
    fun ran(context: Context) = prefs(context).edit { putLong(KEY_LAST_RUN, System.currentTimeMillis()) }

    fun ranRecently(context: Context): Boolean {
        val last = prefs(context).getLong(KEY_LAST_RUN, 0)
        val age = System.currentTimeMillis() - last
        return age in 0 until RECENT.toMillis()
    }

    /** A synchronization now, on any network. */
    fun syncNow(context: Context) {
        WorkManager.getInstance(context)
            .enqueueUniqueWork(NOW, ExistingWorkPolicy.KEEP, request(NOW, NetworkType.CONNECTED).build())
    }
}
