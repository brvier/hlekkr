package fr.rvier.hlekkr.ui

import android.annotation.SuppressLint
import android.text.format.DateUtils
import android.text.format.Formatter
import android.util.Log
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Card
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.TAG
import kotlinx.coroutines.delay
import org.json.JSONArray
import org.json.JSONObject
import java.time.OffsetDateTime

/** Calls fetch now and then every [every] ms; null until the first answer. */
@Composable
fun <T> polled(vararg keys: Any?, every: Long = 2000, fetch: suspend () -> T): T? {
    val state = produceState<T?>(null, *keys) {
        while (true) {
            runCatching { fetch() }
                .onSuccess { value = it }
                .onFailure { Log.d(TAG, "poll: ${it.message}") }
            delay(every)
        }
    }
    return state.value
}

/**
 * The label of an API value (state, problem kind, trust…): string resource
 * prefix + value, dashes as underscores; the value itself when unknown.
 */
@SuppressLint("DiscouragedApi")
@Composable
fun label(prefix: String, value: String): String {
    val ctx = LocalContext.current
    val id = ctx.resources.getIdentifier(prefix + value.replace('-', '_'), "string", ctx.packageName)
    return if (id != 0) stringResource(id) else value
}

/** "5 minutes ago" for an RFC 3339 time from the core, null if absent. */
fun ago(iso: String?): String? {
    if (iso.isNullOrEmpty()) return null
    val t = runCatching { OffsetDateTime.parse(iso).toInstant().toEpochMilli() }.getOrNull() ?: return null
    return DateUtils.getRelativeTimeSpanString(t, System.currentTimeMillis(), DateUtils.MINUTE_IN_MILLIS).toString()
}

@Composable
fun size(bytes: Long): String = Formatter.formatShortFileSize(LocalContext.current, bytes)

fun JSONArray.objects(): List<JSONObject> = (0 until length()).map { getJSONObject(it) }

fun JSONArray?.strings(): List<String> = if (this == null) emptyList() else (0 until length()).map { getString(it) }

/** A card with a title; the whole card opens something when onClick is given. */
@Composable
fun Section(title: String, onClick: (() -> Unit)? = null, content: @Composable () -> Unit) {
    val body: @Composable () -> Unit = {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(title, style = MaterialTheme.typography.titleMedium)
            content()
        }
    }
    if (onClick != null) Card(onClick, Modifier.fillMaxWidth()) { body() } else Card(Modifier.fillMaxWidth()) { body() }
}

@Composable
fun ErrorText(error: String?) {
    if (error != null) Text(error, color = MaterialTheme.colorScheme.error)
}
