package fr.rvier.hlekkr.ui

import android.annotation.SuppressLint
import android.text.format.DateUtils
import android.text.format.Formatter
import android.util.Log
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.selection.selectable
import androidx.compose.material3.Card
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.produceState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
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

/** One choice among a few, as radio buttons. */
@Composable
fun <T> Choices(options: List<Pair<T, String>>, selected: T, onSelect: (T) -> Unit) {
    Column {
        options.forEach { (value, text) ->
            Row(
                Modifier.fillMaxWidth().selectable(selected = value == selected, role = Role.RadioButton) { onSelect(value) },
                verticalAlignment = Alignment.CenterVertically,
            ) {
                RadioButton(selected = value == selected, onClick = null)
                Text(text, Modifier.padding(start = 8.dp, top = 6.dp, bottom = 6.dp))
            }
        }
    }
}

/** Sizes in decimal units, as operators bill data and as Android shows sizes. */
const val MB = 1_000_000L

/** Size limits per file on mobile data (SPEC.md §10); 0: none. */
val mobileMaxOptions = listOf(0L, 5 * MB, 25 * MB, 100 * MB)

/** The default: photos go out on mobile data, videos wait for Wi-Fi. */
const val DEFAULT_MOBILE_MAX = 25 * MB

/**
 * A folder's network policy: Wi-Fi only, or any network with a size limit
 * per file on mobile data.
 */
@Composable
fun NetworkPolicy(wifiOnly: Boolean, maxSize: Long, onChange: (wifiOnly: Boolean, maxSize: Long) -> Unit) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Switch(checked = wifiOnly, onCheckedChange = { onChange(it, maxSize) })
        Text("  " + stringResource(R.string.wifi_only))
    }
    if (!wifiOnly) {
        Text(stringResource(R.string.mobile_max), style = MaterialTheme.typography.labelMedium)
        // A value set elsewhere (configuration file) is shown as well.
        val options = (mobileMaxOptions + maxSize).distinct().sortedBy { if (it == 0L) -1 else it }
        Choices(
            options.map { it to if (it == 0L) stringResource(R.string.mobile_max_none) else size(it) },
            maxSize,
        ) { onChange(false, it) }
    }
}
