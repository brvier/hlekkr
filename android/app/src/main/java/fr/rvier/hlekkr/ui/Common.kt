package fr.rvier.hlekkr.ui

import android.app.Application
import android.content.Context
import android.os.Environment
import android.os.SystemClock
import android.text.format.Formatter
import androidx.compose.foundation.BorderStroke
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
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.snapshotFlow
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
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import fr.rvier.hlekkr.R
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.time.OffsetDateTime

/**
 * Calls fetch now and then every [every] ms while the app is on the screen;
 * null until the first answer. Behind another app, or with the screen off,
 * nothing is read for nobody; coming back reads at once.
 */
@Composable
fun <T> polled(vararg keys: Any?, every: Long = 2000, fetch: suspend () -> T): T? {
    val owner = LocalLifecycleOwner.current
    val state = produceState<T?>(null, *keys) {
        owner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                attempt { fetch() }.onSuccess { value = it }
                delay(every)
            }
        }
    }
    return state.value
}

/**
 * [polled] for what the core goes through a whole folder to answer: read at
 * once, then only when [mark] has changed, and [every] ms apart at least. A
 * null mark is not known yet.
 */
@Composable
fun <T> reread(vararg keys: Any?, mark: Any?, every: Long = 30_000, fetch: suspend () -> T): T? {
    val owner = LocalLifecycleOwner.current
    val latest = rememberUpdatedState(mark)
    val state = produceState<T?>(null, *keys) {
        var read: Any? = null
        var next = 0L
        owner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (true) {
                delay(next - SystemClock.elapsedRealtime())
                val seen = snapshotFlow { latest.value }.first { it != null && it != read }
                attempt { fetch() }.onSuccess { value = it; read = seen }
                next = SystemClock.elapsedRealtime() + every
            }
        }
    }
    return state.value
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
        minutes < 7 * 24 * 60 -> (minutes / (24 * 60)).toInt().let { pluralStringResource(R.plurals.ago_days, it, it) }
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
    // The core names the group of a sheet that lacks a character, or has one too many.
    Regex("the group (\\S+) has (\\d+) characters, not (\\d+)").find(raw)?.let {
        val (group, has, wanted) = it.destructured
        return ctx.getString(R.string.err_sheet_group, group, has, wanted)
    }
    val id = when {
        "pairing refused" in raw -> R.string.err_pairing_refused
        "invalid pairing payload" in raw -> R.string.err_payload
        // Before the one about a device that was called: this error says "cannot reach" too.
        "does not listen on the network" in raw -> R.string.err_no_network
        "cannot reach" in raw -> R.string.err_unreachable
        "permission denied" in raw -> R.string.err_permission
        "invalid recovery sheet" in raw -> R.string.err_sheet
        "more deletions wait" in raw -> R.string.err_more_deletions
        "no deletion waits" in raw -> R.string.err_no_deletion
        "another pairing is in progress" in raw -> R.string.err_pairing_busy
        "was lost before it answered" in raw -> R.string.err_pairing_lost
        "no answer: see whether" in raw -> R.string.err_pairing_silent
        "payload was created by this device" in raw -> R.string.err_own_code
        "did not take it back" in raw -> R.string.err_removed_refused
        "its group removed" in raw -> R.string.err_member_removed
        "this device was removed from its group" in raw -> R.string.err_removed
        "it cannot bring this device into the group" in raw -> R.string.err_code_of_node
        "holds this device as trusted" in raw -> R.string.err_held_trusted
        "holds this device as an untrusted node" in raw -> R.string.err_held_node
        "which a pairing does not change" in raw -> R.string.err_other_trust
        "it cannot bring another one into the group" in raw -> R.string.err_node_adds
        "the group would not follow it" in raw -> R.string.err_node_removes
        "which must not get the keys of the sheet" in raw -> R.string.err_node_restores
        "path overlaps folder" in raw -> R.string.err_path_taken
        "still at work on its files" in raw -> R.string.err_folder_ending
        "no folder is kept by an untrusted node" in raw -> R.string.err_sheet_nothing
        "is not empty: a restoration" in raw -> R.string.err_restore_not_empty
        "still waits for node" in raw -> R.string.err_restore_waits
        "whose key is not on the sheet" in raw -> R.string.err_restore_other_folder
        "no node of the sheet can be used" in raw -> R.string.err_sheet_nodes_gone
        else -> return ctx.getString(R.string.err_generic, raw)
    }
    return ctx.getString(id)
}

// --- Page chrome -------------------------------------------------------------

/** What every page shares: the messages, and the way to do what the person asks. */
class Chrome(private val session: Session, private val screen: Screen) {
    val snackbar: SnackbarHostState get() = session.snackbar

    /** Changes with each action: a key of what the screen reads. */
    val acted: Int get() = session.acted

    fun say(text: String) = session.say(text)

    /**
     * Does what the person asked for, to its end, even if the screen is left
     * or the phone turned meanwhile. [said] makes the message of what came
     * out of it, [then] is what the screen does if it is still open. A
     * failure is said at the bottom of the screen.
     */
    fun <T> act(said: (T) -> String? = { null }, then: (T) -> Unit = {}, block: suspend () -> T) {
        actions.launch {
            attempt(block)
                .onSuccess { said(it)?.let(::say); if (open) then(it) }
                .onFailure { say(words(it)) }
            session.acted++
        }
    }

    /**
     * [act] for the button of a form: one at a time, and a failure is said
     * next to it. [late] is said when what came out of it can only be seen on
     * the screen, and the screen is gone.
     */
    fun <T> submit(then: (T) -> Unit, late: String? = null, block: suspend () -> T) {
        if (screen.busy) return
        screen.busy = true
        screen.error = null
        actions.launch {
            val done = attempt(block)
            screen.busy = false
            done.onSuccess { if (open) then(it) else if (late != null) session.say(late, stays = true) }
                .onFailure { if (open) screen.error = words(it) else say(words(it)) }
            session.acted++
        }
    }

    /** A text for a message, once the screen may be gone. */
    fun text(id: Int, vararg args: Any): String = session.getApplication<Application>().getString(id, *args)

    /** An error from the core, said in words. */
    fun words(e: Throwable): String = friendly(session.getApplication(), e)

    private val open get() = session.nav.isOpen(screen)
}

val LocalChrome = staticCompositionLocalOf<Chrome> { error("no Chrome provided") }

/**
 * A screen above the home screen: a back arrow, and a title, large and
 * collapsing on the pages that list ([large]: settings, devices).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun Page(
    title: String,
    onBack: () -> Unit,
    large: Boolean = false,
    actions: @Composable RowScope.() -> Unit = {},
    fab: @Composable () -> Unit = {},
    content: @Composable (PaddingValues) -> Unit,
) {
    val chrome = LocalChrome.current
    val scroll = if (large) TopAppBarDefaults.exitUntilCollapsedScrollBehavior()
    else TopAppBarDefaults.pinnedScrollBehavior()
    val back = @Composable { IconButton(onClick = onBack) { Icon(Glyphs.Back, stringResource(R.string.back)) } }
    Scaffold(
        modifier = Modifier.nestedScroll(scroll.nestedScrollConnection),
        topBar = {
            if (large) {
                LargeTopAppBar(
                    title = { Text(title, fontWeight = FontWeight.Bold) },
                    navigationIcon = back,
                    actions = actions,
                    scrollBehavior = scroll,
                )
            } else {
                TopAppBar(
                    title = { Text(title, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    navigationIcon = back,
                    actions = actions,
                    scrollBehavior = scroll,
                )
            }
        },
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

/**
 * What a state means to the person: the color and icon it gets everywhere
 * (D47): safe in aqua, moving in yellow, a warning in orange, an error in red.
 */
enum class Tone { GOOD, BUSY, ATTENTION, BAD, IDLE }

@Composable
fun Tone.color(): Color = when (this) {
    Tone.GOOD -> MaterialTheme.colorScheme.tertiary
    Tone.BUSY -> MaterialTheme.colorScheme.primary
    Tone.ATTENTION -> if (MaterialTheme.colorScheme.isDark()) Gruvbox.Orange else Color(0xFF9A4A08)
    Tone.BAD -> MaterialTheme.colorScheme.error
    Tone.IDLE -> MaterialTheme.colorScheme.onSurfaceVariant
}

@Composable
fun Tone.container(): Color = when (this) {
    Tone.GOOD -> MaterialTheme.colorScheme.tertiaryContainer
    Tone.BUSY -> MaterialTheme.colorScheme.primaryContainer
    Tone.ATTENTION -> if (MaterialTheme.colorScheme.isDark()) Color(0xFF4B3520) else Color(0xFFF6DFB9)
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

/** An icon on a tinted rounded square, like a [Tile]: a state. */
@Composable
fun Badge(icon: ImageVector, tone: Tone, size: Int = 40) {
    Box(
        Modifier.size(size.dp).clip(RoundedCornerShape((size * 0.25f).dp)).background(tone.container()),
        contentAlignment = Alignment.Center,
    ) {
        Icon(icon, null, Modifier.size((size * 0.5f).dp), tint = tone.color())
    }
}

/** A small colored dot: connected, or not. */
@Composable
fun Dot(on: Boolean, modifier: Modifier = Modifier) {
    Box(
        modifier.size(10.dp).clip(CircleShape)
            .background(if (on) MaterialTheme.colorScheme.tertiary else MaterialTheme.colorScheme.outline)
    )
}

// --- Groups and rows ---------------------------------------------------------

/** A titled group of rows on a card, bordered as the site's cards. */
@Composable
fun Group(title: String? = null, content: @Composable ColumnScope.() -> Unit) {
    Column(Modifier.fillMaxWidth()) {
        if (title != null) SectionTitle(title)
        Surface(
            shape = RoundedCornerShape(12.dp),
            color = MaterialTheme.colorScheme.surfaceContainer,
            border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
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
    var open by rememberSaveable { mutableStateOf(false) }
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
        PickDialog(stringResource(R.string.network_title), onDismiss = { open = false }) {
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
    }
}

/** The camera folder (SPEC.md §10). */
val cameraDir: String
    get() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DCIM), "Camera").path
