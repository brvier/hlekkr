package fr.rvier.hlekkr.ui

import android.annotation.SuppressLint
import android.content.Context
import android.os.Environment
import android.text.format.Formatter
import android.util.Log
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LargeTopAppBar
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.TAG
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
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

/** An RFC 3339 time from the core in milliseconds, null if absent. */
fun instant(iso: String?): Long? {
    if (iso.isNullOrEmpty()) return null
    return runCatching { OffsetDateTime.parse(iso).toInstant().toEpochMilli() }.getOrNull()?.takeIf { it > 0 }
}

/**
 * "il y a 5 min", "hier", "le 3 déc." for an RFC 3339 time from the core,
 * null if absent. In French like the rest of the app, whatever the phone's
 * language (Android's relative dates follow the system's).
 */
@Composable
fun ago(iso: String?): String? {
    val t = instant(iso) ?: return null
    val minutes = (System.currentTimeMillis() - t) / 60_000
    return when {
        minutes < 1 -> stringResource(R.string.ago_now)
        minutes < 60 -> stringResource(R.string.ago_minutes, minutes)
        minutes < 24 * 60 -> stringResource(R.string.ago_hours, minutes / 60)
        minutes < 48 * 60 -> stringResource(R.string.ago_yesterday)
        minutes < 7 * 24 * 60 -> stringResource(R.string.ago_days, minutes / (24 * 60))
        else -> stringResource(R.string.ago_date, java.time.Instant.ofEpochMilli(t).atZone(java.time.ZoneId.systemDefault())
            .format(java.time.format.DateTimeFormatter.ofPattern("d MMM yyyy", java.util.Locale.FRENCH)))
    }
}

@Composable
fun size(bytes: Long): String = Formatter.formatShortFileSize(LocalContext.current, bytes)

fun JSONArray.objects(): List<JSONObject> = (0 until length()).map { getJSONObject(it) }

fun JSONArray?.strings(): List<String> = if (this == null) emptyList() else (0 until length()).map { getString(it) }

/** A folder path as people read it: "Stockage interne › Photos". */
@Composable
fun prettyPath(path: String): String {
    val root = Environment.getExternalStorageDirectory().path
    return if (path == root || path.startsWith("$root/")) {
        (listOf(stringResource(R.string.internal_storage)) + path.removePrefix(root).split('/').filter { it.isNotEmpty() })
            .joinToString(" › ")
    } else {
        path
    }
}

/** A device's display name: its name, else the start of its ID. */
fun deviceName(d: JSONObject?, id: String = d?.optString("id").orEmpty()): String =
    d?.optString("name")?.ifEmpty { null } ?: id.take(7)

/**
 * An error from the core, said in words: the core's messages are English and
 * technical; the ones a person can act on get a sentence of their own.
 */
fun friendly(ctx: Context, e: Throwable): String {
    val raw = e.message ?: e.toString()
    val id = when {
        "pairing refused" in raw -> R.string.err_pairing_refused
        "invalid pairing payload" in raw -> R.string.err_payload
        "cannot reach" in raw -> R.string.err_unreachable
        "permission denied" in raw -> R.string.err_permission
        else -> return ctx.getString(R.string.err_generic, raw)
    }
    return ctx.getString(id)
}

// --- Page chrome -------------------------------------------------------------

/** What every page shares: the snackbar and, on top-level pages, the navigation bar. */
class Chrome(
    private val scope: CoroutineScope,
    val snackbar: SnackbarHostState,
    val bottomBar: (@Composable () -> Unit)?,
) {
    /** A short message at the bottom of the screen, replacing the previous one. */
    fun say(text: String) {
        scope.launch {
            snackbar.currentSnackbarData?.dismiss()
            snackbar.showSnackbar(text)
        }
    }
}

val LocalChrome = staticCompositionLocalOf<Chrome> { error("no Chrome provided") }

/**
 * A screen: a large collapsing title on top-level pages, a back arrow and a
 * plain title on the others.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun Page(
    title: String,
    onBack: (() -> Unit)? = null,
    actions: @Composable RowScope.() -> Unit = {},
    fab: @Composable () -> Unit = {},
    content: @Composable (PaddingValues) -> Unit,
) {
    val chrome = LocalChrome.current
    val scroll = if (onBack == null) TopAppBarDefaults.exitUntilCollapsedScrollBehavior()
    else TopAppBarDefaults.pinnedScrollBehavior()
    Scaffold(
        modifier = Modifier.nestedScroll(scroll.nestedScrollConnection),
        topBar = {
            if (onBack == null) {
                LargeTopAppBar(title = { Text(title) }, actions = actions, scrollBehavior = scroll)
            } else {
                TopAppBar(
                    title = { Text(title, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    navigationIcon = { IconButton(onClick = onBack) { Icon(Glyphs.Back, stringResource(R.string.back)) } },
                    actions = actions,
                    scrollBehavior = scroll,
                )
            }
        },
        bottomBar = { chrome.bottomBar?.invoke() },
        floatingActionButton = fab,
        snackbarHost = { SnackbarHost(chrome.snackbar) },
        content = content,
    )
}

/** Padding for a page's list: the scaffold's, plus room on the sides and under the last item. */
fun PaddingValues.page(): PaddingValues = PaddingValues(
    start = 16.dp, end = 16.dp,
    top = calculateTopPadding() + 4.dp,
    bottom = calculateBottomPadding() + 88.dp, // clear of a floating button
)

// --- Tones -------------------------------------------------------------------

/** What a state means to the person: the color and icon it gets everywhere. */
enum class Tone { GOOD, BUSY, ATTENTION, BAD, IDLE }

@Composable
fun Tone.color(): Color = when (this) {
    Tone.GOOD, Tone.BUSY -> MaterialTheme.colorScheme.primary
    Tone.ATTENTION -> if (MaterialTheme.colorScheme.isDark()) Color(0xFFFFB951) else Color(0xFF8A5300)
    Tone.BAD -> MaterialTheme.colorScheme.error
    Tone.IDLE -> MaterialTheme.colorScheme.onSurfaceVariant
}

@Composable
fun Tone.container(): Color = when (this) {
    Tone.GOOD, Tone.BUSY -> MaterialTheme.colorScheme.primaryContainer
    Tone.ATTENTION -> if (MaterialTheme.colorScheme.isDark()) Color(0xFF4A3400) else Color(0xFFFFDDB3)
    Tone.BAD -> MaterialTheme.colorScheme.errorContainer
    Tone.IDLE -> MaterialTheme.colorScheme.surfaceContainerHighest
}

fun Tone.glyph(): ImageVector = when (this) {
    Tone.GOOD -> Glyphs.Check
    Tone.BUSY -> Glyphs.Sync
    Tone.ATTENTION -> Glyphs.Warning
    Tone.BAD -> Glyphs.Error
    Tone.IDLE -> Glyphs.Offline
}

private fun androidx.compose.material3.ColorScheme.isDark(): Boolean =
    (surface.red + surface.green + surface.blue) / 3 < 0.5f

/** An icon in a tinted disc. */
@Composable
fun Badge(icon: ImageVector, tone: Tone, size: Int = 40) {
    Box(
        Modifier.size(size.dp).clip(CircleShape).background(tone.container()),
        contentAlignment = Alignment.Center,
    ) {
        Icon(icon, null, Modifier.size((size * 0.5f).dp), tint = tone.color())
    }
}

/** A small colored dot: connected, or not. */
@Composable
fun Dot(on: Boolean) {
    Box(
        Modifier.size(10.dp).clip(CircleShape)
            .background(if (on) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outlineVariant)
    )
}

// --- Groups and rows ---------------------------------------------------------

/** A titled group of rows on a rounded surface, as in the system settings. */
@Composable
fun Group(title: String? = null, modifier: Modifier = Modifier, content: @Composable ColumnScope.() -> Unit) {
    Column(modifier.fillMaxWidth()) {
        if (title != null) SectionTitle(title)
        Surface(
            shape = RoundedCornerShape(20.dp),
            color = MaterialTheme.colorScheme.surfaceContainer,
            modifier = Modifier.fillMaxWidth(),
        ) {
            Column(Modifier.padding(vertical = 4.dp), content = content)
        }
    }
}

@Composable
fun SectionTitle(title: String) {
    Text(
        title,
        style = MaterialTheme.typography.labelLarge,
        color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(start = 16.dp, top = 12.dp, bottom = 8.dp),
    )
}

/** One line of a group: an optional icon, a title, an optional second line, something at the end. */
@Composable
fun Item(
    title: String,
    supporting: String? = null,
    icon: (@Composable () -> Unit)? = null,
    supportingColor: Color = MaterialTheme.colorScheme.onSurfaceVariant,
    onClick: (() -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
) {
    Row(
        Modifier.fillMaxWidth()
            .then(if (onClick != null) Modifier.clickable(onClick = onClick) else Modifier)
            .padding(horizontal = 16.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (icon != null) {
            icon()
            Spacer(Modifier.width(16.dp))
        }
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(title, style = MaterialTheme.typography.bodyLarge)
            if (!supporting.isNullOrEmpty()) {
                Text(supporting, style = MaterialTheme.typography.bodyMedium, color = supportingColor)
            }
        }
        if (trailing != null) {
            Spacer(Modifier.width(12.dp))
            trailing()
        } else if (onClick != null) {
            Spacer(Modifier.width(12.dp))
            Icon(Glyphs.Chevron, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

/** A paragraph inside a group, aligned with the rows' text. */
@Composable
fun Note(text: String, color: Color = MaterialTheme.colorScheme.onSurfaceVariant) {
    Text(
        text,
        style = MaterialTheme.typography.bodyMedium,
        color = color,
        modifier = Modifier.padding(horizontal = 16.dp, vertical = 8.dp),
    )
}

/** An inline error next to the action that failed (forms); elsewhere, the snackbar. */
@Composable
fun ErrorText(error: String?) {
    if (error != null) Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
}

/** One choice among a few, as radio buttons. */
@Composable
fun <T> Choices(options: List<Pair<T, String>>, selected: T, onSelect: (T) -> Unit) {
    Column {
        options.forEach { (value, text) ->
            Row(
                Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp))
                    .selectable(selected = value == selected, role = Role.RadioButton) { onSelect(value) }
                    .padding(vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                RadioButton(selected = value == selected, onClick = null)
                Text(text, Modifier.padding(start = 12.dp, top = 8.dp, bottom = 8.dp))
            }
        }
    }
}

// --- Network policy ----------------------------------------------------------

/** Sizes in decimal units, as operators bill data and as Android shows sizes. */
const val MB = 1_000_000L

/** Size limits per file on mobile data (SPEC.md §10); 0: none. */
val mobileMaxOptions = listOf(5 * MB, 25 * MB, 100 * MB, 0L)

/** The default: photos go out on mobile data, videos wait for Wi-Fi. */
const val DEFAULT_MOBILE_MAX = 25 * MB

/** A folder's network policy in one sentence. */
@Composable
fun networkSummary(wifiOnly: Boolean, maxSize: Long): String = when {
    wifiOnly -> stringResource(R.string.net_wifi_only)
    maxSize == 0L -> stringResource(R.string.net_any)
    else -> stringResource(R.string.net_any_upto, size(maxSize))
}

/**
 * A folder's network policy as one row; touching it offers the choices as
 * one list: Wi-Fi only, or any network up to a size per file on mobile data.
 */
@Composable
fun NetworkPolicyItem(wifiOnly: Boolean, maxSize: Long, onChange: (wifiOnly: Boolean, maxSize: Long) -> Unit) {
    var open by remember { mutableStateOf(false) }
    Item(
        stringResource(R.string.network_title),
        networkSummary(wifiOnly, maxSize),
        icon = { Badge(Glyphs.Network, Tone.IDLE) },
        onClick = { open = true },
    )
    if (open) {
        // -1: Wi-Fi only; else the limit per file on mobile data (0: none).
        // A value set elsewhere (configuration file) is offered as well.
        val current = if (wifiOnly) -1L else maxSize
        val values = (listOf(-1L) + (mobileMaxOptions + maxSize).filter { it >= 0 }.distinct()
            .sortedBy { if (it == 0L) Long.MAX_VALUE else it })
        AlertDialog(
            onDismissRequest = { open = false },
            title = { Text(stringResource(R.string.network_title)) },
            text = {
                Column {
                    Text(stringResource(R.string.network_text), style = MaterialTheme.typography.bodyMedium)
                    Spacer(Modifier.size(8.dp))
                    Choices(values.map { v ->
                        v to when (v) {
                            -1L -> stringResource(R.string.net_wifi_only)
                            0L -> stringResource(R.string.net_any)
                            else -> stringResource(R.string.net_any_upto, size(v))
                        }
                    }, current) { v ->
                        open = false
                        if (v == -1L) onChange(true, maxSize) else onChange(false, v)
                    }
                }
            },
            confirmButton = { TextButton(onClick = { open = false }) { Text(stringResource(R.string.close)) } },
        )
    }
}

/** The camera folder (SPEC.md §10). */
val cameraDir: String
    get() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DCIM), "Camera").path
